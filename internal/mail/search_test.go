package mail

import (
	"slices"
	"testing"

	"github.com/emersion/go-imap/v2"
)

func TestTextCriteria(t *testing.T) {
	var forms func(criteria imap.SearchCriteria) []string

	forms = func(criteria imap.SearchCriteria) []string {
		found := criteria.Text
		for _, either := range criteria.Or {
			found = append(append(found, forms(either[0])...), forms(either[1])...)
		}

		return found
	}

	for text, want := range map[string][]string{
		"Total 12": {"Total 12"},
		"fatura":   {"fatura"},
		"Kredi":    {"Kredi", "KREDİ", "KRED=C4=B0"},
		"a=b":      {"a=b", "a=3Db"},
		"özet": {
			"özet", "=C3=B6zet", "ÖZET", "=C3=96ZET",
		},
		"Kartı": {"Kartı", "Kart=C4=B1", "KARTI"},
	} {
		if got := forms(*textCriteria(text)); !slices.Equal(got, want) {
			t.Errorf("forms of %q = %q, want %q", text, got, want)
		}
	}
}
