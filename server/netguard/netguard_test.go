package netguard

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCheckIP(t *testing.T) {
	blocked := []string{
		"127.0.0.1", "10.1.2.3", "172.16.0.1", "192.168.1.1", "169.254.169.254",
		"100.100.100.200", "0.0.0.0", "::1", "::", "fe80::1", "fc00::1",
		"::ffff:127.0.0.1", "64:ff9b::7f00:1", "64:ff9b::a00:1", "168.63.129.16", "224.0.0.1",
	}
	for _, s := range blocked {
		assert.ErrorIs(t, CheckIP(netip.MustParseAddr(s)), ErrBlocked, s)
	}
	for _, s := range []string{"8.8.8.8", "1.1.1.1", "2606:4700:4700::1111", "64:ff9b::808:808"} {
		assert.NoError(t, CheckIP(netip.MustParseAddr(s)), s)
	}
}

func TestCheckURL(t *testing.T) {
	for _, u := range []string{
		"file:///etc/passwd", "gopher://x.com", "http://localhost/", "http://localhost./",
		"http://redis:6379", "http://metadata.google.internal/", "http://[::1]/", "http://127.0.0.1/",
	} {
		assert.Error(t, CheckURL(u), u)
	}
	assert.Error(t, CheckURL("http://[::1"))
	assert.NoError(t, CheckURL("https://example.com/a?b=c"))
}

type captureTransport struct{ ua []string }

func (c *captureTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	c.ua = append(c.ua, req.Header.Get("User-Agent"))
	return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody, Request: req}, nil
}

func TestTransportDefaultsUserAgent(t *testing.T) {
	base := &captureTransport{}
	tr := &checkingTransport{base: base}
	req, err := http.NewRequest(http.MethodGet, "https://example.com/a.png", nil)
	require.NoError(t, err)
	resp, err := tr.RoundTrip(req)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	assert.Empty(t, req.Header.Get("User-Agent"), "the caller's request is left alone")

	req.Header.Set("User-Agent", "custom")
	resp, err = tr.RoundTrip(req)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	assert.Equal(t, []string{UserAgent, "custom"}, base.ua)
}

func TestClientBlocksLoopbackAtDial(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {}))
	defer srv.Close()
	c := NewClient(5 * time.Second)
	resp, err := Get(context.Background(), c, srv.URL)
	if resp != nil {
		_ = resp.Body.Close()
	}
	require.Error(t, err)
	assert.True(t, errors.Is(err, ErrBlocked), err.Error())
}
