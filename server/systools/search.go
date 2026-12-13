package systools

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"mime"
	"net"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/crestalnetwork/intentkit/server/models"
	"github.com/crestalnetwork/intentkit/server/netguard"
	"github.com/crestalnetwork/intentkit/server/tool"
	"github.com/crestalnetwork/intentkit/server/tracing"
)

// searchTools returns the web tools of a search-enabled run. Every provider
// uses the same client-side search and reader, so behavior and billing do
// not depend on the model; store_image comes with them when object storage
// is configured.
func searchTools(s *tool.Scope) []*tool.Tool {
	out := []*tool.Tool{webSearch, readWebpage}
	if s.Env.Storage != nil {
		out = append(out, storeImage)
	}
	return out
}

var (
	tavilyURL = "https://api.tavily.com/search"
	jinaURL   = "https://s.jina.ai/"
)

const searchCooldown = 10 * time.Minute

var quotaStatus = map[int]bool{402: true, 429: true, 432: true, 433: true}

type webSearchInput struct {
	Query      string `json:"query" description:"The search query"`
	MaxResults int    `json:"max_results,omitempty" description:"Number of results to return (1-10)."`
}

type searchHit struct{ Title, URL, Snippet string }

var webSearch = tool.New(tool.Spec{
	Name:        "web_search",
	Title:       "Web Search",
	Description: "Search the web and return relevant results. Useful when you need to find current information on the internet.",
	Parallel:    true,
}, func(ctx context.Context, in webSearchInput) (tool.Result, error) {
	s := tool.ScopeFrom(ctx)
	keys := s.Env.Config.Tools
	n := in.MaxResults
	if n < 1 || n > 10 {
		n = 5
	}
	backends := []string{}
	if keys.Tavily != "" {
		backends = append(backends, "tavily")
	}
	if keys.Jina != "" {
		backends = append(backends, "jina")
	}
	if len(backends) == 0 {
		return tool.Result{}, errors.New("no web search backend is configured; set TAVILY_API_KEY or JINA_API_KEY")
	}
	rand.Shuffle(len(backends), func(i, j int) { backends[i], backends[j] = backends[j], backends[i] })
	var errs []string
	for _, b := range backends {
		if inCooldown(ctx, s, b) {
			continue
		}
		var hits []searchHit
		var err error
		if b == "tavily" {
			hits, err = searchTavily(ctx, keys.Tavily, in.Query, n)
		} else {
			hits, err = searchJina(ctx, keys.Jina, in.Query, n)
		}
		var he *tool.HTTPError
		if errors.As(err, &he) && quotaStatus[he.Status] {
			setCooldown(ctx, s, b)
			errs = append(errs, fmt.Sprintf("%s out of quota (status %d)", b, he.Status))
			continue
		}
		if err != nil {
			errs = append(errs, fmt.Sprintf("%s failed (%v)", b, err))
			continue
		}
		return tool.Text(formatHits(in.Query, hits)), nil
	}
	if len(errs) == 0 {
		errs = append(errs, "all backends are cooling down after quota errors")
	}
	return tool.Result{}, errors.New("all web search backends are unavailable: " + strings.Join(errs, "; "))
})

func cooldownKey(b string) string { return "intentkit:web_search:cooldown:" + b }

func inCooldown(ctx context.Context, s *tool.Scope, b string) bool {
	if s.Env.Redis == nil {
		return false
	}
	n, err := s.Env.Redis.Exists(ctx, cooldownKey(b)).Result()
	return err == nil && n > 0
}

func setCooldown(ctx context.Context, s *tool.Scope, b string) {
	if s.Env.Redis != nil {
		_ = s.Env.Redis.Set(ctx, cooldownKey(b), 1, searchCooldown).Err()
	}
}

func searchTavily(ctx context.Context, key, query string, n int) ([]searchHit, error) {
	var resp struct {
		Results []struct {
			Title   string `json:"title"`
			URL     string `json:"url"`
			Content string `json:"content"`
		} `json:"results"`
	}
	err := tool.DoJSON(ctx, tool.Request{Method: http.MethodPost, URL: tavilyURL,
		Body: map[string]any{"api_key": key, "query": query, "max_results": n}}, &resp)
	if err != nil {
		return nil, err
	}
	hits := make([]searchHit, 0, len(resp.Results))
	for _, r := range resp.Results {
		hits = append(hits, searchHit{r.Title, r.URL, r.Content})
	}
	return hits, nil
}

