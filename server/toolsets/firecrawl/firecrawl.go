// Package firecrawl scrapes and crawls websites through the Firecrawl API
// and indexes the content for semantic querying.
//
// Indexed content lives in the per-agent index shared with the web_scraper
// toolset (as in the Python implementation), embedded with OpenAI; without
// an OpenAI key, scraping still works and indexing is reported as failed.
package firecrawl

import (
	"cmp"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/shopspring/decimal"

	"github.com/crestalnetwork/intentkit/server/netguard"
	"github.com/crestalnetwork/intentkit/server/tool"
	"github.com/crestalnetwork/intentkit/server/toolsets/webscraper/vectorindex"
)

//go:embed firecrawl.png
var icon []byte

// apiBase is the Firecrawl API; a variable so tests can point it at a fake.
var apiBase = "https://api.firecrawl.dev/v1"

// Crawl polling: every 5 seconds for up to 5 minutes. Variables so tests
// run fast.
var (
	pollInterval = 5 * time.Second
	maxPolls     = 60
)

// maxPollFailures is how many transient status-check failures in a row end
// the wait; the crawl itself keeps running (and is paid for) upstream.
const maxPollFailures = 3

// transient reports an upstream failure worth another poll: a 5xx, a rate
// limit or a network error.
func transient(err error) bool {
	var he *tool.HTTPError
	if errors.As(err, &he) {
		return he.Status >= 500 || he.Status == http.StatusTooManyRequests
	}
	return true
}

func init() {
	tool.Register(&tool.Toolset{
		Name:        "firecrawl",
		Title:       "Firecrawl Web Scraping and Crawling",
		Description: "AI-powered web scraping and crawling capabilities using Firecrawl",
		Tags:        []string{"Knowledge Base"},
		Icon:        "firecrawl.png",
		IconData:    icon,
		Available:   func(env *tool.Env) bool { return env.Config.Tools.Firecrawl != "" },
		Tools:       []*tool.Tool{scrape, crawl, queryIndexedContent, clearIndexedContent},
	})
}

var validFormats = []string{"markdown", "html", "rawHtml", "screenshot", "links", "json"}

// cleanFormats keeps the supported output formats, defaulting to markdown.
func cleanFormats(formats []string) []string {
	var out []string
	for _, f := range formats {
		if slices.Contains(validFormats, f) {
			out = append(out, f)
		}
	}
	if len(out) == 0 {
		return []string{"markdown"}
	}
	return out
}

// pageMetadata is the metadata Firecrawl returns with a page.
type pageMetadata struct {
	Title       string `json:"title"`
	Description string `json:"description"`
	Language    string `json:"language"`
	SourceURL   string `json:"sourceURL"`
}

// apiStatus is the outcome envelope of Firecrawl responses.
type apiStatus struct {
	Success bool   `json:"success"`
	Error   string `json:"error"`
}

// err reports an unsuccessful response.
func (s apiStatus) err(prefix string) error {
	if s.Success {
		return nil
	}
	return fmt.Errorf("%s: %s", prefix, cmp.Or(s.Error, "unknown error occurred"))
}

// orTrue reads an optional flag that defaults to true.
func orTrue(p *bool) bool { return p == nil || *p }

// apiError maps an upstream failure to the Python tools' messages.
func apiError(err error, httpPrefix, timeoutMsg, otherPrefix string) error {
	var he *tool.HTTPError
	switch {
	case errors.As(err, &he):
		return fmt.Errorf("%s: %d - %s", httpPrefix, he.Status, he.Body)
	case errors.Is(err, context.DeadlineExceeded):
		return errors.New(timeoutMsg)
	default:
		return fmt.Errorf("%s: %w", otherPrefix, err)
	}
}

func authHeaders(ctx context.Context) map[string]string {
	return map[string]string{"Authorization": "Bearer " + tool.ScopeFrom(ctx).Env.Config.Tools.Firecrawl}
}

