// Package webscraper scrapes web pages, websites and pasted documents into
// a per-agent semantic index and queries it.
package webscraper

import (
	"cmp"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/shopspring/decimal"

	"github.com/crestalnetwork/intentkit/server/models"
	"github.com/crestalnetwork/intentkit/server/netguard"
	"github.com/crestalnetwork/intentkit/server/tool"
	"github.com/crestalnetwork/intentkit/server/toolsets/webscraper/vectorindex"
)

//go:embed langchain.png
var icon []byte

// requestDelay spaces page fetch starts (2 requests per second); a
// variable so tests run fast.
var requestDelay = 500 * time.Millisecond

func init() {
	tool.Register(&tool.Toolset{
		Name:        "web_scraper",
		Title:       "Web Scraper & Content Indexing",
		Description: "Scrape web content and index it for intelligent querying and retrieval",
		Tags:        []string{"Knowledge Base"},
		Icon:        "langchain.png",
		IconData:    icon,
		// Indexing and querying need OpenAI embeddings.
		Available: func(env *tool.Env) bool { return env.Config.LLM.OpenAIAPIKey != "" },
		Tools:     []*tool.Tool{scrapeAndIndex, queryIndexedContent, websiteIndexer, documentIndexer},
	})
}

type scrapeInput struct {
	URLs         []string `json:"urls" description:"URLs to scrape (http/https)."`
	ChunkSize    int      `json:"chunk_size,omitempty" description:"Text chunk size for indexing."`
	ChunkOverlap *int     `json:"chunk_overlap,omitempty" description:"Overlap between chunks."`
}

var scrapeAndIndex = tool.New(tool.Spec{
	Name:  "web_scraper_scrape_and_index",
	Title: "Scrape & Index Content",
	Description: "Scrape web URLs and index content into a vector store. " +
		"Query later with query_indexed_content tool.",
	Price: decimal.NewFromInt(100),
}, func(ctx context.Context, in scrapeInput) (tool.Result, error) {
	if len(in.URLs) < 1 || len(in.URLs) > 25 {
		return tool.Result{}, errors.New("validation error: urls must contain 1 to 25 URLs")
	}
	size, overlap, err := vectorindex.ChunkParams(in.ChunkSize, in.ChunkOverlap)
	if err != nil {
		return tool.Result{}, err
	}
	res, err := indexURLs(ctx, in.URLs, size, overlap, "scrape_and_index")
	if err != nil {
		return tool.Result{}, err
	}
	switch {
	case res.valid == 0:
		return tool.Result{}, fmt.Errorf("no valid URLs provided; URLs must be public http:// or https:// addresses; failed URLs: %s", res.failures())
	case res.chunks == 0 && res.full:
		return tool.Result{}, vectorindex.ErrFull
	case res.chunks == 0:
		return tool.Result{}, fmt.Errorf("no content could be extracted from the provided URLs; failed URLs: %s", res.failures())
	}
	return tool.Text(res.report("scraped and indexed", len(in.URLs), size, overlap)), nil
})

type queryInput struct {
	Query      string `json:"query" description:"Search query for indexed content."`
	MaxResults int    `json:"max_results,omitempty" description:"Max relevant documents to return."`
}

var queryIndexedContent = tool.New(tool.Spec{
	Name:        "web_scraper_query_indexed_content",
	Title:       "Query Indexed Content",
	Description: "Query previously indexed web content to find relevant information.",
	Parallel:    true,
}, func(ctx context.Context, in queryInput) (tool.Result, error) {
	k, err := vectorindex.QueryParams(in.Query, in.MaxResults)
	if err != nil {
		return tool.Result{}, err
	}
	hits, found, err := vectorindex.Search(ctx, in.Query, k)
	if err != nil {
		return tool.Result{}, err
	}
	if !found {
		return tool.Text("No indexed content found. Please use the scrape_and_index tool first to scrape and index some web content before querying."), nil
	}
	if len(hits) == 0 {
		return tool.Text(fmt.Sprintf("No relevant information found for your query: '%s'. The indexed content may not contain information related to your search.", in.Query)), nil
	}
	parts := make([]string, len(hits))
	for i, h := range hits {
		parts[i] = fmt.Sprintf("**Source %d:** %s\n%s", i+1, h.Source, strings.TrimSpace(h.Text))
	}
	return tool.Text(strings.Join(parts, "\n\n")), nil
})

