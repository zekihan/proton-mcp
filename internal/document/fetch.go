package document

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"syscall"
	"time"
)

const (
	maxLinkedBytes   = 10 << 20
	maxRedirects     = 3
	maxHeaderBytes   = 64 << 10
	httpsPort        = 443
	fetchTime        = 20 * time.Second
	fetchPhaseTime   = 10 * time.Second
	genericUserAgent = "Mozilla/5.0 (compatible; picture fetch)"
)

var (
	ErrAddress      = errors.New("the picture is not on a public HTTPS server on port 443")
	ErrDownload     = errors.New("the picture could not be downloaded, try again later")
	ErrDownloadSize = errors.New("the picture is larger than 10 MB")
)

// reserved lists what netip calls global unicast although it is not on the public internet,
// and the IPv6 ranges that lead to an IPv4 address.
var reserved = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("192.88.99.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("2001::/23"),
	netip.MustParsePrefix("2001:db8::/32"),
	netip.MustParsePrefix("2002::/16"),
	netip.MustParsePrefix("3fff::/20"),
}

var publicIPv6 = netip.MustParsePrefix("2000::/3")

func publicAddress(addr netip.Addr) bool {
	addr = addr.Unmap()
	if !addr.IsGlobalUnicast() || addr.IsPrivate() || addr.Zone() != "" ||
		(addr.Is6() && !publicIPv6.Contains(addr)) {
		return false
	}

	for _, prefix := range reserved {
		if prefix.Contains(addr) {
			return false
		}
	}

	return true
}

// allowPublic checks the address of every connection after name resolution, so a name that
// changes its answer or a redirect cannot lead into the private network.
func allowPublic(_, address string, _ syscall.RawConn) error {
	target, err := netip.ParseAddrPort(address)
	if err != nil || target.Port() != httpsPort || !publicAddress(target.Addr()) {
		return ErrAddress
	}

	return nil
}

func newClient(dialer *net.Dialer) *http.Client {
	return &http.Client{
		Transport: &http.Transport{
			DialContext: dialer.DialContext, DisableKeepAlives: true,
			TLSHandshakeTimeout: fetchPhaseTime, ResponseHeaderTimeout: fetchPhaseTime,
			MaxResponseHeaderBytes: maxHeaderBytes, DisableCompression: true,
		},
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) > maxRedirects {
				return ErrDownload
			}

			req.Header.Del("Referer")

			return checkURL(req.URL)
		},
	}
}

func checkURL(target *url.URL) error {
	if target.Scheme != "https" || target.User != nil || target.Hostname() == "" ||
		(target.Port() != "" && target.Port() != "443") {
		return ErrAddress
	}

	return nil
}

// FetchPicture downloads one linked picture. It sends no cookies and no referrer.
func FetchPicture(ctx context.Context, address string) ([]byte, error) {
	return fetch(
		ctx,
		newClient(&net.Dialer{Timeout: fetchPhaseTime, Control: allowPublic}),
		address,
	)
}

func fetch(ctx context.Context, client *http.Client, address string) ([]byte, error) {
	target, err := url.Parse(address)
	if err != nil {
		return nil, ErrAddress
	}

	err = checkURL(target)
	if err != nil {
		return nil, err
	}

	ctx, cancel := context.WithTimeout(ctx, fetchTime)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target.String(), http.NoBody)
	if err != nil {
		return nil, ErrAddress
	}

	req.Header.Set("User-Agent", genericUserAgent)
	req.Header.Set("Accept", "image/png,image/jpeg,image/webp,image/gif")

	resp, err := client.Do(req)
	if errors.Is(err, ErrAddress) {
		return nil, ErrAddress
	}

	if err != nil {
		return nil, ErrDownload
	}

	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return nil, ErrDownload
	}

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxLinkedBytes+1))
	if err != nil {
		return nil, ErrDownload
	}

	if len(raw) > maxLinkedBytes {
		return nil, ErrDownloadSize
	}

	return raw, nil
}
