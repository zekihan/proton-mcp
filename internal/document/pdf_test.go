package document

import (
	"bytes"
	"context"
	"errors"
	"image"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zekihan/proton-mcp/internal/document/documenttest"
)

func testReader() *Reader {
	return &Reader{CacheDir: documenttest.CacheDir()}
}

func statement(number string) documenttest.Page {
	return documenttest.Page{Content: documenttest.Lines(
		[]string{"Example Bank statement", "", "Page " + number},
		[]string{"04.12.2026", "EXAMPLE CLOUD", "4,70 USD", "242,38"},
		[]string{"14.12.2026", "EXAMPLE VIDEO", "", "289,90"},
	)}
}

func scan() documenttest.Page {
	return documenttest.Page{Picture: &documenttest.PDFPicture{
		Width: 1000, Height: 1400, Bits: 8,
		Compressed: documenttest.Bomb(bytes.Repeat([]byte{128}, 1000), 1400),
	}}
}

//nolint:gocyclo // Each page is checked for all its fields.
func TestReadPDFTextAndPictures(t *testing.T) {
	mixed := statement("3")
	mixed.Picture = scan().Picture
	raw := documenttest.PDF([]documenttest.Page{statement("1"), scan(), mixed}, "")

	pdf, err := testReader().ReadPDF(t.Context(), raw, Range{First: 1}, false)
	if err != nil {
		t.Fatal(err)
	}

	if pdf.PageCount != 3 || pdf.NextPage != 0 || len(pdf.Pages) != 3 {
		t.Fatalf("unexpected pages %+v", pdf)
	}

	first, second, third := pdf.Pages[0], pdf.Pages[1], pdf.Pages[2]
	if !strings.Contains(first.Text, "04.12.2026 EXAMPLE CLOUD 4,70 USD 242,38") ||
		first.HasPictures || first.Picture != nil || first.Cut {
		t.Errorf("unexpected text page %+v", first)
	}

	if second.Text != "" || second.Picture == nil || second.Picture.Height != maxPictureSide {
		t.Errorf("a page without text must become a picture, got %+v", second)
	}

	if !third.HasPictures || third.Text == "" || third.Picture != nil {
		t.Errorf("a page with text and pictures must say so, got %+v", third)
	}
}

func TestReadPDFShowsUnreadableText(t *testing.T) {
	// The codes of the letters in EBCDIC, as banks print them, with a font that hides it.
	line := `<F0F461F1F261F2F0F2F640C5E7C1D4D7D3C540839396A48440F2F4F24BF3F8>`
	coded := documenttest.Page{Content: "BT /F1 10 Tf 40 700 Td " + line + " Tj ET"}
	raw := documenttest.PDF([]documenttest.Page{statement("1"), coded}, "")

	pdf, err := testReader().ReadPDF(t.Context(), raw, Range{First: 1}, false)
	if err != nil || len(pdf.Pages) != 2 {
		t.Fatalf("unexpected pages %+v, error %v", pdf, err)
	}

	if first := pdf.Pages[0]; first.Unreadable || first.Text == "" {
		t.Errorf("unexpected text page %+v", first)
	}

	if second := pdf.Pages[1]; !second.Unreadable || second.Text != "" || second.Picture == nil {
		t.Errorf("a page with unreadable text must become a picture, got %+v", second)
	}
}

func TestUnreadable(t *testing.T) {
	for text, want := range map[string]bool{
		"": false,
		"04.12.2026 ÖRNEK MAĞAZA İSTANBUL 1.234,56 TL": false,
		"Ödeme için teşekkür ederiz":                   false,
		"Þetta er dæmi um íslenskan texta með ð og þ":  false,
		"Пример выписки 1 234,56":                      false,
		"ðôañòaòðòö@ ÅçÁÔ×ÓÅ@ òôòKóø":                  true,
		"\x13\x14\x15 \x24\x25 A":                      true,
		"\ue001\ue002\ue003":                           true,
	} {
		if unreadable(text) != want {
			t.Errorf("unreadable(%q) = %v", text, !want)
		}
	}
}

func TestReadPDFIncludesFormFields(t *testing.T) {
	page := statement("1")
	page.Field = "FILLED IN"
	pdf, err := testReader().ReadPDF(
		t.Context(), documenttest.PDF([]documenttest.Page{page}, ""), Range{First: 1}, false)
	if err != nil || !strings.Contains(pdf.Pages[0].Text, "FILLED IN") ||
		!strings.Contains(pdf.Pages[0].Text, "EXAMPLE CLOUD") {
		t.Fatalf("unexpected page %+v, error %v", pdf.Pages, err)
	}
}

func TestReadPDFPictureShowsPage(t *testing.T) {
	page := documenttest.Page{Content: "1 0 0 rg 0 421 595 421 re f"}
	pdf, err := testReader().ReadPDF(
		t.Context(), documenttest.PDF([]documenttest.Page{page}, ""), Range{First: 1}, true)
	if err != nil {
		t.Fatal(err)
	}

	decoded, _, err := image.Decode(bytes.NewReader(pdf.Pages[0].Picture.Data))
	if err != nil {
		t.Fatal(err)
	}

	red, green, _, _ := decoded.At(500, 200).RGBA()
	white, _, blue, _ := decoded.At(500, 1400).RGBA()
	if red < 0xf000 || green > 0x1000 || white < 0xf000 || blue < 0xf000 {
		t.Fatal("the page was not drawn in its colors on white")
	}
}

