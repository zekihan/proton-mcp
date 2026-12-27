package mail

import (
	"bytes"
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
}

// hidesText reports text in an open head, without a size, or in its background's color.
func (style textStyle) hidesText() bool {
	return style.inHead || style.noSize ||
		(style.colors.color != "" && style.colors.color == style.colors.background)
}

func (style textStyle) apply(tag html.Token, values map[string]string) textStyle {
	style.colors = style.colors.apply(values)
	style.inHead = style.inHead || tag.Data == "head"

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

func visibleHTML(raw []byte) string {
	tokens := html.NewTokenizer(bytes.NewReader(raw))
	var text strings.Builder
	var ancestors []visibleElement
	for kind := tokens.Next(); kind != html.ErrorToken; kind = tokens.Next() {
		switch kind { //nolint:exhaustive // Only text and element tokens can contribute visible content.
		case html.StartTagToken, html.SelfClosingTagToken:
			tag := tokens.Token()
			if tag.Data == "body" {
				ancestors = closeVisible(ancestors, "head")
			}
			values := elementStyle(tag)
			if hidden(tag) || hiddenStyle(values) {
				if !voidElement(tag.Data) {
					skipElement(tokens, tag.Data)
				}

				continue
			}
			if !voidElement(tag.Data) {
				ancestors = append(ancestors, visibleElement{
					name: tag.Data, style: inheritedStyle(ancestors).apply(tag, values),
				})
			}
			blockBreak(&text, tag.Data)
		case html.EndTagToken:
			name, _ := tokens.TagName()
			ancestors = closeVisible(ancestors, string(name))
			blockBreak(&text, string(name))
		case html.TextToken:
			if !inheritedStyle(ancestors).hidesText() {
				text.Write(tokens.Text())
			}
		default:
			// Comments and declarations have no visible text.
		}
	}

	return strings.TrimSpace(text.String())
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

func blockBreak(text *strings.Builder, name string) {
	switch name {
	case "br", "p", "div", "section", "article", "blockquote", "li", "tr", "pre",
		"h1", "h2", "h3", "h4", "h5", "h6":
		if text.Len() > 0 {
			text.WriteByte('\n')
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
