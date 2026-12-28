package document

import (
	"bytes"
	"context"
	"errors"
	"image"
	"io"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/klippa-app/go-pdfium"
	"github.com/klippa-app/go-pdfium/enums"
	"github.com/klippa-app/go-pdfium/references"
	"github.com/klippa-app/go-pdfium/requests"
	"github.com/klippa-app/go-pdfium/webassembly"
	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"
	"github.com/tetratelabs/wazero/experimental"

	pdferrors "github.com/klippa-app/go-pdfium/errors"
)

const (
	maxPDFPages     = 100
	maxCallPages    = 20
	maxCallPictures = 4
	maxCallText     = 40 << 10
	maxPageObjects  = 10_000
	maxFormDepth    = 4
	memoryPages     = 3072 // 192 MB in pages of 64 KB.
	headerSearch    = 1024
	unreadableShare = 4 // A page is unreadable when more than one character in this many is.
	// Leaves time to return the pages that were read before the time ran out.
	reserveTime = 3 * time.Second
)

var (
	ErrProtected = errors.New("the PDF is password-protected")
	ErrPDF       = errors.New("the PDF is damaged")
	ErrPDFPages  = errors.New("the PDF has more than 100 pages")
	ErrPDFPage   = errors.New("the page could not be read, it is damaged or too complex")
	ErrPageRange = errors.New("the PDF has no such page")
	ErrPDFReader = errors.New("the PDF reader could not start, try again later")
)

// Reader reads PDFs with PDFium in a WebAssembly sandbox without files or network. The
// sandbox lives for one document, so nothing of a document stays behind.
type Reader struct {
	// CacheDir keeps the compiled library, which takes seconds and 300 MB to make.
	CacheDir string
}

// Range selects pages, counted from 1. A zero Last means up to the last page.
type Range struct {
	First int
	Last  int
}

type Page struct {
	Text        string
	Picture     *Picture // Set for a page without readable text, or when a picture was asked for.
	Number      int
	Cut         bool
	HasPictures bool
	Unreadable  bool // The page has text, but its fonts do not say which characters it is.
}

type PDF struct {
	Pages     []Page
	PageCount int
	NextPage  int // The first page after the returned ones, or 0 after the last page.
}

// IsPDF reports whether the content is a PDF, whose header may follow other bytes.
func IsPDF(raw []byte) bool {
	return bytes.Contains(raw[:min(len(raw), headerSearch)], []byte("%PDF-"))
}

// ReadPDF returns as many of the pages as fit into one call.
func (reader *Reader) ReadPDF(
	ctx context.Context, raw []byte, pages Range, asPictures bool,
) (PDF, error) {
	if deadline, ok := ctx.Deadline(); ok {
		var cancel context.CancelFunc

		ctx, cancel = context.WithDeadline(ctx, deadline.Add(-reserveTime))
		defer cancel()
	}

	pool, stop, err := reader.start(ctx)
	if err != nil {
		return PDF{}, err
	}
	defer stop()

	instance, err := pool.GetInstanceWithContext(ctx)
	if err != nil {
		slog.ErrorContext(ctx, "Could not start a PDF instance", slog.Any("error", err))

		return PDF{}, ErrPDFReader
	}

	opened, err := instance.OpenDocument(&requests.OpenDocument{File: &raw})
	if errors.Is(err, pdferrors.ErrPassword) || errors.Is(err, pdferrors.ErrSecurity) {
		return PDF{}, ErrProtected
	}

	if err != nil {
		return PDF{}, ErrPDF
	}

	count, err := instance.FPDF_GetPageCount(
		&requests.FPDF_GetPageCount{Document: opened.Document},
	)
	if err != nil || count.PageCount < 1 {
		return PDF{}, ErrPDF
	}

	if count.PageCount > maxPDFPages {
		return PDF{}, ErrPDFPages
	}

	doc := &openPDF{Pdfium: instance, document: opened.Document}

	return doc.read(count.PageCount, pages, asPictures)
}

