package webscraper

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strings"
	"time"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
	"golang.org/x/net/html/charset"
)

// Browser-like headers get past simple bot protection. Accept-Encoding is
// left to the transport, which then decompresses transparently.
var defaultHeaders = map[string]string{
	"User-Agent":                "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0.0.0 Safari/537.36",
	"Accept":                    "text/html,application/xhtml+xml,application/xml;q=0.9,image/webp,image/apng,*/*;q=0.8",
	"Accept-Language":           "en-US,en;q=0.9",
	"DNT":                       "1",
	"Upgrade-Insecure-Requests": "1",
	"Sec-Fetch-Dest":            "document",
	"Sec-Fetch-Mode":            "navigate",
	"Sec-Fetch-Site":            "none",
	"Sec-Fetch-User":            "?1",
	"Cache-Control":             "max-age=0",
}

// fallbackHeaders are tried when a site rejects the browser-like set.
var fallbackHeaders = map[string]string{
	"User-Agent":      "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0.0.0 Safari/537.36",
	"Accept":          "*/*",
	"Accept-Language": "en-US,en;q=0.5",
}

const (
	requestTimeout = 30 * time.Second
	// maxPageBytes caps a fetched page; the rest is ignored.
	maxPageBytes = 5 << 20
)

var errUnsupported = errors.New("unsupported content type")

// statusError is a non-2xx response.
type statusError int

func (e statusError) Error() string { return fmt.Sprintf("HTTP %d", int(e)) }

// rejected reports a response that looks like bot protection, worth one
// retry with the plain headers.
func rejected(err error) bool {
	var se statusError
	if !errors.As(err, &se) {
		return false
	}
	switch se {
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusNotAcceptable, http.StatusServiceUnavailable:
		return true
	}
	return false
}

// get fetches rawURL with client (the SSRF-guarded one), trying the
// browser-like headers first and the plain ones when the site rejects
// them. The body is cut at limit bytes.
func get(ctx context.Context, client *http.Client, rawURL string, limit int64) ([]byte, string, error) {
	body, ct, err := getOnce(ctx, client, rawURL, defaultHeaders, limit)
	if rejected(err) {
		return getOnce(ctx, client, rawURL, fallbackHeaders, limit)
	}
	return body, ct, err
}

func getOnce(ctx context.Context, client *http.Client, rawURL string, headers map[string]string, limit int64) ([]byte, string, error) {
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, "", err
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, "", statusError(resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit))
	if err != nil {
		return nil, "", err
	}
	return body, resp.Header.Get("Content-Type"), nil
}

// fetchPage fetches a web page and returns its readable text, the title
// first.
func fetchPage(ctx context.Context, client *http.Client, rawURL string) (string, error) {
	body, ct, err := get(ctx, client, rawURL, maxPageBytes)
	if err != nil {
		return "", err
	}
	return pageText(body, ct)
}

// pageText converts a response body to plain text by content type.
func pageText(body []byte, contentType string) (string, error) {
	mt, _, _ := mime.ParseMediaType(contentType)
	var r io.Reader = bytes.NewReader(body)
	if cr, err := charset.NewReader(r, contentType); err == nil {
		r = cr
	}
	switch {
	case mt == "" || mt == "text/html" || mt == "application/xhtml+xml" ||
		mt == "application/xml" || mt == "text/xml" || strings.HasSuffix(mt, "+xml"):
		return htmlText(r), nil
	case strings.HasPrefix(mt, "text/") || mt == "application/json":
		b, err := io.ReadAll(r)
		if err != nil {
			return "", err
		}
		return cleanText(string(b)), nil
	default:
		return "", fmt.Errorf("%w %s", errUnsupported, mt)
	}
}

// skipped elements hold no readable text.
var skipped = map[atom.Atom]bool{
	atom.Script: true, atom.Style: true, atom.Noscript: true, atom.Template: true,
	atom.Svg: true, atom.Iframe: true, atom.Canvas: true, atom.Object: true,
}

// blocks start a new line.
var blocks = map[atom.Atom]bool{
	atom.Address: true, atom.Article: true, atom.Aside: true, atom.Blockquote: true, atom.Br: true,
	atom.Dd: true, atom.Div: true, atom.Dl: true, atom.Dt: true, atom.Fieldset: true,
	atom.Figcaption: true, atom.Figure: true, atom.Footer: true, atom.Form: true, atom.H1: true,
	atom.H2: true, atom.H3: true, atom.H4: true, atom.H5: true, atom.H6: true, atom.Header: true,
	atom.Hr: true, atom.Li: true, atom.Main: true, atom.Nav: true, atom.Ol: true, atom.P: true,
	atom.Pre: true, atom.Section: true, atom.Table: true, atom.Tr: true, atom.Ul: true,
}

// htmlText extracts the visible text of an HTML document, one block per
// line, with the title as the first line.
func htmlText(r io.Reader) string {
	z := html.NewTokenizer(r)
	var title strings.Builder
	var text bytes.Buffer
	skip, pre := 0, 0
	inTitle, haveTitle := false, false
	for {
		tt := z.Next()
		switch tt {
		case html.ErrorToken:
			body := cleanText(text.String())
			if t := strings.Join(strings.Fields(title.String()), " "); t != "" {
				return t + "\n" + body
			}
			return body
		case html.TextToken:
			t := z.Text()
			switch {
			case skip > 0 || len(t) == 0:
			case inTitle:
				title.Write(t)
			case pre > 0:
				text.Write(t)
			default:
				// HTML (ASCII) whitespace collapses to single spaces.
				for _, c := range t {
					if isSpace(c) {
						space(&text)
					} else {
						text.WriteByte(c)
					}
				}
			}
		case html.StartTagToken, html.SelfClosingTagToken, html.EndTagToken:
			name, _ := z.TagName()
			a := atom.Lookup(name)
			start, end := tt == html.StartTagToken, tt == html.EndTagToken
			if skipped[a] {
				if start {
					skip++
				} else if end && skip > 0 {
					skip--
				}
				continue
			}
			if skip > 0 {
				continue
			}
			switch {
			case a == atom.Title:
				inTitle = start && !haveTitle
				if end {
					haveTitle = true
				}
			case a == atom.Pre && start:
				pre++
			case a == atom.Pre && end && pre > 0:
				pre--
			case (a == atom.Td || a == atom.Th) && start:
				space(&text)
			}
			if blocks[a] {
				text.WriteByte('\n')
			}
		}
	}
}

func isSpace(c byte) bool { return c == ' ' || c == '\n' || c == '\t' || c == '\r' || c == '\f' }

// space separates inline text with one space.
func space(b *bytes.Buffer) {
	if n := b.Len(); n > 0 && !isSpace(b.Bytes()[n-1]) {
		b.WriteByte(' ')
	}
}

// cleanText trims every line and drops the empty ones.
func cleanText(text string) string {
	lines := strings.Split(text, "\n")
	out := lines[:0]
	for _, l := range lines {
		if t := strings.TrimSpace(l); t != "" {
			out = append(out, t)
		}
	}
	return strings.Join(out, "\n")
}
