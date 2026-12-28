package server

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zekihan/proton-mcp/internal/actions"
	"github.com/zekihan/proton-mcp/internal/document"
	"github.com/zekihan/proton-mcp/internal/document/documenttest"
	"github.com/zekihan/proton-mcp/internal/limits"
	"github.com/zekihan/proton-mcp/internal/mail"
	"github.com/zekihan/proton-mcp/internal/mcp"
	"github.com/zekihan/proton-mcp/internal/store"
)

const (
	podMemory    = 512 << 20
	childCalls   = "PROTON_MCP_TEST_CALLS"
	childAddress = "PROTON_MCP_TEST_IMAP"
	childCA      = "PROTON_MCP_TEST_CA"
	childCache   = "PROTON_MCP_TEST_CACHE"
)

type toolCall struct {
	Name string `json:"name"`
	Args string `json:"args"`
}

// Crafted mail runs in a process of its own, so that its peak memory can be compared with
// the limit of the pod.
func TestCraftedMailStaysWithinPodMemory(t *testing.T) {
	if raceEnabled || runtime.GOOS != "linux" {
		t.Skip("needs /proc, and the race detector multiplies memory")
	}

	const (
		megabyte = 1 << 20
		large    = 60 * megabyte
		small    = 4 * megabyte
	)

	statement := documenttest.PDF([]documenttest.Page{{Content: documenttest.Lines(
		[]string{"04.12.2026", "EXAMPLE CLOUD", "4,70 USD", "242,38"},
	)}}, "")
	padded := append(bytes.Clone(statement), bytes.Repeat([]byte("%\n"), 9*megabyte)...)

	hugeImage := func(width, height, bits int) []byte {
		return documenttest.PDF([]documenttest.Page{{Picture: &documenttest.PDFPicture{
			Width: width, Height: height, Bits: bits,
			Compressed: documenttest.Bomb(make([]byte, width*bits/8), height),
		}}}, "")
	}

	files := map[string][]byte{
		"statement of 18 MB": padded,
		"PDF page of 40 MP":  hugeImage(8000, 5000, 8),
		"PDF page of 400 MP": hugeImage(20000, 20000, 8),
		"PDF of endless operators": documenttest.PDF([]documenttest.Page{{
			Compressed: documenttest.Bomb(
				bytes.Repeat([]byte("BT /F1 1 Tf 9 9 Td (xx) Tj ET\n"), 1000), 2000),
		}}, ""),
		"picture of 40 MP":           documenttest.PNG(8000, 5000, 8, 6, 0, 32),
		"picture of 40 MP, 16 bits":  documenttest.PNG(8000, 5000, 16, 6, 0, 64),
		"picture of 25 MP, 16 bits":  documenttest.PNG(5000, 5000, 16, 6, 0, 64),
		"picture of 30 MP, by parts": documenttest.PNG(6000, 5000, 8, 6, 1, 32),
		"picture of 10000 MP":        documenttest.PNG(100000, 100000, 1, 0, 0, 1),
	}

	bodies := map[string]string{
		"open elements":  strings.Repeat("<a>", large/3)[:15*megabyte],
		"closed":         strings.Repeat("<a>", megabyte) + strings.Repeat("</b>", 3*megabyte),
		"attributes":     strings.Repeat("<p "+numbered(small*2/5)+">", 2),
		"tables":         strings.Repeat("<table><tr><td>x", megabyte),
		"declarations":   `<p style="` + strings.ReplaceAll(numbered(small/4), " ", ":0;") + `">`,
		"pictures":       strings.Repeat(`<img src="https://example.com/x" alt="x">`, small/42),
		"one long text":  strings.Repeat("x ", 7*megabyte),
		"entity escapes": strings.Repeat("&lt;", small),
	}

	mails := map[string]string{
		"parts": craftedMail(
			"multipart/mixed; boundary=b",
			strings.Repeat("--b\n\nx\n", 2*megabyte),
		),
		"header lines": craftedMail(
			"multipart/mixed; boundary=b",
			"--b\n"+strings.Repeat("a:\n", 3*megabyte),
		),
		"top header": "From: a@example.com\n" + strings.Repeat("a:\n", megabyte) + "\nbody",
		"plain text": craftedMail("text/plain", strings.Repeat("line of text\n", large/13)),
	}
	for name, body := range bodies {
		mails[name] = craftedMail("text/html", body)
	}

	fx := newFixture(t)
	background := make([]toolCall, 0, 4)

	for range 4 {
		background = append(background, readCall(fx.append(t, inbox, mails["attributes"])))
	}

	warm := documenttest.CacheDir()

	run := func(name, cache string, calls ...toolCall) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			peak, output := fx.runCalls(t, cache, calls)
			t.Logf("%d MB\n%s", peak/megabyte, output)
			if peak > podMemory {
				t.Errorf("needed %d MB", peak/megabyte)
			}
		})
	}

	for name, body := range mails {
		run(name, warm, append(background, readCall(fx.append(t, inbox, body)))...)
	}

	for name, file := range files {
		call := attachmentCall(fx.append(t, inbox, attachmentMail(file)))
		run(name, warm, append(background, call)...)
	}

	run("first start", t.TempDir(), append(background,
		attachmentCall(fx.append(t, inbox, attachmentMail(padded))),
		readCall(fx.append(t, inbox, mails["plain text"])),
		readCall(fx.append(t, inbox, attachmentMail(padded, padded))),
	)...)
}