type scrapeInput struct {
	URL             string   `json:"url" description:"URL to scrape."`
	Formats         []string `json:"formats,omitempty" description:"Output formats: markdown, html, rawHtml, screenshot, links, json."`
	OnlyMainContent *bool    `json:"only_main_content,omitempty" description:"Extract only main content, excluding nav/footer."`
	IncludeTags     []string `json:"include_tags,omitempty" description:"HTML tags/classes/IDs to include."`
	ExcludeTags     []string `json:"exclude_tags,omitempty" description:"HTML tags/classes/IDs to exclude."`
	WaitFor         int      `json:"wait_for,omitempty" description:"Wait ms before scraping. Use as last resort."`
	Timeout         int      `json:"timeout,omitempty" description:"Max timeout in ms."`
	IndexContent    *bool    `json:"index_content,omitempty" description:"Index scraped content for later querying."`
	ChunkSize       int      `json:"chunk_size,omitempty" description:"Text chunk size for indexing."`
	ChunkOverlap    *int     `json:"chunk_overlap,omitempty" description:"Overlap between chunks."`
}

type scrapeResponse struct {
	apiStatus
	Data struct {
		Markdown   string          `json:"markdown"`
		HTML       string          `json:"html"`
		Links      []string        `json:"links"`
		JSON       json.RawMessage `json:"json"`
		Screenshot string          `json:"screenshot"`
		Metadata   pageMetadata    `json:"metadata"`
	} `json:"data"`
}

var scrape = tool.New(tool.Spec{
	Name:  "firecrawl_scrape",
	Title: "Firecrawl Scrape",
	Description: "Scrape a web page and replace any existing indexed content for that URL. " +
		"Handles JS-rendered content, PDFs, and dynamic sites.",
	Price: decimal.NewFromInt(100),
}, func(ctx context.Context, in scrapeInput) (tool.Result, error) {
	timeout := cmp.Or(in.Timeout, 30000)
	if timeout < 1000 || timeout > 120000 {
		return tool.Result{}, errors.New("validation error: timeout must be between 1000 and 120000")
	}
	if in.WaitFor < 0 {
		return tool.Result{}, errors.New("validation error: wait_for must be at least 0")
	}
	size, overlap, err := vectorindex.ChunkParams(in.ChunkSize, in.ChunkOverlap)
	if err != nil {
		return tool.Result{}, err
	}
	// Firecrawl fetches from its own network, but it must not be used to
	// probe internal or metadata addresses either.
	if err := netguard.CheckURL(in.URL); err != nil {
		return tool.Result{}, err
	}
	formats := cleanFormats(in.Formats)
	payload := map[string]any{
		"url": in.URL, "formats": formats, "onlyMainContent": orTrue(in.OnlyMainContent),
		"timeout": timeout,
	}
	if len(in.IncludeTags) > 0 {
		payload["includeTags"] = in.IncludeTags
	}
	if len(in.ExcludeTags) > 0 {
		payload["excludeTags"] = in.ExcludeTags
	}
	if in.WaitFor > 0 {
		payload["waitFor"] = in.WaitFor
	}
	var resp scrapeResponse
	err = tool.DoJSON(ctx, tool.Request{
		Method: http.MethodPost, URL: apiBase + "/scrape", Headers: authHeaders(ctx), Body: payload,
		Timeout: time.Duration(timeout)*time.Millisecond + 10*time.Second,
	}, &resp)
	if err != nil {
		return tool.Result{}, apiError(err, "error scraping URL",
			fmt.Sprintf("timeout error: the request to scrape %s took too long to complete", in.URL),
			"an error occurred while scraping the URL")
	}
	if err := resp.err("error scraping URL"); err != nil {
		return tool.Result{}, err
	}

	d := resp.Data
	var b strings.Builder
	fmt.Fprintf(&b, "Successfully scraped (REPLACE mode): %s\n\n", in.URL)
	if slices.Contains(formats, "markdown") && d.Markdown != "" {
		b.WriteString("## Markdown Content\n")
		b.WriteString(truncateRunes(d.Markdown, 2000, "... (content truncated)"))
		b.WriteString("\n\n")
	}
	if slices.Contains(formats, "html") && d.HTML != "" {
		fmt.Fprintf(&b, "## HTML Content\nHTML content available (%d characters)\n\n", utf8.RuneCountInString(d.HTML))
	}
	if slices.Contains(formats, "links") && len(d.Links) > 0 {
		b.WriteString("## Extracted Links\n")
		for _, l := range d.Links[:min(10, len(d.Links))] {
			b.WriteString("- " + l + "\n")
		}
		if len(d.Links) > 10 {
			fmt.Fprintf(&b, "... and %d more links\n", len(d.Links)-10)
		}
		b.WriteString("\n")
	}
	if slices.Contains(formats, "json") && len(d.JSON) > 0 && string(d.JSON) != "null" {
		b.WriteString("## Structured Data (JSON)\n")
		b.WriteString(truncateRunes(string(d.JSON), 1000, "... (data truncated)"))
		b.WriteString("\n\n")
	}
	if slices.Contains(formats, "screenshot") && d.Screenshot != "" {
		fmt.Fprintf(&b, "## Screenshot\nScreenshot available at: %s\n\n", d.Screenshot)
	}
	if m := d.Metadata; m != (pageMetadata{}) {
		b.WriteString("## Page Metadata\n")
		if m.Title != "" {
			fmt.Fprintf(&b, "Title: %s\n", m.Title)
		}
		if m.Description != "" {
			fmt.Fprintf(&b, "Description: %s\n", m.Description)
		}
		if m.Language != "" {
			fmt.Fprintf(&b, "Language: %s\n", m.Language)
		}
		b.WriteString("\n")
	}

	if orTrue(in.IndexContent) && d.Markdown != "" {
		if err := indexScraped(ctx, &b, in.URL, d.Markdown, size, overlap); err != nil {
			if ctx.Err() != nil {
				return tool.Result{}, ctx.Err()
			}
			fmt.Fprintf(&b, "\n## Content Indexing\nWarning: Failed to index content for later querying: %v\n", err)
		}
	}
	return tool.Text(strings.TrimSpace(b.String())), nil
})