func searchJina(ctx context.Context, key, query string, n int) ([]searchHit, error) {
	var resp struct {
		Data []struct {
			Title       string `json:"title"`
			URL         string `json:"url"`
			Description string `json:"description"`
			Content     string `json:"content"`
		} `json:"data"`
	}
	err := tool.DoJSON(ctx, tool.Request{URL: jinaURL, Timeout: 60 * time.Second,
		Query:   map[string][]string{"q": {query}},
		Headers: map[string]string{"Authorization": "Bearer " + key, "X-Respond-With": "no-content"}}, &resp)
	if err != nil {
		return nil, err
	}
	var hits []searchHit
	for _, d := range resp.Data {
		if len(hits) == n {
			break
		}
		snippet := d.Description
		if snippet == "" {
			snippet = d.Content
		}
		hits = append(hits, searchHit{d.Title, d.URL, snippet})
	}
	return hits, nil
}

func formatHits(query string, hits []searchHit) string {
	var b strings.Builder
	i := 0
	for _, h := range hits {
		if h.URL == "" {
			continue
		}
		i++
		if i == 1 {
			fmt.Fprintf(&b, "Web search results for: '%s'\n\n", query)
		}
		title := h.Title
		if title == "" {
			title = "No title"
		}
		fmt.Fprintf(&b, "%d. %s\n", i, title)
		if sn := strings.TrimSpace(h.Snippet); sn != "" {
			fmt.Fprintf(&b, "%s\n", tool.Truncate(sn, 500))
		}
		fmt.Fprintf(&b, "Source: %s\n\n", h.URL)
	}
	if i == 0 {
		return fmt.Sprintf("No results found for query: '%s'", query)
	}
	return strings.TrimSpace(b.String())
}

// Webpage reading.

const (
	maxPageChars  = 50_000
	noContent     = "The URL returned no content."
	pageTimeout   = 2 * time.Minute
	cfMaxAttempts = 3
)

const cleanContentPrompt = "You are a content extractor. Given raw markdown converted from a webpage, " +
	"extract only the meaningful, readable content. Remove:\n" +
	"- Navigation menus, headers, footers, sidebars\n" +
	"- Cookie notices, ads, promotional banners\n" +
	"- Repetitive links, social media buttons\n" +
	"- Any boilerplate or non-content elements\n\n" +
	"Return ONLY the clean, readable main content in markdown format. " +
	"Do not add any commentary or explanation."

var cloudflareURL = "https://api.cloudflare.com/client/v4/accounts/%s/browser-rendering/markdown"

type readWebpageInput struct {
	URL string `json:"url" description:"The URL of the webpage to read"`
}

var readWebpage = tool.New(tool.Spec{
	Name:  "read_webpage_cloudflare",
	Title: "Read Webpage",
	Description: "Read a webpage or API endpoint and return its content. " +
		"JSON and other plain-text responses are returned as-is; webpages are " +
		"rendered via Cloudflare Browser Rendering and converted to markdown. " +
		"Useful when you need to read and understand the content of a specific URL.",
	Parallel: true,
}, func(ctx context.Context, in readWebpageInput) (tool.Result, error) {
	s := tool.ScopeFrom(ctx)
	var stats tracing.WebpageStats
	defer stats.Record(ctx)
	readCtx, cancel := context.WithTimeout(ctx, pageTimeout)
	defer cancel()
	direct, ok, err := directFetch(readCtx, s.Env.Guarded, in.URL, &stats)
	if err != nil {
		return tool.Result{}, err
	}
	if ok {
		if strings.TrimSpace(direct) == "" {
			return tool.Text(noContent), nil
		}
		return tool.Text(truncatePage(direct)), nil
	}
	keys := s.Env.Config.Tools
	if keys.CloudflareAcct == "" || keys.CloudflareTok == "" {
		return tool.Result{}, pageError{"render_unconfigured", "Cloudflare Browser Rendering is not configured. Set CLOUDFLARE_ACCOUNT_ID and CLOUDFLARE_API_TOKEN."}
	}
	md, err := cloudflareMarkdown(readCtx, s, in.URL, &stats)
	if err != nil {
		return tool.Result{}, err
	}
	if md == "" {
		return tool.Text(noContent), nil
	}
	content := cleanWithLLM(readCtx, s, normalizeWhitespace(md))
	if err := ctx.Err(); err != nil {
		return tool.Result{}, err
	}
	return tool.Text(truncatePage(content)), nil
})

var directTypes = map[string]bool{
	"application/json": true, "text/plain": true, "text/markdown": true, "text/csv": true,
	"application/rss+xml": true, "application/atom+xml": true,
}