func TestReadPDFInParts(t *testing.T) {
	pages := make([]documenttest.Page, 0, 30)
	for range 30 {
		pages = append(pages, statement("x"))
	}
	raw := documenttest.PDF(pages, "")

	pdf, err := testReader().ReadPDF(t.Context(), raw, Range{First: 1}, false)
	if err != nil || len(pdf.Pages) != 20 || pdf.NextPage != 21 {
		t.Errorf("got %d pages, next %d, error %v", len(pdf.Pages), pdf.NextPage, err)
	}

	pdf, err = testReader().ReadPDF(t.Context(), raw, Range{First: 21, Last: 29}, true)
	if err != nil || len(pdf.Pages) != 4 || pdf.NextPage != 25 {
		t.Errorf("got %d pictures, next %d, error %v", len(pdf.Pages), pdf.NextPage, err)
	}

	pdf, err = testReader().ReadPDF(t.Context(), raw, Range{First: 30, Last: 99}, false)
	if err != nil || len(pdf.Pages) != 1 || pdf.NextPage != 0 {
		t.Errorf("got %d pages, next %d, error %v", len(pdf.Pages), pdf.NextPage, err)
	}
}

func TestReadPDFDividesTextBetweenPages(t *testing.T) {
	long := documenttest.Page{Content: documenttest.Lines(
		[]string{strings.Repeat("example ", 3000)},
	)}
	tooLong := documenttest.Page{Content: documenttest.Lines(
		slices.Repeat([][]string{{strings.Repeat("example ", 1000)}}, 8)...,
	)}
	raw := documenttest.PDF([]documenttest.Page{long, long, tooLong}, "")

	pdf, err := testReader().ReadPDF(t.Context(), raw, Range{First: 1}, false)
	if err != nil || len(pdf.Pages) != 1 || pdf.NextPage != 2 || pdf.Pages[0].Cut {
		t.Errorf("got %d pages, next %d, error %v", len(pdf.Pages), pdf.NextPage, err)
	}

	pdf, err = testReader().ReadPDF(t.Context(), raw, Range{First: 3}, false)
	if err != nil || len(pdf.Pages) != 1 || !pdf.Pages[0].Cut ||
		len(pdf.Pages[0].Text) > maxCallText {
		t.Errorf("a page with too much text must be cut, got next %d, error %v", pdf.NextPage, err)
	}
}

func TestReadPDFRefuses(t *testing.T) {
	many := make([]documenttest.Page, maxPDFPages+1)
	one := []documenttest.Page{statement("1")}

	for name, tt := range map[string]struct {
		want  error
		raw   []byte
		pages Range
	}{
		"password": {
			raw:   documenttest.PDF(one, documenttest.Protected()),
			pages: Range{First: 1}, want: ErrProtected,
		},
		"damaged": {raw: []byte("%PDF-1.7\nnothing"), pages: Range{First: 1}, want: ErrPDF},
		"many pages": {
			raw: documenttest.PDF(many, ""), pages: Range{First: 1}, want: ErrPDFPages,
		},
		"missing page": {
			raw: documenttest.PDF(one, ""), pages: Range{First: 2}, want: ErrPageRange,
		},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := testReader().ReadPDF(t.Context(), tt.raw, tt.pages, false)
			if !errors.Is(err, tt.want) {
				t.Fatalf("error = %v, want %v", err, tt.want)
			}
		})
	}
}

// A page that would draw for hours ends with its time, and the pages before it are kept.
func TestReadPDFStopsInTime(t *testing.T) {
	endless := documenttest.Page{Compressed: documenttest.Bomb(
		[]byte(strings.Repeat("0 0 595 842 re f\n", 1000)), 200,
	)}
	raw := documenttest.PDF([]documenttest.Page{statement("1"), endless}, "")

	ctx, cancel := context.WithTimeout(t.Context(), reserveTime+2*time.Second)
	defer cancel()

	started := time.Now()
	pdf, err := testReader().ReadPDF(ctx, raw, Range{First: 1}, false)
	if err != nil || len(pdf.Pages) != 1 || pdf.NextPage != 2 {
		t.Errorf("got %d pages, next %d, error %v", len(pdf.Pages), pdf.NextPage, err)
	}

	if time.Since(started) > reserveTime+2*time.Second {
		t.Errorf("reading went on for %s", time.Since(started))
	}
}

func TestReaderRemovesOlderCache(t *testing.T) {
	reader := &Reader{CacheDir: t.TempDir()}
	old := filepath.Join(reader.CacheDir, "pdfium-v0")
	blocked := filepath.Join(reader.CacheDir, libraryVersion())
	if os.Mkdir(old, 0o700) != nil || os.WriteFile(blocked, nil, 0o600) != nil {
		t.Fatal("could not prepare the cache")
	}

	raw := documenttest.PDF([]documenttest.Page{statement("1")}, "")
	_, err := reader.ReadPDF(t.Context(), raw, Range{First: 1}, false)
	if !errors.Is(err, ErrPDFReader) {
		t.Fatalf("error = %v, want %v", err, ErrPDFReader)
	}

	_, err = os.Stat(old)
	if !os.IsNotExist(err) {
		t.Error("the cache of an older version was kept")
	}
}