// indexScraped replaces the indexed content of url with markdown and
// appends the indexing report to b.
func indexScraped(ctx context.Context, b *strings.Builder, url, markdown string, size, overlap int) error {
	ix, err := vectorindex.Open(ctx)
	if err != nil {
		return err
	}
	others := ix.OtherSources(url)
	n, err := ix.Stage(vectorindex.Doc{Source: url, SourceType: "firecrawl_scrape", Text: sanitize(markdown)}, size, overlap, true)
	if err != nil {
		return err
	}
	if err := ix.Commit(ctx); err != nil {
		return err
	}
	switch {
	case !ix.Existed():
		fmt.Fprintf(b, "\n## Content Indexing\nCreated new index with content from: %s\n", url)
	case others > 0:
		fmt.Fprintf(b, "\n## Content Replacement\nReplaced existing content for URL: %s\nPreserved content from %d other URLs\n", url, others)
	default:
		fmt.Fprintf(b, "\n## Content Replacement\nCreated new index with content from: %s\n", url)
	}
	b.WriteString("\n## Content Indexing (REPLACE MODE)\nSuccessfully REPLACED indexed content in vector store:\n")
	fmt.Fprintf(b, "- Chunks created: %d\n- Chunk size: %d\n- Chunk overlap: %d\n", n, size, overlap)
	b.WriteString("- Previous content for this URL: REPLACED\n")
	b.WriteString("Use the 'firecrawl_query_indexed_content' tool to search this content.\n")
	return nil
}