type documentInput struct {
	TextContent  string `json:"text_content" description:"Text content to index."`
	Title        string `json:"title" description:"Title for this content."`
	Source       string `json:"source,omitempty" description:"Content source (e.g., Google Doc, Notion)."`
	ChunkSize    int    `json:"chunk_size,omitempty" description:"Text chunk size for indexing."`
	ChunkOverlap *int   `json:"chunk_overlap,omitempty" description:"Overlap between chunks."`
	Tags         string `json:"tags,omitempty" description:"Comma-separated tags for categorization."`
}

var documentIndexer = tool.New(tool.Spec{
	Name:        "web_scraper_document_indexer",
	Title:       "Document Content Indexer",
	Description: "Index document content into the vector database for later querying.",
	Price:       decimal.NewFromInt(200),
}, func(ctx context.Context, in documentInput) (tool.Result, error) {
	switch {
	case utf8.RuneCountInString(in.TextContent) > 100000:
		return tool.Result{}, errors.New("validation error: text_content must be at most 100000 characters")
	case utf8.RuneCountInString(in.Title) > 200:
		return tool.Result{}, errors.New("validation error: title must be at most 200 characters")
	case utf8.RuneCountInString(in.Source) > 100:
		return tool.Result{}, errors.New("validation error: source must be at most 100 characters")
	case utf8.RuneCountInString(in.Tags) > 500:
		return tool.Result{}, errors.New("validation error: tags must be at most 500 characters")
	case utf8.RuneCountInString(strings.TrimSpace(in.TextContent)) < 10:
		return tool.Result{}, errors.New("text content is too short; please provide at least 10 characters of content")
	}
	size, overlap, err := vectorindex.ChunkParams(in.ChunkSize, in.ChunkOverlap)
	if err != nil {
		return tool.Result{}, err
	}
	ix, err := vectorindex.Open(ctx)
	if err != nil {
		return tool.Result{}, err
	}
	doc := vectorindex.Doc{
		Source: cmp.Or(in.Source, "Manual Entry"), SourceType: "document_indexer", Text: cleanText(in.TextContent),
	}
	// Documents share sources ("Manual Entry"), so they are added, never
	// replaced.
	n, err := ix.Stage(doc, size, overlap, false)
	if err != nil {
		return tool.Result{}, err
	}
	if n == 0 {
		return tool.Result{}, errors.New("no content could be processed into chunks")
	}
	if err := ix.Commit(ctx); err != nil {
		return tool.Result{}, err
	}
	res := indexResult{chunks: n, merged: ix.Existed(), bytes: ix.Bytes()}
	return tool.Text(res.report("indexed", 0, size, overlap)), nil
})

// indexResult is the outcome of indexing a batch of URLs or a document.
type indexResult struct {
	// valid counts URLs that passed the URL check.
	valid int
	// indexed holds the URLs whose content was indexed (nil for documents).
	indexed []string
	// failed holds "url (reason)" for URLs that could not be indexed.
	failed []string
	chunks int
	// merged: the index already held content.
	merged bool
	// full: indexing stopped at the storage cap.
	full  bool
	bytes int
}

