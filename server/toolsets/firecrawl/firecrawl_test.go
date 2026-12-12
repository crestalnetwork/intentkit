package firecrawl

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/crestalnetwork/intentkit/server/internal/testdb"
	"github.com/crestalnetwork/intentkit/server/tool"
	"github.com/crestalnetwork/intentkit/server/tool/tooltest"
	"github.com/crestalnetwork/intentkit/server/toolsets/webscraper/vectorindex"
	"github.com/crestalnetwork/intentkit/server/toolsets/webscraper/vectorindex/indextest"
)

const apiKey = "fc-key"

// fakeAPI is a fake Firecrawl API.
type fakeAPI struct {
	mu       sync.Mutex
	payloads map[string]map[string]any // last request body per path
	polls    int
}

var markdown = map[string]string{
	"https://docs.example.com/a":    "# Rockets\n\nRockets burn liquid oxygen and kerosene.",
	"https://docs.example.com/b":    "# Gardens\n\nTomatoes need sun and steady watering.",
	"https://docs.example.com/long": strings.Repeat("Long page text. ", 200),
}

func (f *fakeAPI) record(path string, r *http.Request) map[string]any {
	var body map[string]any
	_ = json.NewDecoder(r.Body).Decode(&body)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.payloads[path] = body
	return body
}

func (f *fakeAPI) payload(path string) map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.payloads[path]
}

