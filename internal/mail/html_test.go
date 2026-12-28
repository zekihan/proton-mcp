package mail

import (
	"strings"
	"testing"
)

func visibleText(t *testing.T, markup string) string {
	t.Helper()
	text, _, err := visibleHTML([]byte(markup))
	if err != nil {
		t.Fatal(err)
	}

	return text
}

func TestVisibleHTMLSuppressesHiddenContent(t *testing.T) {
	cases := map[string]string{
		"aria":           `<div aria-hidden="TRUE">hidden text</div>`,
		"offscreen-left": `<div style="left:-9999px; position:absolute">hidden text</div>`,
		"offscreen-top":  `<div style="top:-1000px; position:fixed">hidden text</div>`,
		"indent":         `<div style="text-indent:-100px">hidden text</div>`,
		"clip":           `<div style="clip:rect(1px,1px,1px,1px)">hidden text</div>`,
		"clip-path":      `<div style="clip-path:inset(50%)">hidden text</div>`,
		"clip-circle":    `<div style="clip-path:circle(0 at 50% 50%)">hidden text</div>`,
		"width":          `<div style="width:0; overflow:hidden">hidden text</div>`,
		"height":         `<div style="height:0px; overflow:hidden">hidden text</div>`,
		"max-height":     `<div style="max-height:0">hidden text</div>`,
		"same-color":     `<div style="color:white;background:#fff">hidden text</div>`,
		"inherited-background": `<div style="background-color:#fff">` +
			`<span style="color:rgb(255 255 255)">hidden text</span></div>`,
		"inherited-color": `<div style="color:white"><span style="background:white">hidden text</span></div>`,
		"important":       `<div style="display:none!important;display:block">hidden text</div>`,
		"template":        `<template><div>hidden text</div></template>`,
		"noscript":        `<noscript>hidden text</noscript>`,
		"title":           `<title>hidden text</title>`,
		"head":            `<head>hidden text<title>x</title></head>`,
		"head-script":     `<head><script>"</head>hidden text"</script>hidden text</head>`,
		"no-size":         `<div style="font-size:0">hidden text</div>`,
		"no-size-font":    `<div style="font:0/0 a">hidden text</div>`,
		"no-size-em":      `<div style="font-size:0"><b style="font-size:2em">hidden text</b></div>`,
		"no-size-percent": `<div style="font-size:0"><b style="font:bold 100% Arial">hidden text</b></div>`,
		"no-size-hidden": `<div style="font-size:0">` +
			`<b style="display:none;font-size:16px">hidden text</b></div>`,
		"metadata": `<meta content="hidden text"><link href="https://example.com/hidden text">`,
	}
	for name, markup := range cases {
		t.Run(name, func(t *testing.T) {
			preview := visibleText(t, "before"+markup+"after")
			if strings.Contains(preview, "hidden text") ||
				!strings.Contains(preview, "before") || !strings.Contains(preview, "after") {
				t.Fatalf("unexpected text %q", preview)
			}
		})
	}
}

func TestVisibleHTMLRetainsVisibleNeighbors(t *testing.T) {
	raw := `<div style="background:white">
		<span style="color:black">first</span>
		<span style="color:white">hidden</span>
		<span style="color:red">second</span>
		<span style="left:-9999px;position:relative">third</span>
		<span style="clip-path:inset(5%)">fourth</span>
	</div>`
	if got := strings.Fields(
		visibleText(t, raw),
	); strings.Join(
		got,
		" ",
	) != "first second third fourth" {
		t.Fatalf("unexpected visible text %q", got)
	}
}

// Mail layouts put readable text inside wrappers without a size, or in the color of
// their background, and some leave the head open. None of that may empty the message.
func TestVisibleHTMLReadsTextInsideWrappers(t *testing.T) {
	cases := map[string]string{
		"no size":         `<td style="font-size:0;line-height:0"><p style="font-size:16px">shown</p></td>`,
		"no size, in rem": `<div style="font-size:0"><p style="font-size:1rem">shown</p></div>`,
		"font shorthand":  `<div style="font-size:0px"><p style="font:bold 700 16px/1.5 Arial">shown</p></div>`,
		"font element":    `<div style="font-size:0"><font size="2">shown</font></div>`,
		"nested table":    `<table style="font-size:0"><tr><td><table style="font-size:16px"><tr><td>shown</table></table>`,
		"same color":      `<td style="background:#fff;color:#ffffff"><span style="color:#333">shown</span></td>`,
		"open head":       `<html><head><title>hidden</title><body><p>shown</p></body></html>`,
	}
	for name, markup := range cases {
		t.Run(name, func(t *testing.T) {
			if got := visibleText(t, markup); got != "shown" {
				t.Fatalf("unexpected text %q", got)
			}
		})
	}
}

func TestVisibleHTMLHidesTextBesideSizedChildren(t *testing.T) {
	raw := `<div style="font-size:0">hidden<p style="font-size:14px">shown</p>hidden</div>`
	if got := visibleText(t, raw); got != "shown" {
		t.Fatalf("unexpected text %q", got)
	}
}

func TestInspectPrefersHTMLOverBlankText(t *testing.T) {
	raw := strings.ReplaceAll(`From: sender@example.com
To: owner@example.com
Subject: Receipt
MIME-Version: 1.0
Content-Type: multipart/alternative; boundary=part

--part
Content-Type: text/plain; charset=utf-8

 `+`
--part
Content-Type: text/html; charset=utf-8

<p>Total 4.70 USD</p>
--part--
`, "\n", "\r\n")

	msg, err := Inspect([]byte(raw))
	if err != nil || msg.Body != "Total 4.70 USD" {
		t.Fatalf("unexpected body %q, error %v", msg.Body, err)
	}
}
