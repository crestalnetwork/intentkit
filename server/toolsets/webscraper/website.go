package webscraper

import (
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/shopspring/decimal"

	"github.com/crestalnetwork/intentkit/server/netguard"
	"github.com/crestalnetwork/intentkit/server/tool"
	"github.com/crestalnetwork/intentkit/server/toolsets/webscraper/vectorindex"
)

const (
	// maxSitemapBytes caps one sitemap document (compressed or not).
	maxSitemapBytes = 10 << 20
	// maxSitemapFetches bounds the sitemap documents tried per run,
	// including the children of sitemap indexes.
	maxSitemapFetches = 25
	// discoveryTimeout bounds sitemap discovery as a whole.
	discoveryTimeout = 2 * time.Minute
)

type websiteInput struct {
	BaseURL         string   `json:"base_url" description:"Website base URL to index."`
	MaxURLs         int      `json:"max_urls,omitempty" description:"Max URLs to scrape from sitemap."`
	ChunkSize       int      `json:"chunk_size,omitempty" description:"Text chunk size for indexing."`
	ChunkOverlap    *int     `json:"chunk_overlap,omitempty" description:"Overlap between chunks."`
	IncludePatterns []string `json:"include_patterns,omitempty" description:"URL patterns to include. Empty means all."`
	ExcludePatterns []string `json:"exclude_patterns,omitempty" description:"URL patterns to exclude."`
}

var websiteIndexer = tool.New(tool.Spec{
	Name:        "web_scraper_website_indexer",
	Title:       "Complete Website Indexer",
	Description: "Index a website by discovering sitemaps, extracting URLs, and indexing content.",
	Price:       decimal.NewFromInt(200),
}, func(ctx context.Context, in websiteInput) (tool.Result, error) {
	base := strings.TrimSpace(in.BaseURL)
	if base == "" {
		return tool.Result{}, errors.New("validation error: base_url is required")
	}
	maxURLs := cmp.Or(in.MaxURLs, 50)
	if maxURLs < 1 || maxURLs > 200 {
		return tool.Result{}, errors.New("validation error: max_urls must be between 1 and 200")
	}
	size, overlap, err := vectorindex.ChunkParams(in.ChunkSize, in.ChunkOverlap)
	if err != nil {
		return tool.Result{}, err
	}
	if !strings.HasPrefix(base, "http://") && !strings.HasPrefix(base, "https://") {
		base = "https://" + base
	}
	u, err := url.Parse(base)
	if err != nil || u.Host == "" {
		return tool.Result{}, errors.New("invalid base URL provided; please provide a valid URL (e.g., https://example.com)")
	}
	if err := netguard.CheckURL(base); err != nil {
		return tool.Result{}, err
	}

	s := tool.ScopeFrom(ctx)
	sitemaps, pages := discover(ctx, s.Env.Guarded, u, in.IncludePatterns, in.ExcludePatterns, maxURLs)
	if err := ctx.Err(); err != nil {
		return tool.Result{}, err
	}
	if len(sitemaps) == 0 {
		return tool.Result{}, fmt.Errorf("no accessible sitemaps found for %s; the website might not have sitemaps or they might be inaccessible", base)
	}
	if len(pages) == 0 {
		return tool.Result{}, fmt.Errorf("no valid URLs found in sitemaps after filtering; found sitemaps: %s", strings.Join(sitemaps, ", "))
	}

	res, err := indexURLs(ctx, pages, size, overlap, "website_indexer")
	if err != nil {
		return tool.Result{}, err
	}
	if res.chunks == 0 {
		if res.full {
			return tool.Result{}, vectorindex.ErrFull
		}
		return tool.Result{}, fmt.Errorf("no content could be extracted from the discovered URLs; found sitemaps: %s", strings.Join(sitemaps, ", "))
	}

	include, exclude := "None (all URLs)", "None"
	if len(in.IncludePatterns) > 0 {
		include = strings.Join(in.IncludePatterns, ", ")
	}
	if len(in.ExcludePatterns) > 0 {
		exclude = strings.Join(in.ExcludePatterns, ", ")
	}
	var b strings.Builder
	b.WriteString("WEBSITE INDEXING COMPLETE\n")
	fmt.Fprintf(&b, "Base URL: %s\n", base)
	fmt.Fprintf(&b, "Sitemaps discovered: %d\n", len(sitemaps))
	fmt.Fprintf(&b, "URLs extracted: %d\n", len(pages))
	fmt.Fprintf(&b, "URLs successfully indexed: %d\n", len(res.indexed))
	fmt.Fprintf(&b, "Include patterns: %s\n", include)
	fmt.Fprintf(&b, "Exclude patterns: %s\n\n", exclude)
	b.WriteString("DISCOVERED SITEMAPS:\n")
	for _, sm := range sitemaps {
		b.WriteString("- " + sm + "\n")
	}
	b.WriteString("\nINDEXING RESULTS:\n")
	b.WriteString(res.report("scraped and indexed", len(pages), size, overlap))
	return tool.Text(b.String()), nil
})