// indexURLs fetches each URL and indexes its text, replacing what was
// indexed for it before. URLs are fetched one at a time, politely spaced;
// a URL that fails is skipped, and indexing stops when storage is full.
func indexURLs(ctx context.Context, urls []string, size, overlap int, sourceType string) (indexResult, error) {
	s := tool.ScopeFrom(ctx)
	var res indexResult
	var valid []string
	seen := map[string]bool{}
	for _, u := range urls {
		u = strings.TrimSpace(u)
		if seen[u] {
			continue
		}
		seen[u] = true
		// A bad entry is skipped rather than failing the batch: these lists
		// are often machine-generated (sitemaps).
		if err := netguard.CheckURL(u); err != nil {
			res.failed = append(res.failed, fmt.Sprintf("%s (%v)", u, err))
			continue
		}
		valid = append(valid, u)
	}
	res.valid = len(valid)
	if len(valid) == 0 {
		return res, nil
	}
	ix, err := vectorindex.Open(ctx)
	if err != nil {
		return res, err
	}
	res.merged = ix.Existed()
	var last time.Time
	for _, u := range valid {
		// Space request starts, not gaps after slow fetches.
		if wait := requestDelay - time.Since(last); wait > 0 {
			select {
			case <-ctx.Done():
				return res, ctx.Err()
			case <-time.After(wait):
			}
		}
		last = time.Now()
		text, err := fetchPage(ctx, s.Env.Guarded, u)
		if err != nil {
			if ctx.Err() != nil {
				return res, ctx.Err()
			}
			res.failed = append(res.failed, fmt.Sprintf("%s (%v)", u, err))
			continue
		}
		n, err := ix.Stage(vectorindex.Doc{Source: u, SourceType: sourceType, Text: text}, size, overlap, true)
		if errors.Is(err, vectorindex.ErrFull) {
			res.full = true
			break
		}
		if err != nil {
			return res, err
		}
		if n == 0 {
			res.failed = append(res.failed, u+" (no content extracted)")
			continue
		}
		res.indexed = append(res.indexed, u)
		res.chunks += n
	}
	if err := ix.Commit(ctx); err != nil {
		return res, err
	}
	res.bytes = ix.Bytes()
	return res, nil
}

// failures lists the failed URLs (up to five) with their reasons.
func (r indexResult) failures() string {
	if len(r.failed) == 0 {
		return ""
	}
	shown := r.failed[:min(5, len(r.failed))]
	out := strings.Join(shown, "; ")
	if more := len(r.failed) - len(shown); more > 0 {
		out += fmt.Sprintf("; ... and %d more", more)
	}
	return out
}

// report formats an indexing result like the Python tools. requested is
// the number of URLs asked for (0 for a document).
func (r indexResult) report(op string, requested, size, overlap int) string {
	var parts []string
	if requested > 0 {
		if r.full {
			parts = append(parts, fmt.Sprintf("Processed %d of %d URLs (size limit reached)", len(r.indexed), requested))
		} else {
			parts = append(parts, fmt.Sprintf("Successfully %s %d URLs", op, len(r.indexed)))
		}
		lines := make([]string, 0, 6)
		for _, u := range r.indexed[:min(5, len(r.indexed))] {
			lines = append(lines, "- "+u)
		}
		if more := len(r.indexed) - 5; more > 0 {
			lines = append(lines, fmt.Sprintf("... and %d more", more))
		}
		if len(lines) > 0 {
			parts = append(parts, strings.Join(lines, "\n"))
		}
	} else {
		parts = append(parts, fmt.Sprintf("Successfully %s content", op))
	}
	store := "created new index"
	if r.merged {
		store = "merged with existing content"
	}
	parts = append(parts,
		fmt.Sprintf("Total chunks created: %d", r.chunks),
		fmt.Sprintf("Chunk size: %d characters", size),
		fmt.Sprintf("Chunk overlap: %d characters", overlap),
		"Vector store: "+store,
	)
	if r.bytes > 0 {
		parts = append(parts, fmt.Sprintf("Current storage size: %s / %s", formatSize(r.bytes), formatSize(models.MaxAgentToolDataBytes)))
	}
	if r.full {
		parts = append(parts, "Size limit reached - some URLs were not processed")
	}
	if f := r.failures(); f != "" {
		parts = append(parts, "Failed URLs: "+f)
	}
	parts = append(parts, "All content has been indexed and can be queried using the query_indexed_content tool.")
	return strings.Join(parts, "\n")
}

// formatSize renders a byte count for humans.
func formatSize(n int) string {
	switch {
	case n < 1024:
		return fmt.Sprintf("%d B", n)
	case n < 1024*1024:
		return fmt.Sprintf("%.1f KB", float64(n)/1024)
	default:
		return fmt.Sprintf("%.1f MB", float64(n)/(1024*1024))
	}
}
