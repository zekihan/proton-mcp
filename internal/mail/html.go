package mail

import (
	"bytes"
	"errors"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/net/html"
)

type visibleElement struct {
	name  string
	style textStyle
}

// textStyle is what children inherit and may override. Elements that hide everything
// inside them are skipped instead, see hidden and hiddenStyle.
type textStyle struct {
	colors inlineColors
	noSize bool
	inHead bool
	// Set for preformatted text.
	keepsSpace bool
}

type htmlPicture struct {
	source      string
	description string
	data        []byte // Base64 of a picture written into the HTML; source is then its type.
	address     []byte
}

const (
	maxHTMLDepth   = 512
	maxHTMLToken   = 2 << 20
	maxPictures    = 1000
	embeddedPrefix = "data:embedded-"
)

// The address of an img element that holds the picture itself.
var embeddedPicture = regexp.MustCompile(`(?i)\bsrc\s*=\s*(?:` +
	`"(data:(image/[a-z0-9.+-]+);base64,([a-z0-9+/=\s]+))"|` +
	`'(data:(image/[a-z0-9.+-]+);base64,([a-z0-9+/=\s]+))'|` +
	`(data:(image/[a-z0-9.+-]+);base64,([a-z0-9+/=]+)))`)

var embeddedMark = regexp.MustCompile(embeddedPrefix + `\d+`)

// hidesText reports text in an open head, without a size, or in its background's color.
func (style textStyle) hidesText() bool {
	return style.inHead || style.noSize ||
		(style.colors.color != "" && style.colors.color == style.colors.background)
}

func (style textStyle) apply(tag html.Token, values map[string]string) textStyle {
	style.colors = style.colors.apply(values)
	style.inHead = style.inHead || tag.Data == "head"

	space := values["white-space"]
	if space != "" && space != "inherit" {
		style.keepsSpace = strings.HasPrefix(space, "pre")
	} else if tag.Data == "pre" || tag.Data == "textarea" {
		style.keepsSpace = true
	}

	if tag.Data == "font" && slices.ContainsFunc(tag.Attr, func(attr html.Attribute) bool {
		return attr.Key == "size"
	}) {
		style.noSize = false
	}

	size := fontSize(values)
	switch {
	case cssZero.MatchString(size):
		style.noSize = true
	case size != "" && !cssRelativeSize.MatchString(size):
		style.noSize = false
	}

	return style
}

// visibleHTML returns the text a reader of the mail would see, with table cells separated
// and pictures described, and the pictures it shows.
func visibleHTML(raw []byte) (string, []htmlPicture, error) {
	raw, embedded := cutEmbeddedPictures(raw)
	tokens := html.NewTokenizer(bytes.NewReader(raw))
	tokens.SetMaxBuf(maxHTMLToken)

	page := &htmlPage{tokens: tokens, embedded: embedded}
	for kind := tokens.Next(); kind != html.ErrorToken; kind = tokens.Next() {
		page.add(kind)
	}

	if errors.Is(tokens.Err(), html.ErrBufferExceeded) {
		return "", nil, ErrTooLarge
	}

	return strings.TrimSpace(string(page.text)), page.pictures, nil
}

type htmlPage struct {
	layout

	tokens    *html.Tokenizer
	ancestors []visibleElement
	embedded  []htmlPicture
	pictures  []htmlPicture
	deeper    int // Open elements beyond maxHTMLDepth.
}

func (page *htmlPage) add(kind html.TokenType) {
	switch kind { //nolint:exhaustive // Only text and element tokens can contribute visible content.
	case html.StartTagToken, html.SelfClosingTagToken:
		page.open(page.tokens.Token())
	case html.EndTagToken:
		name, _ := page.tokens.TagName()
		if page.deeper > 0 {
			page.deeper--
		} else {
			page.ancestors = closeVisible(page.ancestors, string(name))
		}

		page.endElement(string(name))
	case html.TextToken:
		style := inheritedStyle(page.ancestors)
		if !style.hidesText() {
			page.write(page.restore(page.tokens.Text()), style.keepsSpace)
		}
	default:
		// Comments and declarations have no visible text.
	}
}

func (page *htmlPage) open(tag html.Token) {
	if tag.Data == "body" {
		page.ancestors = closeVisible(page.ancestors, "head")
	}

	values := elementStyle(tag)
	if hidden(tag) || hiddenStyle(values) {
		if !voidElement(tag.Data) {
			skipElement(page.tokens, tag.Data)
		}

		return
	}

	if tag.Data == "img" {
		page.picture(tag, values)
	}

	if !voidElement(tag.Data) {
		if len(page.ancestors) == maxHTMLDepth {
			page.deeper++
		} else {
			page.ancestors = append(page.ancestors, visibleElement{
				name: tag.Data, style: inheritedStyle(page.ancestors).apply(tag, values),
			})
		}
	}

	page.startElement(tag.Data)
}

