package webscraper

import (
	"bytes"
	"compress/gzip"
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/crestalnetwork/intentkit/server/internal/testdb"
	"github.com/crestalnetwork/intentkit/server/models"
	"github.com/crestalnetwork/intentkit/server/tool"
	"github.com/crestalnetwork/intentkit/server/tool/tooltest"
	"github.com/crestalnetwork/intentkit/server/toolsets/webscraper/vectorindex/indextest"
)

const page1 = `<!doctype html><html lang="en"><head><title> Retriever
 Guide </title><meta name="description" content="d"><style>.x{color:red}</style>
<script>var secretjs = 1;</script></head><body>
<nav>Home</nav><h1>Golden retrievers</h1><p>Golden retrievers love to fetch &amp; swim.</p>
<div>Puppies<br>need <b>daily</b> walks.</div><svg><title>icon</title><path d="M0"/></svg>
<pre>  keep
  spacing</pre><table><tr><td>a</td><td>b</td></tr></table></body></html>`

const page2 = `<html><head><title>Markets</title></head><body><p>Bond yields rise as interest rates climb.</p></body></html>`

// site serves a small fake website.
func site(t *testing.T) *httptest.Server {
	gz := func(s string) []byte {
		var b bytes.Buffer
		w := gzip.NewWriter(&b)
		_, _ = w.Write([]byte(s))
		_ = w.Close()
		return b.Bytes()
	}
	mux := http.NewServeMux()
	html := func(body string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(body))
		}
	}
	mux.HandleFunc("/page1", html(page1))
	mux.HandleFunc("/page2", html(page2))
	mux.HandleFunc("/blog/post1", html(`<p>Blog post about sourdough bread baking.</p>`))
	mux.HandleFunc("/admin/secret", html(`<p>admin</p>`))
	mux.HandleFunc("/picky", func(w http.ResponseWriter, r *http.Request) {
		// Rejects the browser-like headers, accepts the fallback set.
		if strings.Contains(r.UserAgent(), "Macintosh") {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		html(`<p>Picky server content about tea ceremonies.</p>`)(w, r)
	})
	mux.HandleFunc("/doc.pdf", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/pdf")
		_, _ = w.Write([]byte("%PDF-1.4"))
	})
	mux.HandleFunc("/robots.txt", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("User-agent: *\nDisallow: /tmp\nsitemap: /sitemap_index.xml\n"))
	})
	mux.HandleFunc("/sitemap_index.xml", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`<?xml version="1.0"?><sitemapindex xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">
<sitemap><loc>http://docs.example.com/sitemap-pages.xml.gz</loc></sitemap>
<sitemap><loc> http://docs.example.com/sitemap-blog.xml </loc></sitemap>
<sitemap><loc>http://127.0.0.1/internal.xml</loc></sitemap></sitemapindex>`))
	})
	mux.HandleFunc("/sitemap-pages.xml.gz", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/x-gzip")
		_, _ = w.Write(gz(`<urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">
<url><loc>http://docs.example.com/page1</loc></url><url><loc>http://docs.example.com/page2</loc></url>
<url><loc>http://docs.example.com/feed.xml</loc></url><url><loc>http://docs.example.com/admin/secret</loc></url>
<url><loc>http://docs.example.com/page1</loc></url></urlset>`))
	})
	mux.HandleFunc("/sitemap-blog.xml", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`<urlset><url><loc>http://docs.example.com/blog/post1</loc></url></urlset>`))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// siteClient sends every request to srv over plain HTTP whatever the
// host and scheme, so test URLs use public-looking hostnames that pass the
// URL check.
func siteClient(srv *httptest.Server) *http.Client {
	addr := srv.Listener.Addr().String()
	return &http.Client{Transport: toSite{&http.Transport{
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, network, addr)
		},
	}}}
}

type toSite struct{ base http.RoundTripper }

func (t toSite) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.URL.Scheme = "http"
	return t.base.RoundTrip(r)
}