type pageError struct {
	code, message string
}

func (e pageError) Error() string         { return e.message }
func (e pageError) ToolErrorCode() string { return e.code }

// An unsuccessful direct fetch may need a browser. A blocked request or
// cancelled read must never be forwarded to another service.
func directFetch(ctx context.Context, client *http.Client, raw string, stats *tracing.WebpageStats) (string, bool, error) {
	start := time.Now()
	defer func() { stats.Direct = time.Since(start) }()
	if err := ctx.Err(); err != nil {
		return "", false, err
	}
	directCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(directCtx, http.MethodGet, raw, nil)
	if err != nil || req.URL.Hostname() == "" || req.URL.User != nil || (req.URL.Scheme != "http" && req.URL.Scheme != "https") {
		return "", false, pageError{"invalid_url", "Provide a public HTTP or HTTPS URL without credentials."}
	}
	resp, err := client.Do(req)
	if err != nil {
		if errors.Is(err, netguard.ErrBlocked) {
			return "", false, pageError{"blocked_url", "This URL is blocked. Provide a public URL."}
		}
		return "", false, ctx.Err()
	}
	defer func() { _ = resp.Body.Close() }()
	stats.DirectStatus = resp.StatusCode
	ct, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if resp.StatusCode != http.StatusOK || !directTypes[ct] && !strings.HasSuffix(ct, "+json") {
		return "", false, ctx.Err()
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, 4*maxPageChars))
	if err != nil {
		return "", false, ctx.Err()
	}
	return string(b), true, ctx.Err()
}

// Only this read-only rendering operation is retried. Other tool POSTs may
// have side effects. Keep account IDs, target URLs and upstream bodies out of
// the error shown to the agent.
func cloudflareMarkdown(ctx context.Context, s *tool.Scope, page string, stats *tracing.WebpageStats) (string, error) {
	keys := s.Env.Config.Tools
	pacer := accountPacer(keys.CloudflareAcct)
	rdb := s.Env.Redis
	if rdb != nil {
		rdb = rdb.WithTimeout(500 * time.Millisecond)
	}
	req := tool.Request{
		Method: http.MethodPost, URL: fmt.Sprintf(cloudflareURL, keys.CloudflareAcct), Timeout: time.Minute,
		Headers: map[string]string{"Authorization": "Bearer " + keys.CloudflareTok},
		Body:    map[string]any{"url": page, "rejectRequestPattern": []string{`.*\.(css|ico|svg|woff2?|ttf|eot)$`}},
	}
	for attempt := 0; ; attempt++ {
		start := time.Now()
		err := pacer.wait(ctx, rdb)
		stats.Wait += time.Since(start)
		if err != nil {
			return "", err
		}
		var resp struct {
			Success bool   `json:"success"`
			Result  string `json:"result"`
		}
		start = time.Now()
		stats.Attempts++
		err = tool.DoJSONWith(ctx, s.Env.HTTP, req, &resp)
		stats.Render += time.Since(start)
		if ctx.Err() == context.Canceled {
			return "", ctx.Err()
		}
		if err == nil {
			if !resp.Success {
				return "", pageError{"render_rejected", "Cloudflare could not render the page."}
			}
			return resp.Result, nil
		}
		failure, retry, delay := renderFailure(err, attempt)
		if failure.code == "http_429" {
			stats.RateLimits++
		}
		if delay > 0 {
			// Extend the shared cooldown even when this caller cannot retry.
			pacer.hold(ctx, rdb, delay)
		}
		if !retry || attempt+1 >= cfMaxAttempts || ctx.Err() != nil {
			return "", failure
		}
		if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) <= delay {
			return "", failure
		}
	}
}

func renderFailure(err error, attempt int) (pageError, bool, time.Duration) {
	if httpErr, ok := errors.AsType[*tool.HTTPError](err); ok {
		code := httpErr.ToolErrorCode()
		switch httpErr.Status {
		case http.StatusTooManyRequests:
			delay := max(cfMinInterval<<attempt, httpErr.RetryAfter)
			return pageError{code, "Browser rendering is rate limited. Try again later."}, true, min(delay, 24*time.Hour)
		case http.StatusRequestTimeout, http.StatusInternalServerError, http.StatusBadGateway,
			http.StatusServiceUnavailable, http.StatusGatewayTimeout:
			return pageError{code, "Browser rendering is temporarily unavailable."}, attempt == 0, min(httpErr.RetryAfter, 24*time.Hour)
		default:
			return pageError{code, fmt.Sprintf("Cloudflare could not render the page (HTTP %d).", httpErr.Status)}, false, 0
		}
	}
	if netErr, ok := errors.AsType[net.Error](err); ok && netErr.Timeout() {
		return pageError{"render_timeout", "Browser rendering timed out."}, attempt == 0, 0
	}
	if errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF) || errors.Is(err, syscall.ECONNRESET) {
		return pageError{"render_connection", "Browser rendering connection interrupted."}, attempt == 0, 0
	}
	return pageError{"render_failed", "Browser rendering failed."}, false, 0
}

