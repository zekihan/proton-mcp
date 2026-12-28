// Package documenttest builds made-up PDFs and pictures for tests.
package documenttest

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"os"
	"path/filepath"
	"strings"
)

// Font is the resource name of the font that every page can use.
const Font = "F1"

// CacheDir is shared by all tests on a machine, so that the PDF library compiles once.
func CacheDir() string {
	return filepath.Join(os.TempDir(), "proton-mcp-test")
}

// Page is one PDF page of 595 by 842 points.
type Page struct {
	// Content holds drawing operators. It is compressed.
	Content string
	// Compressed replaces Content with a finished zlib stream.
	Compressed []byte
	// Field is the value of a form field on the page.
	Field string
	// Picture is drawn over the whole page when it is set.
	Picture *PDFPicture
}

// PDFPicture is a picture with 8 bits of gray for each pixel, or fewer.
type PDFPicture struct {
	Compressed []byte
	Width      int
	Height     int
	Bits       int
}

// PDF writes a document. Extra goes into its trailer.
func PDF(pages []Page, extra string) []byte {
	const (
		header    = 4 // Catalog, page tree, font and an unused object.
		perPage   = 3
		pageTree  = 2
		firstPage = header + 1
		toPicture = 2
	)

	var (
		doc     bytes.Buffer
		offsets []int
	)

	object := func(body string, stream []byte) {
		offsets = append(offsets, doc.Len())
		fmt.Fprintf(&doc, "%d 0 obj\n%s\n", len(offsets), body)

		if stream != nil {
			doc.WriteString("stream\n")
			doc.Write(stream)
			doc.WriteString("\nendstream\n")
		}

		doc.WriteString("endobj\n")
	}

	doc.WriteString("%PDF-1.7\n")

	kids := make([]string, 0, len(pages))
	for i := range pages {
		kids = append(kids, fmt.Sprintf("%d 0 R", firstPage+i*perPage))
	}

	object(fmt.Sprintf("<< /Type /Catalog /Pages %d 0 R >>", pageTree), nil)
	object(fmt.Sprintf("<< /Type /Pages /Count %d /Kids [%s] >>",
		len(pages), strings.Join(kids, " ")), nil)
	object("<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>", nil)
	object("null", nil)

	for i, page := range pages {
		number := firstPage + i*perPage
		content := page.Compressed

		if content == nil {
			drawn := page.Content
			if page.Picture != nil {
				drawn += "\nq 595 0 0 842 0 0 cm /P1 Do Q"
			}

			content = Compress([]byte(drawn))
		}

		resources := "/Font << /" + Font + " 3 0 R >>"
		if page.Picture != nil {
			resources += fmt.Sprintf(" /XObject << /P1 %d 0 R >>", number+toPicture)
		}

		if page.Field != "" {
			resources += fmt.Sprintf(" >> /Annots [<< /Type /Annot /Subtype /Widget /FT /Tx "+
				"/F 4 /T (field) /V (%s) /Rect [40 600 240 620] /AP << /N %d 0 R >> >>] /Unused <<",
				page.Field, number+toPicture)
		}

		object(fmt.Sprintf("<< /Type /Page /Parent %d 0 R /MediaBox [0 0 595 842] "+
			"/Contents %d 0 R /Resources << %s >> >>", pageTree, number+1, resources), nil)
		object(fmt.Sprintf("<< /Filter /FlateDecode /Length %d >>", len(content)), content)

		if page.Field != "" {
			drawn := fmt.Sprintf("BT /%s 10 Tf 2 4 Td (%s) Tj ET", Font, page.Field)
			object(fmt.Sprintf("<< /Type /XObject /Subtype /Form /BBox [0 0 200 20] "+
				"/Resources << /Font << /%s 3 0 R >> >> /Length %d >>", Font, len(drawn)),
				[]byte(drawn))

			continue
		}

		if page.Picture == nil {
			object("null", nil)

			continue
		}

		object(fmt.Sprintf("<< /Type /XObject /Subtype /Image /Width %d /Height %d "+
			"/ColorSpace /DeviceGray /BitsPerComponent %d /Filter /FlateDecode /Length %d >>",
			page.Picture.Width, page.Picture.Height, page.Picture.Bits,
			len(page.Picture.Compressed)), page.Picture.Compressed)
	}

	start := doc.Len()
	fmt.Fprintf(&doc, "xref\n0 %d\n0000000000 65535 f \n", len(offsets)+1)

	for _, offset := range offsets {
		fmt.Fprintf(&doc, "%010d 00000 n \n", offset)
	}

	fmt.Fprintf(&doc, "trailer\n<< /Size %d /Root 1 0 R %s >>\nstartxref\n%d\n%%%%EOF\n",
		len(offsets)+1, extra, start)

	return doc.Bytes()
}

// Protected is a trailer entry that asks for a password.
func Protected() string {
	const keyBytes = 32

	return "/ID [<00> <00>] /Encrypt << /Filter /Standard /V 1 /R 2 /P -4 /O <" +
		strings.Repeat("11", keyBytes) + "> /U <" + strings.Repeat("22", keyBytes) + "> >>"
}

// Lines draws rows of text, with the cells of a row apart from each other.
func Lines(rows ...[]string) string {
	const (
		top     = 800
		leading = 14
		column  = 150
		margin  = 40
	)

	var content strings.Builder

	for row, cells := range rows {
		for cell, text := range cells {
			fmt.Fprintf(&content, "BT /%s 10 Tf %d %d Td (%s) Tj ET\n",
				Font, margin+cell*column, top-row*leading, text)
		}
	}

	return content.String()
}

// Compress returns a zlib stream.
func Compress(raw []byte) []byte {
	return Bomb(raw, 1)
}

// Bomb returns a zlib stream of the repeated content without holding it in memory.
func Bomb(raw []byte, count int) []byte {
	var stream bytes.Buffer

	writer := zlib.NewWriter(&stream)
	for range count {
		_, err := writer.Write(raw)
		if err != nil {
			panic(err) // Writing to a buffer cannot fail.
		}
	}

	_ = writer.Close()

	return stream.Bytes()
}

// PNG returns a black picture of any size with the given header fields.
func PNG(width, height, depth, colorType, interlace, bitsPerPixel int) []byte {
	const byteBits = 8

	line := make([]byte, 1+(width*bitsPerPixel+byteBits-1)/byteBits)

	rows := height
	if interlace != 0 {
		rows *= 2 // More than every pass needs.
	}

	picture := PNGHeader(width, height, depth, colorType, interlace)
	picture = append(picture, chunk("IDAT", Bomb(line, rows))...)

	return append(picture, chunk("IEND", nil)...)
}

// PNGHeader returns the start of a picture without its pixels.
//
//nolint:gosec // The test values fit.
func PNGHeader(width, height, depth, colorType, interlace int) []byte {
	header := binary.BigEndian.AppendUint32(nil, uint32(width))
	header = binary.BigEndian.AppendUint32(header, uint32(height))
	header = append(header, byte(depth), byte(colorType), 0, 0, byte(interlace))

	return append([]byte("\x89PNG\r\n\x1a\n"), chunk("IHDR", header)...)
}

func chunk(kind string, data []byte) []byte {
	body := append([]byte(kind), data...)
	whole := binary.BigEndian.AppendUint32(nil, uint32(len(data))) //nolint:gosec // Test sizes fit.
	whole = append(whole, body...)

	return binary.BigEndian.AppendUint32(whole, crc32.ChecksumIEEE(body))
}