func (page *htmlPage) picture(tag html.Token, values map[string]string) {
	attrs := make(map[string]string)
	for _, attr := range tag.Attr {
		attrs[attr.Key] = attr.Val
	}

	if inheritedStyle(page.ancestors).inHead ||
		tiny(attrs["width"]) || tiny(attrs["height"]) ||
		tiny(values["width"]) || tiny(values["height"]) {
		return
	}

	description := shorten(string(page.restore([]byte(attrs["alt"]))))
	if description != "" {
		page.write([]byte(" [picture: "+description+"] "), false)
	}

	source := strings.NewReplacer("\n", "", "\r", "", "\t", "").
		Replace(strings.TrimSpace(attrs["src"]))

	found := htmlPicture{source: source, description: description}
	if index, embedded := strings.CutPrefix(source, embeddedPrefix); embedded {
		number, err := strconv.Atoi(index)
		if err != nil || number < 0 || number >= len(page.embedded) {
			return
		}

		found.source, found.data = page.embedded[number].source, page.embedded[number].data
	}

	if source != "" && len(page.pictures) < maxPictures {
		page.pictures = append(page.pictures, found)
	}
}

// tiny reports a width or height of at most one pixel, which only counts opened mail.
func tiny(size string) bool {
	size = strings.TrimSpace(size)

	return cssZero.MatchString(size) || size == "1" || size == "1px"
}

// cutEmbeddedPictures replaces pictures written into the HTML with their index, so that
// the tokenizer needs little memory.
func cutEmbeddedPictures(raw []byte) ([]byte, []htmlPicture) {
	matches := embeddedPicture.FindAllSubmatchIndex(raw, maxPictures)
	if len(matches) == 0 {
		return raw, nil
	}

	const (
		groups       = 3 // Address, type and data for each way to quote.
		indexesOfOne = 2
	)

	var (
		text     []byte
		pictures []htmlPicture
	)

	end := 0

	for index, match := range matches {
		for way := indexesOfOne; way < len(match); way += groups * indexesOfOne {
			if match[way] < 0 {
				continue
			}

			address, kind, data := match[way:], match[way+2:], match[way+4:]
			text = append(text, raw[end:address[0]]...)
			text = append(text, embeddedPrefix+strconv.Itoa(index)...)
			pictures = append(pictures, htmlPicture{
				source: string(raw[kind[0]:kind[1]]), data: raw[data[0]:data[1]],
				address: raw[address[0]:address[1]],
			})
			end = address[1]
		}
	}

	return append(text, raw[end:]...), pictures
}

// restore puts back what cutEmbeddedPictures took out of text that only looked like an
// element, because nothing the reader sees may be missing.
func (page *htmlPage) restore(text []byte) []byte {
	if len(page.embedded) == 0 {
		return text
	}

	return embeddedMark.ReplaceAllFunc(text, func(mark []byte) []byte {
		number, err := strconv.Atoi(string(mark[len(embeddedPrefix):]))
		if err != nil || number >= len(page.embedded) {
			return mark
		}

		return page.embedded[number].address
	})
}

func skipElement(tokens *html.Tokenizer, element string) {
	depth := 1
	for depth > 0 {
		kind := tokens.Next()
		if kind == html.ErrorToken {
			return
		}
		name, _ := tokens.TagName()
		if string(name) != element {
			continue
		}
		if kind == html.EndTagToken {
			depth--
		} else {
			depth++
		}
	}
}

func voidElement(name string) bool {
	switch name {
	case "area", "base", "br", "col", "embed", "hr", "img", "input", "link", "meta",
		"param", "source", "track", "wbr":
		return true
	default:
		return false
	}
}

func inheritedStyle(ancestors []visibleElement) textStyle {
	if len(ancestors) == 0 {
		return textStyle{}
	}

	return ancestors[len(ancestors)-1].style
}

func closeVisible(ancestors []visibleElement, name string) []visibleElement {
	for i, element := range slices.Backward(ancestors) {
		if element.name == name {
			return ancestors[:i]
		}
	}

	return ancestors
}

func elementStyle(tag html.Token) map[string]string {
	for _, attr := range tag.Attr {
		if attr.Key == "style" {
			return declarations(attr.Val)
		}
	}

	return nil
}

func hidden(tag html.Token) bool {
	switch tag.Data {
	case "script",
		"style",
		"title",
		"template",
		"noscript",
		"iframe",
		"svg",
		"math",
		"meta",
		"link":
		return true
	}
	for _, attr := range tag.Attr {
		if attr.Key == "hidden" ||
			(attr.Key == "aria-hidden" && strings.EqualFold(strings.TrimSpace(attr.Val), "true")) {
			return true
		}
	}

	return false
}

func decodeCSSEscape(escape string) string {
	value := strings.TrimRightFunc(escape[1:], unicode.IsSpace)

	code, err := strconv.ParseUint(value, 16, 32)
	if err != nil {
		return escape[1:]
	}

	if code == 0 || code > utf8.MaxRune {
		return "\uFFFD"
	}

	return string(rune(code))
}