func numbered(size int) string {
	var text strings.Builder
	for i := 0; text.Len() < size; i++ {
		fmt.Fprintf(&text, "a%x ", i)
	}

	return text.String()
}

func craftedMail(contentType, body string) string {
	return "From: sender@example.com\nSubject: Crafted\nContent-Type: " +
		contentType + "\n\n" + body
}

func attachmentMail(files ...[]byte) string {
	var body strings.Builder
	for _, file := range files {
		body.WriteString("--b\nContent-Type: application/octet-stream\n" +
			"Content-Disposition: attachment; filename=example.bin\n" +
			"Content-Transfer-Encoding: base64\n\n")

		encoded := base64.StdEncoding.EncodeToString(file)
		for len(encoded) > 76 {
			body.WriteString(encoded[:76] + "\n")
			encoded = encoded[76:]
		}
		body.WriteString(encoded + "\n")
	}

	return craftedMail("multipart/mixed; boundary=b", body.String()+"--b--\n")
}

func readCall(uid uint32) toolCall {
	return toolCall{Name: "read_message", Args: fmt.Sprintf(`{"folder":"INBOX","uid":%d}`, uid)}
}

func attachmentCall(uid uint32) toolCall {
	return toolCall{
		Name: "read_attachment", Args: fmt.Sprintf(`{"folder":"INBOX","uid":%d,"number":1}`, uid),
	}
}

func (fx *fixture) runCalls(t *testing.T, cache string, calls []toolCall) (int64, string) {
	t.Helper()
	encoded, err := json.Marshal(calls)
	requireNoError(t, err)
	//nolint:gosec // The child is this test binary.
	child := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestMemoryChild$", "-test.v")
	child.Env = append(os.Environ(), childCalls+"="+string(encoded),
		childAddress+"="+fx.service.Bridge.IMAPAddr, childCA+"="+fx.caPath, childCache+"="+cache)
	output, err := child.CombinedOutput()
	if err != nil {
		t.Fatalf("child failed: %v\n%.4000s", err, output)
	}
	if bytes.Contains(output, []byte("Could not start")) {
		t.Fatalf("the PDF library did not start:\n%s", output)
	}
	peak := peakMemory.FindSubmatch(output)
	if peak == nil {
		t.Fatal("child did not report its memory")
	}
	kilobytes, err := strconv.ParseInt(string(peak[1]), 10, 64)
	requireNoError(t, err)

	return kilobytes << 10, string(output)
}

// The resource usage of a child starts at the size of its parent, so it reads its own peak.
var peakMemory = regexp.MustCompile(`VmHWM:\s+(\d+) kB`)

func TestMemoryChild(t *testing.T) {
	if os.Getenv(childCalls) == "" {
		t.Skip("runs as a child of the memory test")
	}
	debug.SetMemoryLimit(limits.HeapBytes)
	var calls []toolCall
	requireNoError(t, json.Unmarshal([]byte(os.Getenv(childCalls)), &calls))
	tlsConfig, err := mail.LoadBridgeTLS(os.Getenv(childCA))
	requireNoError(t, err)
	db, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "test.db"))
	requireNoError(t, err)
	defer db.Close()
	handler := mcp.NewHandler(&actions.Service{
		DB: db, MaxBody: 40 << 10,
		Documents: &document.Reader{CacheDir: os.Getenv(childCache)},
		Bridge: &mail.Bridge{
			IMAPAddr: os.Getenv(childAddress), Username: username, Password: password,
			TLSConfig: tlsConfig,
		},
	}, "test")

	var wait sync.WaitGroup
	for _, call := range calls {
		wait.Go(func() {
			started := time.Now()
			req := httptest.NewRequestWithContext(
				t.Context(),
				http.MethodPost,
				"/mcp",
				strings.NewReader(
					`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"`+
						call.Name+`","arguments":`+call.Args+`}}`,
				),
			)
			req.Header.Set("Accept", "application/json, text/event-stream")
			req.Header.Set("Content-Type", "application/json")
			resp := httptest.NewRecorder()
			handler.ServeHTTP(resp, req)
			size, _ := io.Copy(io.Discard, resp.Body)
			t.Logf("%s %s: %d, %d bytes, %.1fs", call.Name, call.Args, resp.Code, size,
				time.Since(started).Seconds())
		})
	}
	wait.Wait()
	status, err := os.ReadFile("/proc/self/status")
	requireNoError(t, err)
	t.Logf("%s", peakMemory.Find(status))
}
