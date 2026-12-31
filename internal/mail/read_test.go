package mail

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

func alternatives(plain, html string) []byte {
	return []byte("From: shop@example.com\nContent-Type: multipart/alternative; boundary=b\n\n" +
		"--b\nContent-Type: text/plain\n\n" + plain + "\n" +
		"--b\nContent-Type: text/html\n\n" + html + "\n--b--\n")
}

func TestVisibleHTMLSeparatesCells(t *testing.T) {
	for name, tt := range map[string]struct{ markup, want string }{
		"row":         {`<table><tr><td>Plan</td><td>4,70 USD</td></tr></table>`, "Plan | 4,70 USD"},
		"rows":        {"<table>\n<tr>\n<th>Plan</th>\n<th>Price</th>\n</tr>\n<tr><td>A<td>1</table>", "Plan | Price\nA | 1"},
		"blocks":      {`<tr><td><div>Plan</div></td><td><p>1</p></td></tr>`, "Plan | 1"},
		"empty cells": {`<table><tr><td> </td><td>A</td><td><img src="x"></td><td>B</td></tr></table>`, "A | B"},
		"one cell":    {`<table><tr><td>A</td></tr><tr><td>B</td></tr></table>`, "A\nB"},
		//nolint:lll // Markup reads better on one line.
		"nested":       {`<table><tr><td>A</td><td><table><tr><td>B</td><td>C</td></tr></table></td></tr></table>`, "A | B | C"},
		"nested first": {`<table><tr><td><table><tr><td>A</td></tr></table></td><td>B</td></tr></table>`, "A | B"},
		"text around":  {`Before<table><tr><td>A</td><td>B</td></tr></table>after`, "Before\nA | B\nafter"},
		"wrapped text": {"<p>Your   order\n  is <b>paid</b>.</p>", "Your order is paid."},
		"preformatted": {"<pre>a  b\nc</pre>", "a  b\nc"},
		"hidden cell":  {`<table><tr><td>A</td><td style="display:none">x</td><td>B</td></tr></table>`, "A | B"},
	} {
		t.Run(name, func(t *testing.T) {
			if got := visibleText(t, tt.markup); got != tt.want {
				t.Fatalf("got %q, want %q", got, tt.want)
			}
		})
	}
}

func TestReadChoosesVersion(t *testing.T) {
	const receipt = "<p>Example Video charged 289,90 TRY to your card today</p>"

	for name, tt := range map[string]struct {
		plain, html, format   string
		body, used, otherwise string
	}{
		"short text":     {"Open a browser", receipt, "", "289,90", formatHTML, formatPlain},
		"full text":      {"Example Video charged 289,90", receipt, "", "charged 289,90", formatPlain, formatHTML},
		"asked for text": {"Open in a browser", receipt, formatPlain, "Open in", formatPlain, formatHTML},
		"asked for HTML": {"Example Video charged 1", receipt, formatHTML, "289,90", formatHTML, formatPlain},
		"no text":        {" ", receipt, formatPlain, "289,90", formatHTML, ""},
		"equal default":  {"Paid", "<p>Paid</p>", "", "Paid", formatPlain, formatHTML},
		"equal plain":    {"Paid", "<p>Paid</p>", formatPlain, "Paid", formatPlain, formatHTML},
		"equal HTML":     {"Paid", "<p>Paid</p>", formatHTML, "Paid", formatHTML, formatPlain},
	} {
		t.Run(name, func(t *testing.T) {
			msg, err := Read(alternatives(tt.plain, tt.html), ReadOptions{Format: tt.format})
			if err != nil || !strings.Contains(msg.Body, tt.body) || msg.Format != tt.used ||
				msg.OtherFormat != tt.otherwise {
				t.Fatalf("got %+v, error %v", msg, err)
			}
		})
	}

	_, err := Read(alternatives("a", "b"), ReadOptions{Format: "markdown"})
	if !errors.Is(err, ErrInput) {
		t.Errorf("error = %v, want %v", err, ErrInput)
	}
}

func TestReadDistinguishesAlternativesFromMixedParts(t *testing.T) {
	raw := []byte("Content-Type: multipart/mixed; boundary=m\n\n--m\n" +
		string(alternatives("Paid", "<p>Paid</p>")) + "\n--m--\n")
	msg, err := Read(raw, ReadOptions{})
	if err != nil || msg.Format != formatPlain || msg.OtherFormat != formatHTML {
		t.Errorf("nested alternatives: formats %q, %q, error %v", msg.Format, msg.OtherFormat, err)
	}
	inspected, err := Inspect(raw)
	if err != nil || inspected.Body != "Paid" || inspected.HTMLBody != "" {
		t.Errorf("expected one copy of the text in the preview, error %v", err)
	}

	mixed := strings.Replace(string(alternatives("Part one", "<p>Part two</p>")),
		"multipart/alternative", "multipart/mixed", 1)
	msg, err = Read([]byte(mixed), ReadOptions{})
	if err != nil || msg.OtherFormat != "" || msg.Body != "Part one\n\nPart two" {
		t.Errorf("expected one version with both mixed parts, error %v", err)
	}

	invitation := "Content-Type: multipart/alternative; boundary=invite\n\n--invite\n" + mixed +
		"\n--invite\nContent-Type: text/calendar; method=REQUEST\n\nBEGIN:VCALENDAR\nEND:VCALENDAR\n--invite--\n"
	msg, err = Read([]byte(invitation), ReadOptions{})
	if err != nil || msg.OtherFormat != "" || msg.Body != "Part one\n\nPart two" {
		t.Errorf("expected one readable version alongside the calendar, error %v", err)
	}
}

