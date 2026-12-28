package mail

import (
	"fmt"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/emersion/go-imap/v2"
)

// matches compares the addresses and the subject as people read them. Bridge would search
// the encoded headers, where words with other letters than ASCII are never found.
func (query Query) matches(envelope *imap.Envelope) bool {
	return contains(envelope.Subject, query.Subject) &&
		contains(readable(envelope.From), query.From) &&
		contains(readable(envelope.To), query.To)
}

// chunkSize is how many messages to look at together. More than a page would hold too many
// long headers in memory.
func (query Query) chunkSize(limit int) int {
	if query.From == "" && query.To == "" && query.Subject == "" {
		return min(limit+1, maxPageSize)
	}

	return maxPageSize
}

func readable(addrs []imap.Address) string {
	var text strings.Builder
	for _, addr := range addrs {
		fmt.Fprintf(&text, "%s <%s>, ", addr.Name, addr.Addr())
	}

	return text.String()
}

func contains(text, part string) bool {
	return strings.Contains(foldCase(text), foldCase(part))
}

// foldCase also makes the Turkish letters i with and without a dot equal, because capitals
// do not tell which of them was meant.
func foldCase(text string) string {
	return strings.ReplaceAll(strings.ToLower(text), "ı", "i")
}

// textCriteria searches whole messages. Bridge compares the raw message and ignores the case
// of ASCII letters only, so other letters are also looked for in their encoded form.
func textCriteria(text string) *imap.SearchCriteria {
	lower := strings.ToLowerSpecial(unicode.TurkishCase, text)
	first, size := utf8.DecodeRuneInString(lower)

	var forms []string

	for _, form := range []string{
		text, lower, strings.ToUpperSpecial(unicode.TurkishCase, text),
		string(unicode.TurkishCase.ToUpper(first)) + lower[size:],
	} {
		for _, encoded := range []string{form, quotedPrintable(form)} {
			if !slices.ContainsFunc(forms, func(known string) bool {
				return asciiLower(known) == asciiLower(encoded)
			}) {
				forms = append(forms, encoded)
			}
		}
	}

	criteria := &imap.SearchCriteria{Text: []string{forms[0]}}
	for _, form := range forms[1:] {
		criteria = &imap.SearchCriteria{Or: [][2]imap.SearchCriteria{
			{*criteria, {Text: []string{form}}},
		}}
	}

	return criteria
}

func asciiLower(text string) string {
	return strings.Map(func(char rune) rune {
		if char <= unicode.MaxASCII {
			return unicode.ToLower(char)
		}

		return char
	}, text)
}

// quotedPrintable encodes text the way Bridge writes bodies, without breaking lines.
func quotedPrintable(text string) string {
	var encoded strings.Builder

	for _, char := range []byte(text) {
		if char == '=' || char > unicode.MaxASCII {
			fmt.Fprintf(&encoded, "=%02X", char)
		} else {
			encoded.WriteByte(char)
		}
	}

	return encoded.String()
}