// start loads PDFium and compiles it the first time. Compiling goes on when ctx ends,
// because the next attempt would otherwise begin from nothing.
//
//nolint:ireturn // The library only offers this interface.
func (reader *Reader) start(ctx context.Context) (pdfium.Pool, func(), error) {
	dir := filepath.Join(reader.CacheDir, libraryVersion())
	removeOther(reader.CacheDir, dir)

	runCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))

	cache, err := wazero.NewCompilationCacheWithDir(dir)
	if err != nil {
		cancel()
		slog.ErrorContext(ctx, "Could not open the PDF library cache", slog.Any("error", err))

		return nil, nil, ErrPDFReader
	}

	closeCache := func() { _ = cache.Close(context.WithoutCancel(ctx)) }

	pool, err := webassembly.Init(webassembly.Config{
		Context: experimental.WithMemoryAllocator(
			runCtx,
			experimental.MemoryAllocatorFunc(reserve),
		),
		MaxTotal: 1,
		MaxIdle:  1,
		// The default would show the container's files to the library.
		FSConfig: wazero.NewFSConfig(),
		Stdout:   io.Discard,
		Stderr:   io.Discard,
		RuntimeConfig: wazero.NewRuntimeConfig().
			WithCoreFeatures(api.CoreFeaturesV2 | experimental.CoreFeaturesExceptionHandling).
			WithCompilationCache(cache).
			WithCloseOnContextDone(true).
			WithMemoryLimitPages(memoryPages),
	})
	if err != nil {
		cancel()
		closeCache()

		// A damaged cache would fail every time.
		_ = os.RemoveAll(dir)
		slog.ErrorContext(ctx, "Could not start the PDF library", slog.Any("error", err))

		return nil, nil, ErrPDFReader
	}

	// Compiling leaves far more memory behind than the sandbox needs.
	debug.FreeOSMemory()

	stopWaiting := context.AfterFunc(ctx, cancel)

	return pool, func() {
		stopWaiting()

		_ = pool.Close()

		cancel()
		closeCache()
	}, nil
}

// sandboxMemory is reserved in full, because growing it would copy it and hold both copies.
// Parts that are never used take no memory from the system.
type sandboxMemory []byte

//nolint:ireturn // The allocator has to return this interface.
func reserve(_, most uint64) experimental.LinearMemory {
	return sandboxMemory(make([]byte, most))
}

func (memory sandboxMemory) Reallocate(size uint64) []byte {
	if size > uint64(len(memory)) {
		return nil
	}

	return memory[:size]
}

func (sandboxMemory) Free() {}

// libraryVersion names the cache after what it was compiled from and with.
func libraryVersion() string {
	versions := []string{"pdfium"}

	info, _ := debug.ReadBuildInfo()
	if info == nil {
		return versions[0]
	}

	for _, module := range info.Deps {
		if module.Path == "github.com/klippa-app/go-pdfium" ||
			module.Path == "github.com/tetratelabs/wazero" {
			versions = append(versions, module.Version)
		}
	}

	return strings.Join(versions, "-")
}

func removeOther(parent, keep string) {
	entries, err := filepath.Glob(filepath.Join(parent, "pdfium*"))
	if err != nil {
		return
	}

	for _, entry := range entries {
		if entry != keep {
			_ = os.RemoveAll(entry)
		}
	}
}

type openPDF struct {
	pdfium.Pdfium

	document references.FPDF_DOCUMENT
}

func (doc *openPDF) read(count int, pages Range, asPictures bool) (PDF, error) {
	result := PDF{PageCount: count}

	if pages.Last == 0 {
		pages.Last = count
	}

	if pages.First < 1 || pages.First > count || pages.Last < pages.First {
		return PDF{}, ErrPageRange
	}

	last := min(pages.Last, count, pages.First+maxCallPages-1)
	textRoom, pictureRoom := maxCallText, maxCallPictures

	for number := pages.First; number <= last; number++ {
		page, fits, err := doc.page(number, asPictures, textRoom, pictureRoom)
		if err != nil && len(result.Pages) == 0 {
			return PDF{}, err
		}

		// The next call starts with a page that failed, and reports why.
		if err != nil || !fits {
			result.NextPage = number

			return result, nil //nolint:nilerr // The pages before it are complete.
		}

		result.Pages = append(result.Pages, page)

		textRoom -= len(page.Text)
		if page.Picture != nil {
			pictureRoom--
		}
	}

	if last < count {
		result.NextPage = last + 1
	}

	return result, nil
}

