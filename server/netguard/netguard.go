// Package netguard guards outbound requests to caller-supplied URLs (SSRF).
//
// A URL that reaches an outbound request after passing through an LLM is
// attacker-influenceable: a user message, a prompt-injected page or a
// sitemap line can point it at the deployment's own network or a cloud
// metadata endpoint. Fetches of such URLs go through Client, whose dialer
// checks the address actually being connected to. Checking at dial time
// covers every redirect hop and closes the DNS-rebinding window between a
// lookup-based check and the connection.
package netguard

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"syscall"
	"time"
)

// ErrBlocked is wrapped by every rejection.
var ErrBlocked = errors.New("blocked request")

var blockedHostnames = map[string]bool{
	"metadata.google.internal": true,
	"metadata.goog":            true,
}

// nonGlobal lists special-use ranges that are not publicly routable.
var nonGlobal = mustPrefixes(
	"0.0.0.0/8", "10.0.0.0/8", "100.64.0.0/10", "127.0.0.0/8", "169.254.0.0/16",
	"172.16.0.0/12", "192.0.0.0/24", "192.0.2.0/24", "192.88.99.0/24", "192.168.0.0/16",
	"198.18.0.0/15", "198.51.100.0/24", "203.0.113.0/24", "224.0.0.0/4", "240.0.0.0/4",
	"::/128", "::1/128", "64:ff9b:1::/48", "100::/64", "2001::/23", "2001:db8::/32",
	"2002::/16", "fc00::/7", "fe80::/10", "ff00::/8",
	// Azure wireserver sits on a routable address.
	"168.63.129.16/32",
)

var nat64 = netip.MustParsePrefix("64:ff9b::/96")

func mustPrefixes(ss ...string) []netip.Prefix {
	out := make([]netip.Prefix, len(ss))
	for i, s := range ss {
		out[i] = netip.MustParsePrefix(s)
	}
	return out
}

// CheckIP rejects addresses that are not public unicast destinations.
func CheckIP(addr netip.Addr) error {
	addr = addr.Unmap()
	if addr.Is6() && nat64.Contains(addr) {
		// NAT64 embeds the real IPv4 destination in the low 32 bits.
		b := addr.As16()
		addr = netip.AddrFrom4([4]byte{b[12], b[13], b[14], b[15]})
	}
	for _, p := range nonGlobal {
		if p.Contains(addr) {
			return fmt.Errorf("%w to internal/reserved IP address: %s", ErrBlocked, addr)
		}
	}
	return nil
}

// CheckURL classifies a URL string without resolving it.
func CheckURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" {
		return fmt.Errorf("invalid URL: %s", raw)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("%w with unsupported scheme %q (only http and https are allowed)", ErrBlocked, u.Scheme)
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if addr, err := netip.ParseAddr(host); err == nil {
		return CheckIP(addr)
	}
	if blockedHostnames[host] {
		return fmt.Errorf("%w to metadata hostname %q", ErrBlocked, host)
	}
	if !strings.Contains(host, ".") {
		return fmt.Errorf("%w to single-segment hostname %q (internal service names are not allowed)", ErrBlocked, host)
	}
	return nil
}

func dialControl(_, address string, _ syscall.RawConn) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return err
	}
	addr, err := netip.ParseAddr(host)
	if err != nil {
		return fmt.Errorf("%w: unparsable address %q", ErrBlocked, host)
	}
	return CheckIP(addr)
}

// NewClient returns an HTTP client for untrusted URLs: every connection is
// checked at dial time, schemes are restricted and redirects are capped.
func NewClient(timeout time.Duration) *http.Client {
	dialer := &net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second, Control: dialControl}
	transport := &http.Transport{
		// No proxy: a proxy would make the dial check see the proxy address.
		Proxy:                 nil,
		DialContext:           dialer.DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          256,
		MaxIdleConnsPerHost:   16,
		IdleConnTimeout:       60 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: timeout,
	}
	return &http.Client{
		Transport: &checkingTransport{base: transport},
		Timeout:   timeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return errors.New("stopped after 5 redirects")
			}
			return CheckURL(req.URL.String())
		},
	}
}

// UserAgent goes on every guarded request that sets none. Sites that turn
// away library defaults (Wikimedia answers Go's with 403) accept a UA that
// names the client and links to it.
const UserAgent = "Mozilla/5.0 (compatible; IntentKit/1.0; +https://intentkit.io)"

// checkingTransport validates the URL of every request before dialing, so
// blocked hostnames fail fast with a clear message.
type checkingTransport struct {
	base http.RoundTripper
}

func (t *checkingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if err := CheckURL(req.URL.String()); err != nil {
		return nil, err
	}
	if req.Header.Get("User-Agent") == "" {
		// A RoundTripper must not modify the caller's request; only the
		// header map changes.
		r := *req
		r.Header = req.Header.Clone()
		if r.Header == nil {
			r.Header = http.Header{}
		}
		r.Header.Set("User-Agent", UserAgent)
		req = &r
	}
	return t.base.RoundTrip(req)
}

// Get fetches url with the guard and returns the response; the caller
// closes the body.
func Get(ctx context.Context, c *http.Client, rawURL string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	return c.Do(req)
}