type crawlInput struct {
	URL                string   `json:"url" description:"Base URL to crawl."`
	Limit              int      `json:"limit,omitempty" description:"Max pages to crawl."`
	Formats            []string `json:"formats,omitempty" description:"Output formats: markdown, html, rawHtml, screenshot, links, json."`
	IncludePaths       []string `json:"include_paths,omitempty" description:"Regex patterns for paths to include."`
	ExcludePaths       []string `json:"exclude_paths,omitempty" description:"Regex patterns for paths to exclude."`
	MaxDepth           int      `json:"max_depth,omitempty" description:"Max crawl depth from base URL."`
	AllowBackwardLinks bool     `json:"allow_backward_links,omitempty" description:"Allow crawling parent/sibling URLs."`
	AllowExternalLinks bool     `json:"allow_external_links,omitempty" description:"Allow crawling external domains."`
	AllowSubdomains    bool     `json:"allow_subdomains,omitempty" description:"Allow crawling subdomains."`
	OnlyMainContent    *bool    `json:"only_main_content,omitempty" description:"Extract only main content, excluding nav/footer."`
	IndexContent       *bool    `json:"index_content,omitempty" description:"Index crawled content for later querying."`
	ChunkSize          int      `json:"chunk_size,omitempty" description:"Text chunk size for indexing."`
	ChunkOverlap       *int     `json:"chunk_overlap,omitempty" description:"Overlap between chunks."`
}

type crawlPage struct {
	Markdown string       `json:"markdown"`
	Metadata pageMetadata `json:"metadata"`
}

// crawlStatus is a crawl status response. Data (the pages scraped so far)
// is decoded only once the crawl completes.
type crawlStatus struct {
	Status    string          `json:"status"`
	Error     string          `json:"error"`
	Total     int             `json:"total"`
	Completed int             `json:"completed"`
	Data      json.RawMessage `json:"data"`
}

var crawl = tool.New(tool.Spec{
	Name:  "firecrawl_crawl",
	Title: "Firecrawl Crawl",
	Description: "Crawl a website to extract content from multiple pages. " +
		"Optionally indexes content for querying via firecrawl_query_indexed_content.",
	Price: decimal.NewFromInt(100),
}, func(ctx context.Context, in crawlInput) (tool.Result, error) {
	limit := cmp.Or(in.Limit, 10)
	if limit < 1 || limit > 1000 {
		return tool.Result{}, errors.New("validation error: limit must be between 1 and 1000")
	}
	if in.MaxDepth < 0 || in.MaxDepth > 10 {
		return tool.Result{}, errors.New("validation error: max_depth must be between 1 and 10")
	}
	size, overlap, err := vectorindex.ChunkParams(in.ChunkSize, in.ChunkOverlap)
	if err != nil {
		return tool.Result{}, err
	}
	if err := netguard.CheckURL(in.URL); err != nil {
		return tool.Result{}, err
	}
	formats := cleanFormats(in.Formats)
	payload := map[string]any{
		"url": in.URL, "limit": limit,
		"scrapeOptions": map[string]any{"formats": formats, "onlyMainContent": orTrue(in.OnlyMainContent)},
	}
	if len(in.IncludePaths) > 0 {
		payload["includePaths"] = in.IncludePaths
	}
	if len(in.ExcludePaths) > 0 {
		payload["excludePaths"] = in.ExcludePaths
	}
	if in.MaxDepth > 0 {
		payload["maxDepth"] = in.MaxDepth
	}
	if in.AllowBackwardLinks {
		payload["allowBackwardLinks"] = true
	}
	if in.AllowExternalLinks {
		payload["allowExternalLinks"] = true
	}
	if in.AllowSubdomains {
		payload["allowSubdomains"] = true
	}
	timeoutMsg := fmt.Sprintf("timeout error: the request to crawl %s took too long to complete", in.URL)
	const crawlErr = "an error occurred while crawling the URL"
	var started struct {
		apiStatus
		ID string `json:"id"`
	}
	err = tool.DoJSON(ctx, tool.Request{
		Method: http.MethodPost, URL: apiBase + "/crawl", Headers: authHeaders(ctx), Body: payload, Timeout: 120 * time.Second,
	}, &started)
	if err != nil {
		return tool.Result{}, apiError(err, "error starting crawl", timeoutMsg, crawlErr)
	}
	if err := started.err("error starting crawl"); err != nil {
		return tool.Result{}, err
	}
	if started.ID == "" {
		return tool.Result{}, errors.New("no crawl ID returned from Firecrawl API")
	}

	failures := 0
	for range maxPolls {
		var st crawlStatus
		err := tool.DoJSON(ctx, tool.Request{
			URL: apiBase + "/crawl/" + started.ID, Headers: authHeaders(ctx), Timeout: 30 * time.Second,
		}, &st)
		if err != nil {
			if failures++; ctx.Err() != nil || failures >= maxPollFailures || !transient(err) {
				return tool.Result{}, apiError(err, "error checking crawl status", timeoutMsg, crawlErr)
			}
		} else {
			failures = 0
		}
		switch st.Status {
		case "completed":
			var pages []crawlPage
			if len(st.Data) > 0 {
				if err := json.Unmarshal(st.Data, &pages); err != nil {
					return tool.Result{}, fmt.Errorf("%s: decode crawl data: %w", crawlErr, err)
				}
			}
			text := crawlReport(ctx, in, st, pages, formats, size, overlap)
			if err := ctx.Err(); err != nil {
				return tool.Result{}, err
			}
			return tool.Text(text), nil
		case "failed":
			return tool.Result{}, fmt.Errorf("crawl failed: %s", cmp.Or(st.Error, "crawl failed"))
		}
		select {
		case <-ctx.Done():
			return tool.Result{}, ctx.Err()
		case <-time.After(pollInterval):
		}
	}
	return tool.Result{}, fmt.Errorf("crawl timeout: the crawl of %s is taking longer than expected; please try again later or reduce the crawl limit", in.URL)
})