// page reads one page and reports whether it fits into the room that is left. Only the
// first page of a call is cut, because text is otherwise only divided between pages.
func (doc *openPDF) page(
	number int, asPicture bool, textRoom, pictureRoom int,
) (Page, bool, error) {
	result := Page{Number: number}

	loaded, err := doc.FPDF_LoadPage(
		&requests.FPDF_LoadPage{Document: doc.document, Index: number - 1},
	)
	if err != nil {
		return result, false, ErrPDFPage
	}

	page := requests.Page{ByReference: &loaded.Page}

	// Makes filled-in form fields and notes part of the text and the picture.
	_, err = doc.FPDFPage_Flatten(&requests.FPDFPage_Flatten{Page: page})
	if err != nil {
		return result, false, ErrPDFPage
	}

	if !asPicture {
		err = doc.text(page, &result)
		if err != nil {
			return result, false, ErrPDFPage
		}
	}

	if result.Text != "" {
		result.HasPictures, err = doc.hasPictures(page)
		if err != nil {
			return result, false, ErrPDFPage
		}
	} else {
		if pictureRoom == 0 {
			return result, false, nil
		}

		result.Picture, err = doc.render(page)
		if err != nil {
			return result, false, ErrPDFPage
		}
	}

	_, err = doc.FPDF_ClosePage(&requests.FPDF_ClosePage{Page: loaded.Page})
	if err != nil {
		return result, false, ErrPDFPage
	}

	return result, len(result.Text) <= textRoom, nil
}

func (doc *openPDF) text(page requests.Page, result *Page) error {
	loaded, err := doc.FPDFText_LoadPage(&requests.FPDFText_LoadPage{Page: page})
	if err != nil {
		return ErrPDFPage
	}

	count, err := doc.FPDFText_CountChars(
		&requests.FPDFText_CountChars{TextPage: loaded.TextPage},
	)
	if err != nil {
		return ErrPDFPage
	}

	text := ""
	if count.Count > 0 {
		read, readErr := doc.FPDFText_GetText(&requests.FPDFText_GetText{
			TextPage: loaded.TextPage, Count: min(count.Count, maxCallText+1),
		})
		if readErr != nil {
			return ErrPDFPage
		}

		text = strings.ToValidUTF8(read.Text, "\uFFFD")
	}

	_, err = doc.FPDFText_ClosePage(&requests.FPDFText_ClosePage{TextPage: loaded.TextPage})
	if err != nil {
		return ErrPDFPage
	}

	if unreadable(text) {
		result.Unreadable = true

		return nil
	}

	text = cleanText(text)
	cut := count.Count > maxCallText

	if len(text) > maxCallText {
		end := maxCallText
		for !utf8.RuneStart(text[end]) {
			end--
		}

		text, cut = text[:end], true
	}

	result.Text, result.Cut = text, cut

	return nil
}

// PDFium marks a hyphen at the end of a line with this control character.
const lineHyphen = '\x02'

// unreadable reports whether text is most likely made of the codes of a font instead of
// characters. Such codes turn into control characters and into symbols and accented letters
// of Latin-1, which are rare in every language.
func unreadable(text string) bool {
	var all, wrong int

	for _, char := range text {
		if unicode.IsSpace(char) || char == lineHyphen {
			continue
		}

		all++

		if unicode.IsControl(char) || unicode.Is(unicode.Co, char) ||
			char == unicode.ReplacementChar || char > unicode.MaxASCII && char <= unicode.MaxLatin1 {
			wrong++
		}
	}

	return wrong*unreadableShare > all
}

// cleanText normalizes line ends and drops control characters.
func cleanText(text string) string {
	return strings.TrimSpace(strings.Map(func(char rune) rune {
		switch {
		case char == lineHyphen:
			return '-'
		case char == '\n' || char == '\t':
			return char
		case unicode.IsControl(char) || char == '\ufffe' || char == '\uffff':
			return -1
		default:
			return char
		}
	}, text))
}