func TestReadShowsNamesInTheirLetters(t *testing.T) {
	msg, err := Read([]byte("From: =?utf-8?q?=C3=96rnek_Bankas=C4=B1?= <a@example.com>\n"+
		"To: b@example.com, =?utf-8?q?=E2=80=AEmoc=2E=22?= <c@example.com>\n\nbody"), ReadOptions{})
	if err != nil {
		t.Fatal(err)
	}

	if want := []string{`"Örnek Bankası" <a@example.com>`}; !slices.Equal(msg.From, want) {
		t.Errorf("From = %q, want %q", msg.From, want)
	}

	// Characters that change the reading direction must not hide what follows.
	want := []string{"<b@example.com>", `"\u202emoc.\"" <c@example.com>`}
	if !slices.Equal(msg.To, want) {
		t.Errorf("To = %q, want %q", msg.To, want)
	}
}

func TestReadReturnsBodyInParts(t *testing.T) {
	line := "Ücret 289,90 ₺\n"
	whole := strings.TrimSpace(strings.Repeat(line, 500))
	raw := []byte("From: shop@example.com\nContent-Type: text/plain; charset=utf-8\n\n" + whole)

	var body strings.Builder
	for offset, parts := 0, 0; ; parts++ {
		msg, err := Read(raw, ReadOptions{Offset: offset, Limit: 1000})
		if err != nil || len(msg.Body) > 1000 || msg.BodyLength != len(whole) || parts > 20 {
			t.Fatalf("unexpected part %+v, error %v", msg, err)
		}
		body.WriteString(msg.Body)
		if msg.NextOffset == 0 {
			break
		}
		if !strings.HasSuffix(msg.Body, "\n") || !msg.Truncated {
			t.Fatal("a part must end with a line")
		}
		offset = msg.NextOffset
	}
	if body.String() != whole {
		t.Fatal("the parts do not add up to the body")
	}

	_, err := Read(raw, ReadOptions{Offset: len(whole) + 1})
	if !errors.Is(err, ErrInput) {
		t.Errorf("error = %v, want %v", err, ErrInput)
	}
}

//nolint:gocyclo // One mail holds every kind of file.
func TestReadNumbersFilesAndPictures(t *testing.T) {
	raw := []byte(strings.ReplaceAll(`From: shop@example.com
Content-Type: multipart/mixed; boundary=m

--m
Content-Type: multipart/related; boundary=r

--r
Content-Type: text/html

<img src="cid:logo@example.com" alt="Example Shop">
<img src="https://img.example.com/receipt.png?id=1" alt="Receipt
 of December">
<img src="https://img.example.com/receipt.png?id=1">
<img src="//cdn.example.com/a.png">
<img src="https://track.example.com/open" width="1" height="1">
<div style="font-size:0"><img src="http://plain.example.com/b.png" alt="Total"></div>
<div style="display:none"><img src="https://hidden.example.com/c.png" alt="Hidden"></div>
<img src="data:image/gif;base64,R0lGODdh" alt="Code">
<img src="file:///etc/passwd"><img src="/relative.png">
--r
Content-Type: image/png
Content-ID: <logo@example.com>
Content-Transfer-Encoding: base64

AAAA
--r--
--m
Content-Type: application/pdf; name=invoice.pdf
Content-Disposition: attachment
Content-Transfer-Encoding: base64

JVBERi0=
--m--
`, "\n", "\r\n"))

	msg, err := Read(raw, ReadOptions{})
	if err != nil {
		t.Fatal(err)
	}

	for _, description := range []string{"Example Shop", "Receipt of December", "Total", "Code"} {
		if !strings.Contains(msg.Body, "[picture: "+description+"]") {
			t.Errorf("body %q misses %q", msg.Body, description)
		}
	}
	if strings.Contains(msg.Body, "Hidden") {
		t.Error("the body describes a hidden picture")
	}

	want := []Attachment{
		{
			Number:      1,
			Type:        "image/png",
			Size:        3,
			Embedded:    true,
			Description: "Example Shop",
			contentID:   "logo@example.com",
		},
		{Number: 2, Type: "application/pdf", Name: "invoice.pdf", Size: 5},
		{Number: 3, Type: "image/gif", Size: 6, Embedded: true, Description: "Code"},
	}
	if !slices.Equal(msg.Attachments, want) {
		t.Errorf("attachments = %+v, want %+v", msg.Attachments, want)
	}

	hosts := make([]string, 0, len(msg.LinkedPictures))
	for i, picture := range msg.LinkedPictures {
		if picture.Number != i+1 {
			t.Errorf("picture %d has number %d", i+1, picture.Number)
		}
		hosts = append(hosts, picture.Host)
	}
	if !slices.Equal(hosts, []string{"img.example.com", "cdn.example.com", "plain.example.com"}) {
		t.Errorf("unexpected linked pictures %+v", msg.LinkedPictures)
	}

	for number, content := range map[int]string{1: "\x00\x00\x00", 2: "%PDF-", 3: "GIF87a"} {
		_, got, readErr := ReadAttachment(raw, number)
		if readErr != nil || string(got) != content {
			t.Errorf("attachment %d = %q, error %v", number, got, readErr)
		}
	}

	for _, number := range []int{-1, 0, 4} {
		_, _, readErr := ReadAttachment(raw, number)
		if !errors.Is(readErr, ErrNoAttachment) {
			t.Errorf("attachment %d: error = %v, want %v", number, readErr, ErrNoAttachment)
		}
	}

	_, address, err := LinkedPictureURL(raw, 2)
	if err != nil || address != "https://cdn.example.com/a.png" {
		t.Errorf("address = %q, error %v", address, err)
	}
}