// crawlReport formats a completed crawl and indexes its pages when asked.
func crawlReport(ctx context.Context, in crawlInput, st crawlStatus, pages []crawlPage, formats []string, size, overlap int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Successfully crawled: %s\nTotal pages found: %d\nPages completed: %d\n\n", in.URL, st.Total, st.Completed)
	for i, p := range pages[:min(10, len(pages))] {
		fmt.Fprintf(&b, "## Page %d: %s\n", i+1, pageURL(p))
		if slices.Contains(formats, "markdown") && p.Markdown != "" {
			b.WriteString(truncateRunes(p.Markdown, 500, "... (content truncated)"))
			b.WriteString("\n\n")
		}
		if p.Metadata.Title != "" {
			fmt.Fprintf(&b, "Title: %s\n", p.Metadata.Title)
		}
		if p.Metadata.Description != "" {
			fmt.Fprintf(&b, "Description: %s\n", p.Metadata.Description)
		}
		b.WriteString("\n")
	}
	if len(pages) > 10 {
		fmt.Fprintf(&b, "... and %d more pages\n", len(pages)-10)
	}
	if orTrue(in.IndexContent) && len(pages) > 0 {
		if err := indexCrawled(ctx, &b, pages, size, overlap); err != nil {
			fmt.Fprintf(&b, "\n## Content Indexing\nWarning: Failed to index content for later querying: %v\n", err)
		}
	}
	return strings.TrimSpace(b.String())
}

// indexCrawled indexes the crawled pages, replacing what was indexed for
// each page URL before, until storage is full.
func indexCrawled(ctx context.Context, b *strings.Builder, pages []crawlPage, size, overlap int) error {
	withText := slices.DeleteFunc(slices.Clone(pages), func(p crawlPage) bool { return p.Markdown == "" })
	if len(withText) == 0 {
		b.WriteString("\n## Content Indexing\nWarning: Could not index content - no content to index.\n")
		return nil
	}
	ix, err := vectorindex.Open(ctx)
	if err != nil {
		return err
	}
	indexed, chunks := 0, 0
	for _, p := range withText {
		// Pages without a source URL share "Unknown URL": they are added,
		// never replacing each other.
		doc := vectorindex.Doc{Source: pageURL(p), SourceType: "firecrawl_crawl", Text: sanitize(p.Markdown)}
		n, err := ix.Stage(doc, size, overlap, p.Metadata.SourceURL != "")
		if errors.Is(err, vectorindex.ErrFull) {
			break
		}
		if err != nil {
			return err
		}
		indexed++
		chunks += n
	}
	if indexed == 0 {
		return vectorindex.ErrFull
	}
	if err := ix.Commit(ctx); err != nil {
		return err
	}
	merged := "No"
	if ix.Existed() {
		merged = "Yes"
	}
	b.WriteString("\n## Content Indexing\nSuccessfully indexed crawled content into vector store:\n")
	fmt.Fprintf(b, "- Pages indexed: %d\n- Total chunks created: %d\n- Chunk size: %d\n- Chunk overlap: %d\n", indexed, chunks, size, overlap)
	fmt.Fprintf(b, "- Content merged with existing: %s\n", merged)
	if skipped := len(withText) - indexed; skipped > 0 {
		fmt.Fprintf(b, "- Pages not indexed (storage full): %d\n", skipped)
	}
	b.WriteString("Use the 'firecrawl_query_indexed_content' tool to search this content.\n")
	return nil
}