func (f *fakeAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "Bearer "+apiKey {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	write := func(v any) { _ = json.NewEncoder(w).Encode(v) }
	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/scrape":
		body := f.record("/scrape", r)
		u, _ := body["url"].(string)
		switch u {
		case "https://fail.example/":
			w.WriteHeader(http.StatusPaymentRequired)
			_, _ = w.Write([]byte(`{"error":"Payment required"}`))
		case "https://refused.example/":
			write(map[string]any{"success": false, "error": "blocked by site"})
		default:
			links := make([]string, 12)
			for i := range links {
				links[i] = fmt.Sprintf("https://docs.example.com/l%d", i)
			}
			write(map[string]any{"success": true, "data": map[string]any{
				"markdown": markdown[u], "html": "<p>héllo</p>", "links": links,
				"screenshot": "https://cdn.example/shot.png", "json": map[string]any{"k": "v"},
				"metadata": map[string]any{"title": "Title " + u, "description": "Desc", "language": "en", "sourceURL": u},
			}})
		}
	case r.Method == http.MethodPost && r.URL.Path == "/crawl":
		body := f.record("/crawl", r)
		switch body["url"] {
		case "https://broken.example/":
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte("boom"))
		case "https://noid.example/":
			write(map[string]any{"success": true})
		case "https://failing.example/":
			write(map[string]any{"success": true, "id": "fail1"})
		case "https://slow.example/":
			write(map[string]any{"success": true, "id": "slow1"})
		case "https://flaky.example/":
			write(map[string]any{"success": true, "id": "flaky1"})
		case "https://gone.example/":
			write(map[string]any{"success": true, "id": "gone1"})
		case "https://anon.example/":
			write(map[string]any{"success": true, "id": "anon1"})
		default:
			write(map[string]any{"success": true, "id": "c1"})
		}
	case r.URL.Path == "/crawl/c1":
		f.mu.Lock()
		f.polls++
		first := f.polls == 1
		f.mu.Unlock()
		if first {
			write(map[string]any{"status": "scraping", "completed": 1, "total": 12})
			return
		}
		pages := make([]map[string]any, 12)
		for i := range pages {
			pages[i] = map[string]any{
				"markdown": fmt.Sprintf("Crawled page %d about volcano eruptions number%d.", i, i),
				"metadata": map[string]any{"sourceURL": fmt.Sprintf("https://docs.example.com/p%d", i), "title": fmt.Sprintf("P%d", i)},
			}
		}
		pages[11] = map[string]any{"metadata": map[string]any{"sourceURL": "https://docs.example.com/empty"}}
		write(map[string]any{"status": "completed", "completed": 12, "total": 12, "data": pages})
	case r.URL.Path == "/crawl/fail1":
		write(map[string]any{"status": "failed", "error": "site unreachable"})
	case r.URL.Path == "/crawl/slow1":
		write(map[string]any{"status": "scraping"})
	case r.URL.Path == "/crawl/flaky1":
		f.mu.Lock()
		f.polls++
		first := f.polls == 1
		f.mu.Unlock()
		if first {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		write(map[string]any{"status": "completed", "completed": 1, "total": 1, "data": []any{
			map[string]any{"markdown": "Flaky page", "metadata": map[string]any{"sourceURL": "https://flaky.example/"}},
		}})
	case r.URL.Path == "/crawl/anon1":
		write(map[string]any{"status": "completed", "completed": 2, "total": 2, "data": []any{
			map[string]any{"markdown": "First anonymous page about otters"},
			map[string]any{"markdown": "Second anonymous page about beavers"},
		}})
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

// setup points the toolset at a fake API; withDB adds a database, an
// OpenAI key and fake embeddings.
func setup(t *testing.T, withDB bool) (context.Context, *fakeAPI) {
	f := &fakeAPI{payloads: map[string]map[string]any{}}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	oldBase, oldInterval, oldPolls := apiBase, pollInterval, maxPolls
	apiBase, pollInterval = srv.URL, time.Millisecond
	t.Cleanup(func() { apiBase, pollInterval, maxPolls = oldBase, oldInterval, oldPolls })
	env := tooltest.Env(t)
	env.Config.Tools.Firecrawl = apiKey
	if withDB {
		env.DB = testdb.New(t)
		env.Config.LLM.OpenAIAPIKey = "k"
		indextest.Fake(t, "k")
	}
	return tooltest.Context(env), f
}

func call(t *testing.T, ctx context.Context, tl *tool.Tool, in map[string]any) (string, bool) {
	t.Helper()
	text, isErr, err := tooltest.Call(ctx, tl, in)
	require.NoError(t, err)
	return text, isErr
}

func TestRegistered(t *testing.T) {
	ts, ok := tool.Get("firecrawl")
	require.True(t, ok)
	var names []string
	for _, tl := range ts.Tools {
		names = append(names, tl.Name)
	}
	assert.Equal(t, []string{"firecrawl_scrape", "firecrawl_crawl", "firecrawl_query_indexed_content", "firecrawl_clear_indexed_content"}, names)
	assert.NotEmpty(t, ts.IconData)
	assert.Equal(t, "100", scrape.Price.String())
	assert.Equal(t, "100", crawl.Price.String())
	assert.Equal(t, "1", queryIndexedContent.Price.String())
	assert.Equal(t, "1", clearIndexedContent.Price.String())
	assert.True(t, queryIndexedContent.Parallel)
	assert.Equal(t, []string{"url", tool.DisplayMessageArg}, scrape.Info().Required)

	env := tooltest.Env(t)
	assert.False(t, ts.IsAvailable(env))
	env.Config.Tools.Firecrawl = "x"
	assert.True(t, ts.IsAvailable(env))
}

func TestScrapeAndQuery(t *testing.T) {
	ctx, f := setup(t, true)

	text, isErr := call(t, ctx, queryIndexedContent, map[string]any{"query": "rockets"})
	require.False(t, isErr, text)
	assert.Contains(t, text, "No relevant information found for your query: 'rockets'.")

	text, isErr = call(t, ctx, scrape, map[string]any{
		"url": "https://docs.example.com/a", "formats": []string{"markdown", "links", "html", "bogus", "screenshot", "json"},
		"include_tags": []string{"article"},
	})
	require.False(t, isErr, text)
	p := f.payload("/scrape")
	assert.Equal(t, []any{"markdown", "links", "html", "screenshot", "json"}, p["formats"])
	assert.Equal(t, true, p["onlyMainContent"])
	assert.EqualValues(t, 30000, p["timeout"])
	assert.Equal(t, []any{"article"}, p["includeTags"])
	assert.NotContains(t, p, "waitFor")
	for _, want := range []string{
		"Successfully scraped (REPLACE mode): https://docs.example.com/a\n\n## Markdown Content\n# Rockets",
		"## HTML Content\nHTML content available (12 characters)",
		"## Extracted Links\n- https://docs.example.com/l0\n",
		"... and 2 more links\n",
		"## Structured Data (JSON)\n{\"k\":\"v\"}",
		"## Screenshot\nScreenshot available at: https://cdn.example/shot.png",
		"## Page Metadata\nTitle: Title https://docs.example.com/a\nDescription: Desc\nLanguage: en",
		"## Content Indexing\nCreated new index with content from: https://docs.example.com/a",
		"## Content Indexing (REPLACE MODE)\nSuccessfully REPLACED indexed content in vector store:\n- Chunks created: 1\n- Chunk size: 1000\n- Chunk overlap: 200\n- Previous content for this URL: REPLACED\nUse the 'firecrawl_query_indexed_content' tool to search this content.",
	} {
		assert.Contains(t, text, want)
	}

	text, isErr = call(t, ctx, scrape, map[string]any{"url": "https://docs.example.com/b", "only_main_content": false, "wait_for": 500})
	require.False(t, isErr, text)
	p = f.payload("/scrape")
	assert.Equal(t, false, p["onlyMainContent"])
	assert.EqualValues(t, 500, p["waitFor"])
	assert.Equal(t, []any{"markdown"}, p["formats"])
	assert.Contains(t, text, "## Content Replacement\nReplaced existing content for URL: https://docs.example.com/b\nPreserved content from 1 other URLs")
	assert.NotContains(t, text, "## Extracted Links", "links not requested")

	// Re-scraping replaces, never duplicates.
	_, isErr = call(t, ctx, scrape, map[string]any{"url": "https://docs.example.com/a"})
	require.False(t, isErr)
	text, isErr = call(t, ctx, queryIndexedContent, map[string]any{"query": "rockets kerosene", "max_results": 10})
	require.False(t, isErr, text)
	assert.True(t, strings.HasPrefix(text, "**Source 1:** https://docs.example.com/a [Firecrawl Scrape]\n# Rockets Rockets burn liquid oxygen and kerosene."), text)
	assert.Equal(t, 2, strings.Count(text, "**Source "))

	text, _ = call(t, ctx, scrape, map[string]any{"url": "https://docs.example.com/long", "index_content": false})
	assert.Contains(t, text, "... (content truncated)")
	assert.NotContains(t, text, "Content Indexing")
}

func TestScrapeIndexingWithoutOpenAIKey(t *testing.T) {
	ctx, _ := setup(t, false)
	text, isErr := call(t, ctx, scrape, map[string]any{"url": "https://docs.example.com/a"})
	require.False(t, isErr, text)
	assert.Contains(t, text, "## Content Indexing\nWarning: Failed to index content for later querying: OpenAI API key not found")
	text, isErr = call(t, ctx, queryIndexedContent, map[string]any{"query": "x"})
	assert.True(t, isErr)
	assert.Contains(t, text, "OpenAI API key not found")
}

func TestScrapeErrors(t *testing.T) {
	ctx, _ := setup(t, false)
	text, isErr := call(t, ctx, scrape, map[string]any{"url": "https://fail.example/"})
	assert.True(t, isErr)
	assert.Contains(t, text, `error scraping URL: 402 - {"error":"Payment required"}`)
	text, _ = call(t, ctx, scrape, map[string]any{"url": "https://refused.example/"})
	assert.Contains(t, text, "error scraping URL: blocked by site")
	text, _ = call(t, ctx, scrape, map[string]any{"url": "http://10.0.0.1/admin"})
	assert.Contains(t, text, "blocked request")
	text, _ = call(t, ctx, scrape, map[string]any{"url": "https://docs.example.com/a", "timeout": 500})
	assert.Contains(t, text, "validation error")
	text, _ = call(t, ctx, scrape, map[string]any{"url": "https://docs.example.com/a", "chunk_size": 50})
	assert.Contains(t, text, "validation error")
}

func TestCrawl(t *testing.T) {
	ctx, f := setup(t, true)
	text, isErr := call(t, ctx, crawl, map[string]any{
		"url": "https://docs.example.com", "include_paths": []string{"/docs/.*"}, "max_depth": 2, "allow_subdomains": true,
	})
	require.False(t, isErr, text)
	p := f.payload("/crawl")
	assert.EqualValues(t, 10, p["limit"])
	assert.Equal(t, []any{"/docs/.*"}, p["includePaths"])
	assert.EqualValues(t, 2, p["maxDepth"])
	assert.Equal(t, true, p["allowSubdomains"])
	assert.NotContains(t, p, "allowExternalLinks")
	assert.Equal(t, map[string]any{"formats": []any{"markdown"}, "onlyMainContent": true}, p["scrapeOptions"])
	for _, want := range []string{
		"Successfully crawled: https://docs.example.com\nTotal pages found: 12\nPages completed: 12\n\n## Page 1: https://docs.example.com/p0\nCrawled page 0",
		"Title: P0\n",
		"... and 2 more pages\n",
		"## Content Indexing\nSuccessfully indexed crawled content into vector store:\n- Pages indexed: 11\n- Total chunks created: 11\n- Chunk size: 1000\n- Chunk overlap: 200\n- Content merged with existing: No\nUse the 'firecrawl_query_indexed_content' tool",
	} {
		assert.Contains(t, text, want)
	}

	text, _ = call(t, ctx, queryIndexedContent, map[string]any{"query": "number7", "max_results": 1})
	assert.Equal(t, "**Source 1:** https://docs.example.com/p7 [Firecrawl Crawl]\nCrawled page 7 about volcano eruptions number7.", text)
}

func TestCrawlErrors(t *testing.T) {
	ctx, _ := setup(t, false)
	for url, want := range map[string]string{
		"https://broken.example/":  "error starting crawl: 500 - boom",
		"https://noid.example/":    "no crawl ID returned from Firecrawl API",
		"https://failing.example/": "crawl failed: site unreachable",
		"http://localhost/":        "blocked request",
	} {
		text, isErr := call(t, ctx, crawl, map[string]any{"url": url})
		assert.True(t, isErr, url)
		assert.Contains(t, text, want, url)
	}
	maxPolls = 2
	text, _ := call(t, ctx, crawl, map[string]any{"url": "https://slow.example/"})
	assert.Contains(t, text, "crawl timeout: the crawl of https://slow.example/ is taking longer than expected")
	text, _ = call(t, ctx, crawl, map[string]any{"url": "https://a.example/", "limit": 1001})
	assert.Contains(t, text, "validation error")
	text, _ = call(t, ctx, crawl, map[string]any{"url": "https://a.example/", "max_depth": 11})
	assert.Contains(t, text, "validation error")

	text, _ = call(t, ctx, crawl, map[string]any{"url": "https://gone.example/"})
	assert.Contains(t, text, "error checking crawl status: 404", "client errors are not retried")

	// Crawled pages are reported even when indexing fails (no OpenAI key).
	text, isErr := call(t, ctx, crawl, map[string]any{"url": "https://docs.example.com"})
	require.False(t, isErr, text)
	assert.Contains(t, text, "Warning: Failed to index content for later querying: OpenAI API key not found")
}

func TestCrawlPollRetryAndAnonymousPages(t *testing.T) {
	ctx, _ := setup(t, true)
	text, isErr := call(t, ctx, crawl, map[string]any{"url": "https://flaky.example/", "index_content": false})
	require.False(t, isErr, "a transient status failure is retried: %s", text)
	assert.Contains(t, text, "## Page 1: https://flaky.example/")

	text, isErr = call(t, ctx, crawl, map[string]any{"url": "https://anon.example/"})
	require.False(t, isErr, text)
	assert.Contains(t, text, "- Pages indexed: 2\n")
	text, _ = call(t, ctx, queryIndexedContent, map[string]any{"query": "anonymous page", "max_results": 10})
	assert.Equal(t, 2, strings.Count(text, "Unknown URL [Firecrawl Crawl]"), "pages without a URL do not replace each other")
}

func TestQueryAndClear(t *testing.T) {
	ctx, _ := setup(t, true)
	// Content indexed by web_scraper shares the index, without a marker.
	ix, err := vectorindex.Open(ctx)
	require.NoError(t, err)
	_, err = ix.Stage(vectorindex.Doc{Source: "https://w.example", SourceType: "scrape_and_index", Text: "web\nscraper   text"}, 1000, 0, true)
	require.NoError(t, err)
	require.NoError(t, ix.Commit(ctx))
	text, _ := call(t, ctx, queryIndexedContent, map[string]any{"query": "scraper"})
	assert.Equal(t, "**Source 1:** https://w.example \nweb scraper text", text)

	text, isErr := call(t, ctx, clearIndexedContent, map[string]any{})
	assert.True(t, isErr)
	assert.Contains(t, text, "you must set confirm=true")
	text, isErr = call(t, ctx, clearIndexedContent, map[string]any{"confirm": true})
	require.False(t, isErr, text)
	assert.Equal(t, "Successfully cleared all Firecrawl indexed content. The vector store is now empty and ready for new content.", text)
	text, _ = call(t, ctx, queryIndexedContent, map[string]any{"query": "scraper"})
	assert.Contains(t, text, "No relevant information found")
}

func TestHelpers(t *testing.T) {
	assert.Equal(t, "a b c", sanitize(" a\x00\x07\n\tb \u0085 c\u009f "))
	assert.Equal(t, "héllo...", truncateRunes("héllo world", 5, "..."))
	assert.Equal(t, []string{"markdown"}, cleanFormats([]string{"pdf"}))
}