// discover finds the site's sitemaps (from robots.txt, else the common
// locations), follows sitemap indexes, and returns the sitemaps that listed
// URLs and up to limit page URLs passing the filters, in sitemap order.
//
// The Python tool asked an LLM to pull URLs out of the sitemap XML; parsing
// it directly is exact, free, and also follows sitemap indexes.
func discover(ctx context.Context, client *http.Client, base *url.URL, include, exclude []string, limit int) (sitemaps, pages []string) {
	ctx, cancel := context.WithTimeout(ctx, discoveryTimeout)
	defer cancel()
	root := &url.URL{Scheme: base.Scheme, Host: base.Host}

	var queue []string
	if body, _, err := get(ctx, client, root.JoinPath("robots.txt").String(), maxPageBytes); err == nil {
		queue = sitemapsFromRobots(string(body), root)
	}
	if len(queue) == 0 {
		for _, p := range []string{"/sitemap.xml", "/sitemap_index.xml", "/sitemaps/sitemap.xml", "/sitemap/sitemap.xml", "/wp-sitemap.xml"} {
			queue = append(queue, root.String()+p)
		}
	}

	seenMaps, seenPages := map[string]bool{}, map[string]bool{}
	for fetches := 0; len(queue) > 0 && fetches < maxSitemapFetches && len(pages) < limit && ctx.Err() == nil; {
		sm := queue[0]
		queue = queue[1:]
		if seenMaps[sm] {
			continue
		}
		seenMaps[sm] = true
		// Sitemap URLs come from the site's own robots.txt: a blocked one is
		// skipped, not fatal.
		if netguard.CheckURL(sm) != nil {
			continue
		}
		fetches++
		body, _, err := get(ctx, client, sm, maxSitemapBytes)
		if err != nil {
			continue
		}
		children, listed := parseSitemap(body, func(l string) bool {
			if !seenPages[l] && keepURL(l, include, exclude) {
				seenPages[l] = true
				pages = append(pages, l)
			}
			return len(pages) < limit
		})
		if !listed {
			continue
		}
		sitemaps = append(sitemaps, sm)
		queue = append(queue, children...)
	}
	return sitemaps, pages
}

// sitemapsFromRobots returns the Sitemap: entries of a robots.txt.
func sitemapsFromRobots(robots string, root *url.URL) []string {
	var out []string
	for line := range strings.SplitSeq(robots, "\n") {
		line = strings.TrimSpace(line)
		if len(line) < 8 || !strings.EqualFold(line[:8], "sitemap:") {
			continue
		}
		ref, err := url.Parse(strings.TrimSpace(line[8:]))
		if err != nil || ref.String() == "" {
			continue
		}
		out = append(out, root.ResolveReference(ref).String())
	}
	return out
}

// parseSitemap reads a sitemap: XML (urlset or sitemapindex, possibly
// gzipped) or a plain URL list. It passes each page URL to visit, stopping
// early when visit returns false, and returns the child sitemaps and
// whether the document listed any URL.
func parseSitemap(body []byte, visit func(loc string) bool) (children []string, listed bool) {
	if len(body) > 2 && body[0] == 0x1f && body[1] == 0x8b {
		zr, err := gzip.NewReader(bytes.NewReader(body))
		if err != nil {
			return nil, false
		}
		body, _ = io.ReadAll(io.LimitReader(zr, maxSitemapBytes))
	}
	trimmed := bytes.TrimSpace(body)
	if !bytes.HasPrefix(trimmed, []byte("<")) {
		for line := range strings.SplitSeq(string(trimmed), "\n") {
			if l := strings.TrimSpace(line); strings.HasPrefix(l, "http://") || strings.HasPrefix(l, "https://") {
				listed = true
				if !visit(l) {
					break
				}
			}
		}
		return nil, listed
	}
	d := xml.NewDecoder(bytes.NewReader(trimmed))
	d.Strict = false
	d.AutoClose = xml.HTMLAutoClose
	d.Entity = xml.HTMLEntity
	var stack []string
	var text strings.Builder
	for {
		tok, err := d.Token()
		if err != nil {
			// EOF, or malformed/truncated XML: keep what was read.
			return children, listed
		}
		switch t := tok.(type) {
		case xml.StartElement:
			stack = append(stack, strings.ToLower(t.Name.Local))
			text.Reset()
		case xml.CharData:
			text.Write(t)
		case xml.EndElement:
			if len(stack) == 0 {
				continue
			}
			if loc := strings.TrimSpace(text.String()); stack[len(stack)-1] == "loc" && loc != "" {
				listed = true
				if len(stack) >= 2 && stack[len(stack)-2] == "sitemap" {
					children = append(children, loc)
				} else if !visit(loc) {
					return children, true
				}
			}
			stack = stack[:len(stack)-1]
		}
	}
}

// keepURL applies the page URL filters: public http(s) pages only (no feeds
// or sitemaps), no exclude pattern, and any include pattern when given.
// Internal addresses are dropped here so they never take a max_urls slot.
func keepURL(raw string, include, exclude []string) bool {
	if netguard.CheckURL(raw) != nil {
		return false
	}
	lower := strings.ToLower(raw)
	for _, ext := range []string{".xml", ".rss", ".atom"} {
		if strings.HasSuffix(lower, ext) {
			return false
		}
	}
	for _, p := range exclude {
		if p != "" && strings.Contains(raw, p) {
			return false
		}
	}
	if len(include) == 0 {
		return true
	}
	for _, p := range include {
		if strings.Contains(raw, p) {
			return true
		}
	}
	return false
}