func pageURL(p crawlPage) string { return cmp.Or(p.Metadata.SourceURL, "Unknown URL") }

type queryInput struct {
	Query      string `json:"query" description:"Search query for indexed content."`
	MaxResults int    `json:"max_results,omitempty" description:"Max relevant documents to return."`
}

var queryIndexedContent = tool.New(tool.Spec{
	Name:        "firecrawl_query_indexed_content",
	Title:       "Query Indexed Content",
	Description: "Search previously indexed Firecrawl content to find relevant information.",
	Parallel:    true,
}, func(ctx context.Context, in queryInput) (tool.Result, error) {
	k, err := vectorindex.QueryParams(in.Query, in.MaxResults)
	if err != nil {
		return tool.Result{}, err
	}
	hits, _, err := vectorindex.Search(ctx, in.Query, k)
	if err != nil {
		return tool.Result{}, fmt.Errorf("failed to query indexed content: %w", err)
	}
	if len(hits) == 0 {
		return tool.Text(fmt.Sprintf("No relevant information found for your query: '%s'. The indexed content may not contain information related to your search.", in.Query)), nil
	}
	parts := make([]string, len(hits))
	for i, h := range hits {
		parts[i] = fmt.Sprintf("**Source %d:** %s %s\n%s", i+1, cmp.Or(h.Source, "Unknown"), sourceLabels[h.SourceType], sanitize(h.Text))
	}
	return tool.Text(strings.Join(parts, "\n\n")), nil
})

type clearInput struct {
	Confirm bool `json:"confirm,omitempty" description:"Must be true to confirm deletion."`
}

var clearIndexedContent = tool.New(tool.Spec{
	Name:        "firecrawl_clear_indexed_content",
	Title:       "Clear Indexed Content",
	Description: "Permanently clear all indexed Firecrawl content from the vector store. Cannot be undone.",
}, func(ctx context.Context, in clearInput) (tool.Result, error) {
	if !in.Confirm {
		return tool.Result{}, errors.New("you must set confirm=true to clear all indexed content")
	}
	if err := vectorindex.Clear(ctx); err != nil {
		return tool.Result{}, fmt.Errorf("error clearing indexed content: %w", err)
	}
	return tool.Text("Successfully cleared all Firecrawl indexed content. The vector store is now empty and ready for new content."), nil
})

// sourceLabels mark firecrawl content in query results; other content in
// the shared index (web_scraper) gets none.
var sourceLabels = map[string]string{
	"firecrawl_scrape": "[Firecrawl Scrape]",
	"firecrawl_crawl":  "[Firecrawl Crawl]",
}

// sanitize drops control characters (Postgres rejects NUL in JSON) and
// collapses whitespace, as the Python tools did before indexing.
func sanitize(text string) string {
	var b strings.Builder
	b.Grow(len(text))
	space := false
	for _, r := range text {
		switch {
		case (r <= 0x1f && r != '\t' && r != '\n' && r != '\r') || (r >= 0x7f && r <= 0x9f):
		case unicode.IsSpace(r):
			space = b.Len() > 0
		default:
			if space {
				b.WriteByte(' ')
				space = false
			}
			b.WriteRune(r)
		}
	}
	return b.String()
}

// truncateRunes cuts s to n characters, adding suffix when cut.
func truncateRunes(s string, n int, suffix string) string {
	for i := range s {
		if n == 0 {
			return s[:i] + suffix
		}
		n--
	}
	return s
}