func TestReadRefusesOversizedParts(t *testing.T) {
	const mixed = "Content-Type: multipart/mixed; boundary=b\n\n"

	for name, raw := range map[string]string{
		"parts":       mixed + strings.Repeat("--b\n\nx\n", maxParts+1),
		"part header": mixed + "--b\n" + strings.Repeat("a: b\n", maxHeaderBytes/5+1),
		"dashed":      mixed + "--b\n" + strings.Repeat("--a: b\n", maxHeaderBytes/7+1),
		"text":        "\n" + strings.Repeat("x", maxTextBytes+1),
		"tag":         "Content-Type: text/html\n\n<p title=\"" + strings.Repeat("x", 2*maxHTMLToken) + "\">",
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Read([]byte(raw), ReadOptions{})
			if !errors.Is(err, ErrTooLarge) {
				t.Fatalf("error = %v, want %v", err, ErrTooLarge)
			}
		})
	}
}

func TestReadKeepsTextThatLooksEmbedded(t *testing.T) {
	const sentence = "data:image/png;base64,please pay account 12345 today."

	for name, markup := range map[string]string{
		"text":            "<p>Hi " + sentence + "</p>",
		"text of element": `<p>Hi src="data:image/png;base64,please pay account 12345 today"</p>`,
	} {
		if got := visibleText(t, markup); !strings.Contains(got, "please pay account 12345 today") {
			t.Errorf("%s: got %q", name, got)
		}
	}

	raw := "From: a@example.com\nContent-Type: text/html\n\n" +
		"<img src=data:image/gif;base64,R0lGODdhAQ alt=Total width=600>" +
		"<img alt='Wrapped' src='data:image/gif;base64,R0lG\n\t ODdh'>"

	msg, err := Read([]byte(raw), ReadOptions{})
	if err != nil || msg.Body != "[picture: Total] [picture: Wrapped]" ||
		len(msg.Attachments) != 2 {
		t.Fatalf("got %+v, error %v", msg, err)
	}

	for number, want := range map[int]string{1: "GIF87a\x01", 2: "GIF87a"} {
		_, content, readErr := ReadAttachment([]byte(raw), number)
		if readErr != nil || string(content) != want {
			t.Errorf("picture %d = %q, error %v", number, content, readErr)
		}
	}
}

func TestReadAllowsLongBodiesAfterDashes(t *testing.T) {
	body := "--></style>\n" + strings.Repeat(
		"<p class=3D\"x\">a: line without any break</p>\n",
		40_000,
	)

	msg, err := Read([]byte("From: a@example.com\n\n"+body), ReadOptions{Limit: 100})
	if err != nil || msg.BodyLength != len(body) {
		t.Fatalf("read %d bytes, error %v", msg.BodyLength, err)
	}
}

func TestInspectShowsEveryPlainAlternative(t *testing.T) {
	raw := "Content-Type: multipart/alternative; boundary=b\n\n" +
		"--b\nContent-Type: text/plain\n\nfirst\n--b\nContent-Type: text/plain\n\nsecond\n--b--\n"

	msg, err := Inspect([]byte(raw))
	if err != nil || !strings.Contains(msg.Body, "first") || !strings.Contains(msg.Body, "second") {
		t.Fatalf("got %q, error %v", msg.Body, err)
	}
}