var (
	multiSpace = regexp.MustCompile(` {2,}`)
	multiBlank = regexp.MustCompile(`\n{3,}`)
)

func normalizeWhitespace(s string) string {
	return multiBlank.ReplaceAllString(multiSpace.ReplaceAllString(s, " "), "\n\n")
}

func truncatePage(s string) string {
	if len(s) <= maxPageChars {
		return s
	}
	return tool.Truncate(s, maxPageChars) + "\n\n... (content truncated)"
}

// cleanWithLLM strips boilerplate with a long-context model; on any failure
// the raw markdown is returned.
func cleanWithLLM(ctx context.Context, s *tool.Scope, content string) string {
	if s.Env.LLM == nil {
		return content
	}
	info := s.Env.LLM.Catalog().PickLongContext()
	if info == nil {
		return content
	}
	text, usage, err := s.Env.LLM.Complete(ctx, info, cleanContentPrompt, content)
	if err != nil {
		if ctx.Err() == nil {
			s.Env.Log.Warn("could not clean webpage")
		}
		return content
	}
	if s.ChargeInternalLLM != nil {
		s.ChargeInternalLLM(ctx, info, usage)
	}
	if strings.TrimSpace(text) != "" {
		return text
	}
	return content
}

// Image persistence.

const maxStoredImage = 20 << 20

type storeImageInput struct {
	URL string `json:"url" description:"HTTP(S) URL of a publicly accessible image to persist."`
}

var storeImage = tool.New(tool.Spec{
	Name:  "store_image",
	Title: "Store Image",
	Description: "Download an image from a public URL and store it on our CDN. " +
		"Returns the persistent CDN URL of the stored image. Use this when " +
		"you need to embed an external image in markdown output (e.g. in an " +
		"article you are writing) so the link stays valid after the source " +
		"site changes. Input is a single image URL; output is one CDN URL. " +
		"Images already on our CDN (e.g. ones you just generated) are " +
		"persistent — do not call this on them.",
}, func(ctx context.Context, in storeImageInput) (tool.Result, error) {
	s := tool.ScopeFrom(ctx)
	if s.Env.Storage == nil {
		return tool.Result{}, errors.New("S3 storage is not configured")
	}
	if s.Env.Storage.IsOwnURL(in.URL) {
		return tool.Text(in.URL), nil
	}
	data, ct, err := DownloadImage(ctx, s.Env.Guarded, in.URL)
	if err != nil {
		return tool.Result{}, err
	}
	ext := strings.TrimPrefix(ct, "image/")
	if ext == "jpeg" {
		ext = "jpg"
	}
	url, err := s.Env.Storage.Put(ctx, fmt.Sprintf("%s/image/store_image/%s.%s", s.Agent.ID, models.NewID(), ext), data, ct)
	if err != nil {
		return tool.Result{}, fmt.Errorf("failed to store image: %w", err)
	}
	return tool.Text(url), nil
})

// DownloadImage fetches an image from an untrusted URL and validates its
// type by content sniffing.
func DownloadImage(ctx context.Context, client *http.Client, url string) ([]byte, string, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, "", err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, "", fmt.Errorf("failed to download image: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 400 {
		return nil, "", fmt.Errorf("failed to download image: HTTP %d", resp.StatusCode)
	}
	if n, _ := strconv.Atoi(resp.Header.Get("Content-Length")); n > maxStoredImage {
		return nil, "", fmt.Errorf("image larger than %d MB", maxStoredImage>>20)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxStoredImage+1))
	if err != nil {
		return nil, "", err
	}
	if len(data) > maxStoredImage {
		return nil, "", fmt.Errorf("image larger than %d MB", maxStoredImage>>20)
	}
	ct := http.DetectContentType(data)
	if !strings.HasPrefix(ct, "image/") {
		return nil, "", fmt.Errorf("URL does not point to an image (detected %s)", ct)
	}
	return data, ct, nil
}
