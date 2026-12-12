package systools

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"mime"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/crestalnetwork/intentkit/server/models"
	"github.com/crestalnetwork/intentkit/server/tool"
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
	maxPageChars   = 50_000
	noContent      = "The URL returned no content."
	cfMinInterval  = 10 * time.Second
	cfMaxAttempts  = 4
	cfMaxRetryWait = 120 * time.Second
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

// cfPacer spaces Cloudflare Browser Rendering calls process-wide: the REST
// API rate limit is per account and easily hit by bursts.
var cfPacer = struct {
	mu   sync.Mutex
	next time.Time
}{}

func reserveCloudflareSlot(ctx context.Context) error {
	cfPacer.mu.Lock()
	now := time.Now()
	wait := cfPacer.next.Sub(now)
	if cfPacer.next.Before(now) {
		cfPacer.next = now
	}
	cfPacer.next = cfPacer.next.Add(cfMinInterval)
	cfPacer.mu.Unlock()
	if wait <= 0 {
		return nil
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(wait):
		return nil
	}
}

func holdCloudflare(delay time.Duration) {
	cfPacer.mu.Lock()
	if t := time.Now().Add(delay); t.After(cfPacer.next) {
		cfPacer.next = t
	}
	cfPacer.mu.Unlock()
}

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
	if direct, ok := directFetch(ctx, s.Env.Guarded, in.URL); ok {
		if strings.TrimSpace(direct) == "" {
			return tool.Text(noContent), nil
		}
		return tool.Text(truncatePage(direct)), nil
	}
	keys := s.Env.Config.Tools
	if keys.CloudflareAcct == "" || keys.CloudflareTok == "" {
		return tool.Result{}, errors.New("cloudflare Browser Rendering is not configured; set CLOUDFLARE_ACCOUNT_ID and CLOUDFLARE_API_TOKEN")
	}
	md, err := cloudflareMarkdown(ctx, s, in.URL)
	if err != nil {
		return tool.Result{}, err
	}
	if md == "" {
		return tool.Text(noContent), nil
	}
	return tool.Text(truncatePage(cleanWithLLM(ctx, s, normalizeWhitespace(md)))), nil
})

var directTypes = map[string]bool{
	"application/json": true, "text/plain": true, "text/markdown": true, "text/csv": true,
	"application/rss+xml": true, "application/atom+xml": true,
}

// directFetch returns the body of machine-readable text resources; ok is
// false for anything that needs browser rendering (or on any error).
func directFetch(ctx context.Context, client *http.Client, url string) (string, bool) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", false
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", false
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return "", false
	}
	ct, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if !directTypes[ct] && !strings.HasSuffix(ct, "+json") {
		return "", false
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, 4*maxPageChars))
	if err != nil {
		return "", false
	}
	return string(b), true
}

func cloudflareMarkdown(ctx context.Context, s *tool.Scope, page string) (string, error) {
	keys := s.Env.Config.Tools
	endpoint := fmt.Sprintf(cloudflareURL, keys.CloudflareAcct)
	for attempt := 0; ; attempt++ {
		if err := reserveCloudflareSlot(ctx); err != nil {
			return "", err
		}
		var resp struct {
			Success bool   `json:"success"`
			Result  string `json:"result"`
			Errors  []any  `json:"errors"`
		}
		err := tool.DoJSON(ctx, tool.Request{Method: http.MethodPost, URL: endpoint, Timeout: 60 * time.Second,
			Headers: map[string]string{"Authorization": "Bearer " + keys.CloudflareTok},
			Body:    map[string]any{"url": page, "rejectRequestPattern": []string{`.*\.(css|ico|svg|woff2?|ttf|eot)$`}}}, &resp)
		var he *tool.HTTPError
		if errors.As(err, &he) && he.Status == http.StatusTooManyRequests {
			if attempt+1 >= cfMaxAttempts {
				return "", errors.New("cloudflare Browser Rendering is rate limited right now. Wait a while before reading more webpages")
			}
			holdCloudflare(min(cfMinInterval*time.Duration(1<<attempt), cfMaxRetryWait))
			continue
		}
		if err != nil {
			return "", err
		}
		if !resp.Success {
			return "", fmt.Errorf("cloudflare API error: %v", resp.Errors)
		}
		return resp.Result, nil
	}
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
		s.Env.Log.Sugar().Warnw("clean webpage", "error", err)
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
