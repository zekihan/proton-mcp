package mail

import (
	"slices"
	"strings"

	"github.com/emersion/go-message/mail"
)

const (
	protonAuthServer = "mail.protonmail.ch"
	protonDomain     = ".protonmail.ch"
	externalOrigin   = "external"
)

// senderVerified reports whether Proton's own DMARC checks passed for the only From address.
// Anyone can put a passing result into a mail, so every result has to pass, and mail that
// Proton did not receive itself, such as imported mail, has no result of its own.
func senderVerified(header *mail.Header) bool {
	from := headerValues(header, "From")
	addrs, err := header.AddressList("From")
	if err != nil || len(from) != 1 || len(addrs) != 1 || !receivedByProton(header) {
		return false
	}

	_, domain, found := strings.CutLast(addrs[0].Address, "@")
	if !found || domain == "" {
		return false
	}

	checked := false

	for _, value := range headerValues(header, "Authentication-Results") {
		for _, dmarc := range protonDMARC(value) {
			if dmarc.result != "pass" || !strings.EqualFold(dmarc.domain, domain) {
				return false
			}

			checked = true
		}
	}

	return checked
}

func headerValues(header *mail.Header, name string) []string {
	var values []string
	for fields := header.FieldsByKey(name); fields.Next(); {
		values = append(values, fields.Value())
	}

	return values
}

// receivedByProton reports whether Proton's mail server added the newest Received header
// and Proton marks the mail as received from outside.
func receivedByProton(header *mail.Header) bool {
	received := headerValues(header, "Received")
	origins := headerValues(header, "X-Pm-Origin")
	if len(received) == 0 || len(origins) == 0 ||
		slices.ContainsFunc(origins, func(origin string) bool {
			return strings.TrimSpace(origin) != externalOrigin
		}) {
		return false
	}

	fields := strings.Fields(withoutComments(received[0]))
	by := slices.Index(fields, "by")

	return by >= 0 && by+1 < len(fields) &&
		strings.HasSuffix(strings.ToLower(strings.TrimRight(fields[by+1], ";")), protonDomain)
}

type dmarcResult struct {
	result string
	domain string
}

// protonDMARC returns the DMARC results of one Authentication-Results header if it names
// Proton's server.
func protonDMARC(value string) []dmarcResult {
	parts := strings.Split(withoutComments(value), ";")

	server := strings.Fields(parts[0])
	if len(server) == 0 || !strings.EqualFold(server[0], protonAuthServer) {
		return nil
	}

	var results []dmarcResult

	for _, part := range parts[1:] {
		part = strings.ReplaceAll(strings.ReplaceAll(part, " =", "="), "= ", "=")

		var (
			found dmarcResult
			dmarc bool
		)

		for i, field := range strings.Fields(strings.ToLower(part)) {
			key, val, _ := strings.Cut(field, "=")
			switch {
			case i == 0:
				method, _, _ := strings.Cut(key, "/")
				dmarc = method == "dmarc"
				found.result = val
			case key == "header.from":
				found.domain = strings.Trim(val, `"`)
			}
		}

		if dmarc {
			results = append(results, found)
		}
	}

	return results
}

// withoutComments drops the parenthesized comments of a structured header, which can hold
// anything.
func withoutComments(value string) string {
	var (
		text            strings.Builder
		depth           int
		quoted, escaped bool
	)

	for _, char := range value {
		switch {
		case escaped:
			escaped = false
		case char == '\\':
			escaped = true
		case char == '"' && depth == 0:
			quoted = !quoted
		case char == '(' && !quoted:
			depth++

			continue
		case char == ')' && depth > 0:
			depth--
			text.WriteByte(' ')

			continue
		}

		if depth == 0 {
			text.WriteRune(char)
		}
	}

	return text.String()
}