func noDelay(t *testing.T) {
	old := requestDelay
	requestDelay = 0
	t.Cleanup(func() { requestDelay = old })
}

// setup returns a context with a database, an OpenAI key, fake embeddings
// and the fake site.
func setup(t *testing.T) context.Context {
	noDelay(t)
	env := tooltest.Env(t)
	env.DB = testdb.New(t)
	env.Config.LLM.OpenAIAPIKey = "k"
	env.Guarded = siteClient(site(t))
	indextest.Fake(t, "k")
	return tooltest.Context(env)
}

func call(t *testing.T, ctx context.Context, tl *tool.Tool, in map[string]any) (string, bool) {
	t.Helper()
	text, isErr, err := tooltest.Call(ctx, tl, in)
	require.NoError(t, err)
	return text, isErr
}

func TestRegistered(t *testing.T) {
	ts, ok := tool.Get("web_scraper")
	require.True(t, ok)
	var names []string
	for _, tl := range ts.Tools {
		names = append(names, tl.Name)
	}
	assert.Equal(t, []string{
		"web_scraper_scrape_and_index", "web_scraper_query_indexed_content",
		"web_scraper_website_indexer", "web_scraper_document_indexer",
	}, names)
	assert.Equal(t, "langchain.png", ts.Icon)
	assert.NotEmpty(t, ts.IconData)
	assert.Equal(t, "100", scrapeAndIndex.Price.String())
	assert.Equal(t, "1", queryIndexedContent.Price.String())
	assert.Equal(t, "200", websiteIndexer.Price.String())
	assert.Equal(t, "200", documentIndexer.Price.String())
	assert.True(t, queryIndexedContent.Parallel)
	assert.False(t, scrapeAndIndex.Parallel)

	env := tooltest.Env(t)
	assert.False(t, ts.IsAvailable(env))
	env.Config.LLM.OpenAIAPIKey = "k"
	assert.True(t, ts.IsAvailable(env))

	info := scrapeAndIndex.Info()
	assert.Contains(t, info.Required, "urls")
	assert.NotContains(t, info.Required, "chunk_overlap")
	assert.ElementsMatch(t, []string{"text_content", "title", tool.DisplayMessageArg}, documentIndexer.Info().Required)
}

func TestHTMLText(t *testing.T) {
	text, err := pageText([]byte(page1), "text/html")
	require.NoError(t, err)
	lines := strings.Split(text, "\n")
	assert.Equal(t, "Retriever Guide", lines[0], "title first, whitespace collapsed")
	assert.Contains(t, text, "Golden retrievers love to fetch & swim.")
	assert.Contains(t, text, "Puppies\nneed daily walks.")
	assert.Contains(t, text, "keep\nspacing")
	assert.Contains(t, text, "a b")
	for _, hidden := range []string{"secretjs", "color:red", "icon"} {
		assert.NotContains(t, text, hidden)
	}
}

func TestPageTextTypes(t *testing.T) {
	text, err := pageText([]byte("  line one \n\n\n line two  "), "text/plain")
	require.NoError(t, err)
	assert.Equal(t, "line one\nline two", text)

	_, err = pageText([]byte("%PDF"), "application/pdf")
	assert.ErrorIs(t, err, errUnsupported)

	latin1 := []byte("<html><head><meta charset=\"iso-8859-1\"></head><body>caf\xe9</body></html>")
	text, err = pageText(latin1, "text/html")
	require.NoError(t, err)
	assert.Equal(t, "café", text)
}

