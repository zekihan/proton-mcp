package document

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
)

func TestPublicAddress(t *testing.T) {
	for address, want := range map[string]bool{
		"8.8.8.8":                   true,
		"2606:4700:4700::1111":      true,
		"127.0.0.1":                 false,
		"0.0.0.0":                   false,
		"10.1.2.3":                  false,
		"172.16.0.1":                false,
		"192.168.2.81":              false,
		"100.64.0.1":                false,
		"169.254.169.254":           false,
		"192.0.0.8":                 false,
		"198.18.0.1":                false,
		"203.0.113.1":               false,
		"224.0.0.1":                 false,
		"240.0.0.1":                 false,
		"255.255.255.255":           false,
		"::1":                       false,
		"::":                        false,
		"::ffff:10.1.2.3":           false,
		"::ffff:8.8.8.8":            true,
		"::10.1.2.3":                false,
		"64:ff9b::a01:203":          false,
		"2002:a01:203::1":           false,
		"2001:0:a01:203::1":         false,
		"2001:db8::1":               false,
		"fd12:3456:789a:1::81":      false,
		"fe80::1":                   false,
		"ff02::1":                   false,
		"2606:4700:4700::1111%eth0": false,
	} {
		if got := publicAddress(netip.MustParseAddr(address)); got != want {
			t.Errorf("publicAddress(%s) = %v, want %v", address, got, want)
		}
	}

	if allowPublic("tcp", "8.8.8.8:443", nil) != nil {
		t.Error("a public server on port 443 was refused")
	}
	for _, address := range []string{"8.8.8.8:80", "8.8.8.8:8443", "127.0.0.1:443"} {
		if !errors.Is(allowPublic("tcp", address, nil), ErrAddress) {
			t.Errorf("%s was allowed", address)
		}
	}
}

func TestFetchPictureRefusesAddresses(t *testing.T) {
	for _, address := range []string{
		"http://example.com/a.png", "https://example.com:8443/a.png", "https://127.0.0.1/a.png",
		"https://[::1]/a.png", "https://localhost/a.png", "https://user:pass@example.com/a.png",
		"file:///etc/passwd", "ftp://example.com/a.png", "https:///a.png",
	} {
		_, err := FetchPicture(t.Context(), address)
		if !errors.Is(err, ErrAddress) {
			t.Errorf("%s: error = %v, want %v", address, err, ErrAddress)
		}
	}
}

func TestFetchFollowsRules(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Referer") != "" || r.Header.Get("Cookie") != "" {
			t.Error("the request names where it comes from")
		}
		http.SetCookie(
			w,
			&http.Cookie{
				Name:     "id",
				Value:    "1",
				Secure:   true,
				HttpOnly: true,
				SameSite: http.SameSiteLaxMode,
			},
		)
		switch r.URL.Path {
		case "/picture":
			_, _ = w.Write([]byte("picture"))
		case "/large":
			_, _ = w.Write(make([]byte, maxLinkedBytes+1))
		case "/private":
			http.Redirect(w, r, "https://127.0.0.1:8443/", http.StatusFound)
		case "/plain":
			http.Redirect(w, r, "http://example.com/picture", http.StatusFound)
		default:
			left := strings.TrimPrefix(r.URL.Path, "/")
			next := map[string]string{"4": "3", "3": "2", "2": "1", "1": "picture"}[left]
			if next == "" {
				http.NotFound(w, r)

				return
			}
			http.Redirect(w, r, "/"+next, http.StatusFound)
		}
	}))
	defer server.Close()

	client := newClient(&net.Dialer{})
	transport, ok := client.Transport.(*http.Transport)
	if !ok {
		t.Fatal("unexpected transport")
	}
	dialer := &net.Dialer{}
	transport.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return dialer.DialContext(ctx, network, server.Listener.Addr().String())
	}
	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	transport.TLSClientConfig = &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}

	for path, want := range map[string]error{
		"picture": nil, "3": nil, "4": ErrDownload, "large": ErrDownloadSize,
		"private": ErrAddress, "plain": ErrAddress, "missing": ErrDownload,
	} {
		raw, err := fetch(t.Context(), client, "https://example.com/"+path)
		if !errors.Is(err, want) || (want == nil && string(raw) != "picture") {
			t.Errorf("%s: got %d bytes, error %v, want %v", path, len(raw), err, want)
		}
	}
}