// hasPictures looks through the objects of a page. A page with more objects than it checks
// counts as one with pictures, so that nothing goes unmentioned.
func (doc *openPDF) hasPictures(page requests.Page) (bool, error) {
	count, err := doc.FPDFPage_CountObjects(&requests.FPDFPage_CountObjects{Page: page})
	if err != nil {
		return false, ErrPDFPage
	}

	left := maxPageObjects

	for index := range count.Count {
		object, err := doc.FPDFPage_GetObject(
			&requests.FPDFPage_GetObject{Page: page, Index: index},
		)
		if err != nil {
			return false, ErrPDFPage
		}

		found, err := doc.isPicture(object.PageObject, &left, 0)
		if found || err != nil {
			return found, err
		}
	}

	return false, nil
}

func (doc *openPDF) isPicture(
	object references.FPDF_PAGEOBJECT, left *int, depth int,
) (bool, error) {
	*left--
	if *left < 0 || depth > maxFormDepth {
		return true, nil
	}

	kind, err := doc.FPDFPageObj_GetType(&requests.FPDFPageObj_GetType{PageObject: object})
	if err != nil {
		return false, ErrPDFPage
	}

	if kind.Type != enums.FPDF_PAGEOBJ_FORM {
		return kind.Type == enums.FPDF_PAGEOBJ_IMAGE, nil
	}

	count, err := doc.FPDFFormObj_CountObjects(
		&requests.FPDFFormObj_CountObjects{PageObject: object},
	)
	if err != nil {
		return false, ErrPDFPage
	}

	for index := range count.Count {
		inner, err := doc.FPDFFormObj_GetObject(&requests.FPDFFormObj_GetObject{
			PageObject: object, Index: uint64(index),
		})
		if err != nil {
			return false, ErrPDFPage
		}

		found, err := doc.isPicture(inner.PageObject, left, depth+1)
		if found || err != nil {
			return found, err
		}
	}

	return false, nil
}

func (doc *openPDF) render(page requests.Page) (*Picture, error) {
	const (
		white      = 0xffffffff
		pixelBytes = 4
		alpha      = 3
		opaque     = 0xff
	)

	size, err := doc.GetPageSize(&requests.GetPageSize{Page: page})
	if err != nil {
		return nil, ErrPDFPage
	}

	longest := max(size.Width, size.Height)
	if !(size.Width > 0 && size.Height > 0) || math.IsInf(longest, 0) {
		return nil, ErrPDFPage
	}

	width := max(1, int(size.Width/longest*maxPictureSide))
	height := max(1, int(size.Height/longest*maxPictureSide))

	created, err := doc.FPDFBitmap_Create(
		&requests.FPDFBitmap_Create{Width: width, Height: height},
	)
	if err != nil {
		return nil, ErrPDFPage
	}

	_, err = doc.FPDFBitmap_FillRect(&requests.FPDFBitmap_FillRect{
		Bitmap: created.Bitmap, Width: width, Height: height, Color: white,
	})
	if err != nil {
		return nil, ErrPDFPage
	}

	_, err = doc.FPDF_RenderPageBitmap(&requests.FPDF_RenderPageBitmap{
		Bitmap: created.Bitmap, Page: page, SizeX: width, SizeY: height,
		Flags: enums.FPDF_RENDER_FLAG_ANNOT | enums.FPDF_RENDER_FLAG_REVERSE_BYTE_ORDER |
			enums.FPDF_RENDER_FLAG_RENDER_LIMITEDIMAGECACHE,
	})
	if err != nil {
		return nil, ErrPDFPage
	}

	// The buffer is the sandbox's own memory.
	buffer, err := doc.FPDFBitmap_GetBuffer(
		&requests.FPDFBitmap_GetBuffer{Bitmap: created.Bitmap},
	)
	if err != nil || len(buffer.Buffer) < width*height*pixelBytes {
		return nil, ErrPDFPage
	}

	for i := alpha; i < len(buffer.Buffer); i += pixelBytes {
		buffer.Buffer[i] = opaque
	}

	picture, err := encode(&image.RGBA{
		Pix: buffer.Buffer, Stride: width * pixelBytes, Rect: image.Rect(0, 0, width, height),
	}, 1)
	if err != nil {
		return nil, err
	}

	_, err = doc.FPDFBitmap_Destroy(&requests.FPDFBitmap_Destroy{Bitmap: created.Bitmap})
	if err != nil {
		return nil, ErrPDFPage
	}

	return &picture, nil
}