func TestScrapeAndQuery(t *testing.T) {
	ctx := setup(t)

	text, isErr := call(t, ctx, queryIndexedContent, map[string]any{"query": "golden"})
	require.False(t, isErr, text)
	assert.Contains(t, text, "No indexed content found")

	text, isErr = call(t, ctx, scrapeAndIndex, map[string]any{"urls": []string{
		"http://docs.example.com/page1", "http://docs.example.com/page2", "http://docs.example.com/missing",
		"http://docs.example.com/doc.pdf", "http://127.0.0.1/x", "http://docs.example.com/picky",
		"http://docs.example.com/page1",
	}})
	require.False(t, isErr, text)
	assert.Contains(t, text, "Successfully scraped and indexed 3 URLs\n- http://docs.example.com/page1\n- http://docs.example.com/page2\n- http://docs.example.com/picky")
	assert.Contains(t, text, "Chunk size: 1000 characters\nChunk overlap: 200 characters\nVector store: created new index")
	assert.Contains(t, text, "Current storage size: ")
	assert.Contains(t, text, "/ 10.0 MB")
	assert.Contains(t, text, "Failed URLs: ")
	assert.Contains(t, text, "missing (HTTP 404)")
	assert.Contains(t, text, "unsupported content type application/pdf")
	assert.Contains(t, text, "127.0.0.1/x (blocked request")
	assert.NotContains(t, text, "size limit")
	assert.True(t, strings.HasSuffix(text, "All content has been indexed and can be queried using the query_indexed_content tool."))

	text, isErr = call(t, ctx, queryIndexedContent, map[string]any{"query": "golden retrievers fetch", "max_results": 1})
	require.False(t, isErr, text)
	assert.True(t, strings.HasPrefix(text, "**Source 1:** http://docs.example.com/page1\nRetriever Guide\n"), text)
	assert.NotContains(t, text, "**Source 2:**")

	// Scraping a URL again replaces its chunks.
	text, isErr = call(t, ctx, scrapeAndIndex, map[string]any{"urls": []string{"http://docs.example.com/page1"}, "chunk_size": 500, "chunk_overlap": 0})
	require.False(t, isErr, text)
	assert.Contains(t, text, "Vector store: merged with existing content")
	assert.Contains(t, text, "Chunk overlap: 0 characters")
	text, _ = call(t, ctx, queryIndexedContent, map[string]any{"query": "golden", "max_results": 10})
	assert.Equal(t, 1, strings.Count(text, "docs.example.com/page1"), text)
	assert.Equal(t, 3, strings.Count(text, "**Source "), text)
}

func TestScrapeErrors(t *testing.T) {
	noDelay(t)
	env := tooltest.Env(t)
	env.Config.LLM.OpenAIAPIKey = "k"
	ctx := tooltest.Context(env)

	text, isErr := call(t, ctx, scrapeAndIndex, map[string]any{"urls": []string{}})
	assert.True(t, isErr)
	assert.Contains(t, text, "validation error")
	text, _ = call(t, ctx, scrapeAndIndex, map[string]any{"urls": []string{"https://a.example"}, "chunk_size": 100, "chunk_overlap": 200})
	assert.Contains(t, text, "chunk_overlap (200) must be smaller than chunk_size (100)")
	text, isErr = call(t, ctx, scrapeAndIndex, map[string]any{"urls": []string{"http://127.0.0.1/a", "ftp://files.example/x", "http://intranet/"}})
	assert.True(t, isErr)
	assert.Contains(t, text, "no valid URLs provided")

	ctx = setup(t)
	text, isErr = call(t, ctx, scrapeAndIndex, map[string]any{"urls": []string{"http://docs.example.com/missing"}})
	assert.True(t, isErr)
	assert.Contains(t, text, "no content could be extracted from the provided URLs; failed URLs: http://docs.example.com/missing (HTTP 404)")
}

