package mail

import (
	"bytes"
	"unicode"
	"unicode/utf8"
)

const (
	cellSeparator = " | "
	maxTableDepth = 64
)

// layout writes the text of an HTML page as lines. White space collapses as in a browser,
// and the cells of a table row share a line.
type layout struct {
	text []byte
	rows []int // Where the open row of each open table starts.
	cell int   // The outermost table, counted from 1, with a cell that has no text yet.
	gap  bool  // White space is due before the next word.
}

func (page *layout) startElement(name string) {
	switch name {
	case "table":
		page.lineBreak(false)

		if len(page.rows) < maxTableDepth {
			page.rows = append(page.rows, len(page.text))
		}
	case "tr":
		page.startRow()
	case "td", "th":
		if len(page.rows) == 0 {
			page.rows = append(page.rows, len(page.text))
		}

		if page.cell == 0 {
			page.cell = len(page.rows)
		}
	default:
		if breaks, spaced := breaksLine(name); breaks {
			page.lineBreak(spaced)
		}
	}
}

func (page *layout) endElement(name string) {
	switch name {
	case "table":
		page.closeCell()
		page.lineBreak(false)

		if len(page.rows) > 0 {
			page.rows = page.rows[:len(page.rows)-1]
		}
	case "tr":
		page.closeCell()
		page.lineBreak(false)
	case "td", "th":
		page.closeCell()
		page.gap = true
	default:
		if breaks, spaced := breaksLine(name); breaks {
			page.lineBreak(spaced)
		}
	}
}

func (page *layout) startRow() {
	page.closeCell()
	page.lineBreak(false)

	if len(page.rows) == 0 {
		page.rows = append(page.rows, 0)
	}

	page.rows[len(page.rows)-1] = len(page.text)
}

// closeCell forgets a cell of the innermost table that stayed empty.
func (page *layout) closeCell() {
	if page.cell >= len(page.rows) {
		page.cell = 0
	}
}

// lineBreak ends the line. Paragraphs and br elements can leave one line empty.
func (page *layout) lineBreak(spaced bool) {
	if page.cell != 0 || len(page.text) == 0 {
		return
	}

	page.gap = false

	enough := "\n"
	if spaced {
		enough = "\n\n"
	}

	if !bytes.HasSuffix(page.text, []byte(enough)) {
		page.text = append(page.text, '\n')
	}
}

func (page *layout) write(chunk []byte, keepSpace bool) {
	if len(bytes.TrimSpace(chunk)) == 0 {
		if keepSpace && page.cell == 0 {
			page.text = append(page.text, chunk...)
		} else {
			page.gap = page.gap || len(chunk) > 0
		}

		return
	}

	page.fillCell()

	if keepSpace {
		page.writeGap()
		page.text = append(page.text, chunk...)

		return
	}

	first, _ := utf8.DecodeRune(chunk)
	page.gap = page.gap || unicode.IsSpace(first)

	for word := range bytes.FieldsSeq(chunk) {
		page.writeGap()
		page.text = append(page.text, word...)
		page.gap = true
	}

	last, _ := utf8.DecodeLastRune(chunk)
	page.gap = unicode.IsSpace(last)
}

func (page *layout) writeGap() {
	if page.gap && len(page.text) > 0 && page.text[len(page.text)-1] != '\n' &&
		page.text[len(page.text)-1] != ' ' {
		page.text = append(page.text, ' ')
	}

	page.gap = false
}

// fillCell separates the first text of a cell from the cells before it in the row.
func (page *layout) fillCell() {
	if page.cell == 0 {
		return
	}

	row := page.cell - 1
	page.cell = 0

	filled := bytes.TrimRightFunc(page.text, unicode.IsSpace)
	if len(filled) <= page.rows[row] {
		return
	}

	page.text = append(page.text[:len(filled)], cellSeparator...)
	page.gap = false

	for inner := row + 1; inner < len(page.rows); inner++ {
		page.rows[inner] = len(page.text)
	}
}

func breaksLine(name string) (bool, bool) {
	switch name {
	case "br", "p", "h1", "h2", "h3", "h4", "h5", "h6", "hr", "ul", "ol", "dl", "blockquote":
		return true, true
	case "div", "section", "article", "li", "pre", "dt", "dd", "header", "footer", "main",
		"center", "address", "caption", "fieldset":
		return true, false
	default:
		return false, false
	}
}