func TestDocumentIndexer(t *testing.T) {
	ctx := setup(t)
	text, isErr := call(t, ctx, documentIndexer, map[string]any{"text_content": "short", "title": "t"})
	assert.True(t, isErr)
	assert.Contains(t, text, "text content is too short")
	text, isErr = call(t, ctx, documentIndexer, map[string]any{"text_content": strings.Repeat("a", 100001), "title": "t"})
	assert.True(t, isErr)
	assert.Contains(t, text, "validation error")

	content := "Meeting notes\n\n  Q4 strategy: expand the hiking boots line.  \n\n\n" + strings.Repeat("Filler sentence about logistics. ", 60)
	text, isErr = call(t, ctx, documentIndexer, map[string]any{"text_content": content, "title": "Q4", "tags": "a, b"})
	require.False(t, isErr, text)
	assert.True(t, strings.HasPrefix(text, "Successfully indexed content\nTotal chunks created: 4\nChunk size: 1000 characters"), text)
	assert.Contains(t, text, "Vector store: created new index")

	text, isErr = call(t, ctx, documentIndexer, map[string]any{"text_content": "Second document about hiking boots.", "title": "Boots", "source": "Notion"})
	require.False(t, isErr, text)
	assert.Contains(t, text, "Vector store: merged with existing content")

	text, _ = call(t, ctx, queryIndexedContent, map[string]any{"query": "hiking boots", "max_results": 10})
	assert.Contains(t, text, "**Source 1:** Notion\nSecond document about hiking boots.")
	assert.Equal(t, 4, strings.Count(text, "Manual Entry"), "documents with the same source are added, not replaced")
}

func TestStorageFull(t *testing.T) {
	ctx := setup(t)
	db := tool.ScopeFrom(ctx).Env.DB
	// Another tool's data leaves too little room for any chunk.
	require.NoError(t, models.SaveAgentToolData(ctx, db, "agent1", "other", "big", strings.Repeat("x", models.MaxAgentToolDataBytes-6000)))
	text, isErr := call(t, ctx, documentIndexer, map[string]any{"text_content": "Some content to index here.", "title": "t"})
	assert.True(t, isErr)
	assert.Contains(t, text, "agent tool storage is full (10 MB limit)")
	text, isErr = call(t, ctx, scrapeAndIndex, map[string]any{"urls": []string{"http://docs.example.com/page1"}})
	assert.True(t, isErr)
	assert.Contains(t, text, "agent tool storage is full (10 MB limit)")
}

func TestWebsiteIndexer(t *testing.T) {
	ctx := setup(t)
	text, isErr := call(t, ctx, websiteIndexer, map[string]any{
		"base_url": "docs.example.com/guide", "exclude_patterns": []string{"/admin/"},
	})
	require.False(t, isErr, text)
	for _, want := range []string{
		"WEBSITE INDEXING COMPLETE\nBase URL: https://docs.example.com/guide\nSitemaps discovered: 3\nURLs extracted: 3\nURLs successfully indexed: 3\n",
		"Include patterns: None (all URLs)\nExclude patterns: /admin/\n\nDISCOVERED SITEMAPS:\n" +
			"- https://docs.example.com/sitemap_index.xml\n- http://docs.example.com/sitemap-pages.xml.gz\n- http://docs.example.com/sitemap-blog.xml\n\n",
		"INDEXING RESULTS:\nSuccessfully scraped and indexed 3 URLs\n- http://docs.example.com/page1\n- http://docs.example.com/page2\n- http://docs.example.com/blog/post1\n",
	} {
		assert.Contains(t, text, want)
	}
	assert.NotContains(t, text, "feed.xml")

	text, isErr = call(t, ctx, websiteIndexer, map[string]any{
		"base_url": "https://docs.example.com", "include_patterns": []string{"/blog/"}, "max_urls": 1,
	})
	require.False(t, isErr, text)
	assert.Contains(t, text, "URLs extracted: 1\n")
	assert.Contains(t, text, "- http://docs.example.com/blog/post1\n")
	assert.Contains(t, text, "Include patterns: /blog/\n")

	text, isErr = call(t, ctx, websiteIndexer, map[string]any{"base_url": "https://docs.example.com", "include_patterns": []string{"/nothing/"}})
	assert.True(t, isErr)
	assert.Contains(t, text, "no valid URLs found in sitemaps after filtering; found sitemaps: https://docs.example.com/sitemap_index.xml")
}

func TestWebsiteIndexerErrors(t *testing.T) {
	noDelay(t)
	env := tooltest.Env(t)
	env.Config.LLM.OpenAIAPIKey = "k"
	// A site without robots.txt or sitemaps.
	empty := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(empty.Close)
	env.Guarded = siteClient(empty)
	ctx := tooltest.Context(env)

	text, isErr := call(t, ctx, websiteIndexer, map[string]any{"base_url": "https://bare.example"})
	assert.True(t, isErr)
	assert.Contains(t, text, "no accessible sitemaps found for https://bare.example")
	text, _ = call(t, ctx, websiteIndexer, map[string]any{"base_url": "https://"})
	assert.Contains(t, text, "invalid base URL provided")
	text, _ = call(t, ctx, websiteIndexer, map[string]any{"base_url": "http://169.254.169.254"})
	assert.Contains(t, text, "blocked request")
	text, _ = call(t, ctx, websiteIndexer, map[string]any{"base_url": "https://a.example", "max_urls": 201})
	assert.Contains(t, text, "validation error")
}

func TestParseSitemap(t *testing.T) {
	parse := func(body string, limit int) (locs, children []string, listed bool) {
		children, listed = parseSitemap([]byte(body), func(l string) bool {
			locs = append(locs, l)
			return len(locs) < limit
		})
		return locs, children, listed
	}
	locs, children, listed := parse("https://a.example/1\n\nnot a url\n https://a.example/2 \n", 10)
	assert.Equal(t, []string{"https://a.example/1", "https://a.example/2"}, locs)
	assert.Empty(t, children)
	assert.True(t, listed)

	// Truncated XML keeps what was read.
	locs, _, _ = parse(`<urlset><url><loc>https://a.example/1</loc></url><url><loc>https://a.exa`, 10)
	assert.Equal(t, []string{"https://a.example/1"}, locs)

	// Parsing stops once the visitor has enough.
	locs, _, _ = parse(`<urlset><url><loc>https://a.example/1</loc></url><url><loc>https://a.example/2</loc></url></urlset>`, 1)
	assert.Equal(t, []string{"https://a.example/1"}, locs)

	_, children, listed = parse(`<sitemapindex><sitemap><loc>https://a.example/s.xml</loc></sitemap></sitemapindex>`, 10)
	assert.Equal(t, []string{"https://a.example/s.xml"}, children)
	assert.True(t, listed)

	locs, children, listed = parse(`<html><body>Not found</body></html>`, 10)
	assert.Empty(t, locs)
	assert.Empty(t, children)
	assert.False(t, listed)
}

func TestSitemapsFromRobots(t *testing.T) {
	root, _ := url.Parse("https://a.example")
	got := sitemapsFromRobots("Sitemap: https://cdn.example/s.xml\r\nSITEMAP:/rel.xml\nAllow: /\nsitemap:", root)
	assert.Equal(t, []string{"https://cdn.example/s.xml", "https://a.example/rel.xml"}, got)
}

func TestKeepURL(t *testing.T) {
	assert.True(t, keepURL("https://a.example/docs/x", []string{"/docs/"}, nil))
	assert.False(t, keepURL("https://a.example/blog/x", []string{"/docs/"}, nil))
	assert.False(t, keepURL("https://a.example/docs/admin", nil, []string{"admin"}))
	assert.False(t, keepURL("https://a.example/feed.RSS", nil, nil))
	assert.False(t, keepURL("mailto:a@b.c", nil, nil))
	assert.False(t, keepURL("http://10.0.0.5/page", nil, nil))
}

func TestFormatSize(t *testing.T) {
	assert.Equal(t, "512 B", formatSize(512))
	assert.Equal(t, "1.5 KB", formatSize(1536))
	assert.Equal(t, "10.0 MB", formatSize(10<<20))
}
