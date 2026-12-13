package vectorindex_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/crestalnetwork/intentkit/server/internal/testdb"
	"github.com/crestalnetwork/intentkit/server/models"
	"github.com/crestalnetwork/intentkit/server/tool"
	"github.com/crestalnetwork/intentkit/server/tool/tooltest"
	"github.com/crestalnetwork/intentkit/server/toolsets/webscraper/vectorindex"
	"github.com/crestalnetwork/intentkit/server/toolsets/webscraper/vectorindex/indextest"
)

// TestSplitMatchesLangChain compares Split with outputs recorded from
// LangChain's RecursiveCharacterTextSplitter.
func TestSplitMatchesLangChain(t *testing.T) {
	raw, err := os.ReadFile("testdata/split_cases.json")
	require.NoError(t, err)
	var cases []struct {
		Text    string   `json:"text"`
		Size    int      `json:"size"`
		Overlap int      `json:"overlap"`
		Chunks  []string `json:"chunks"`
	}
	require.NoError(t, json.Unmarshal(raw, &cases))
	require.NotEmpty(t, cases)
	for i, c := range cases {
		got := vectorindex.Split(c.Text, c.Size, c.Overlap)
		if len(c.Chunks) == 0 {
			assert.Empty(t, got, "case %d", i)
			continue
		}
		assert.Equal(t, c.Chunks, got, "case %d (size %d overlap %d)", i, c.Size, c.Overlap)
	}
}

func TestSplitBadOverlap(t *testing.T) {
	got := vectorindex.Split(strings.Repeat("a", 250), 100, 100)
	assert.Equal(t, []string{strings.Repeat("a", 100), strings.Repeat("a", 100), strings.Repeat("a", 50)}, got)
}

func TestChunkParams(t *testing.T) {
	size, overlap, err := vectorindex.ChunkParams(0, nil)
	require.NoError(t, err)
	assert.Equal(t, 1000, size)
	assert.Equal(t, 200, overlap)
	zero := 0
	_, overlap, err = vectorindex.ChunkParams(500, &zero)
	require.NoError(t, err)
	assert.Equal(t, 0, overlap)
	for _, c := range []struct {
		size    int
		overlap int
	}{{50, 0}, {5000, 0}, {1000, -1}, {1000, 1001}, {100, 100}} {
		ov := c.overlap
		_, _, err := vectorindex.ChunkParams(c.size, &ov)
		assert.ErrorContains(t, err, "validation error", "%+v", c)
	}
}

func TestQueryParams(t *testing.T) {
	k, err := vectorindex.QueryParams("q", 0)
	require.NoError(t, err)
	assert.Equal(t, 4, k)
	_, err = vectorindex.QueryParams("", 1)
	assert.Error(t, err)
	_, err = vectorindex.QueryParams(strings.Repeat("q", 501), 1)
	assert.Error(t, err)
	_, err = vectorindex.QueryParams("q", 11)
	assert.Error(t, err)
}

func dbContext(t *testing.T) context.Context {
	env := tooltest.Env(t)
	env.DB = testdb.New(t)
	env.Config.LLM.OpenAIAPIKey = "k"
	return tooltest.Context(env)
}

func sources(hits []vectorindex.Chunk) []string {
	out := make([]string, len(hits))
	for i, h := range hits {
		out[i] = h.Source
	}
	return out
}

func TestEmptySearchReleasesScope(t *testing.T) {
	ctx := dbContext(t)
	// Each subtest restores the endpoint immediately on return. A lingering
	// embedding worker would race with cleanup under go test -race.
	for i := range 8 {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			indextest.Fake(t, "k")
			hits, found, err := vectorindex.Search(ctx, "empty", 1)
			require.NoError(t, err)
			assert.False(t, found)
			assert.Empty(t, hits)
		})
	}
}

func TestIndexLifecycle(t *testing.T) {
	ctx := dbContext(t)
	fake := indextest.Fake(t, "k")

	_, found, err := vectorindex.Search(ctx, "anything", 4)
	require.NoError(t, err)
	assert.False(t, found)

	ix, err := vectorindex.Open(ctx)
	require.NoError(t, err)
	assert.False(t, ix.Existed())
	n, err := ix.Stage(vectorindex.Doc{Source: "https://a.example", SourceType: "t", Text: "golden retriever puppies love fetch"}, 1000, 200, true)
	require.NoError(t, err)
	assert.Equal(t, 1, n)
	_, err = ix.Stage(vectorindex.Doc{Source: "https://b.example", Text: "interest rates and bond yields\x00"}, 1000, 200, true)
	require.NoError(t, err)
	n, err = ix.Stage(vectorindex.Doc{Source: "https://empty.example", Text: "   "}, 1000, 200, true)
	require.NoError(t, err)
	assert.Zero(t, n)
	require.NoError(t, ix.Commit(ctx))

	hits, found, err := vectorindex.Search(ctx, "bond yields", 1)
	require.NoError(t, err)
	assert.True(t, found)
	require.Len(t, hits, 1)
	assert.Equal(t, "https://b.example", hits[0].Source)
	assert.Equal(t, "interest rates and bond yields", hits[0].Text, "NUL is stripped")

	// Re-indexing a source replaces its chunks; other sources stay.
	ix, err = vectorindex.Open(ctx)
	require.NoError(t, err)
	assert.True(t, ix.Existed())
	assert.Equal(t, 1, ix.OtherSources("https://a.example"))
	assert.Equal(t, 2, ix.OtherSources("https://new.example"))
	_, err = ix.Stage(vectorindex.Doc{Source: "https://a.example", Text: "cats chase laser pointers"}, 1000, 200, true)
	require.NoError(t, err)
	_, err = ix.Stage(vectorindex.Doc{Source: "https://b.example", Text: "appended bond note"}, 1000, 200, false)
	require.NoError(t, err)
	require.NoError(t, ix.Commit(ctx))

	hits, _, err = vectorindex.Search(ctx, "cats laser", 10)
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"https://a.example", "https://b.example", "https://b.example"}, sources(hits))
	assert.Equal(t, "https://a.example", hits[0].Source)
	for _, h := range hits {
		assert.NotContains(t, h.Text, "golden", "replaced chunk is gone")
	}
	assert.Positive(t, fake.Requests.Load())
}

func TestReplaceWithEmptyContent(t *testing.T) {
	ctx := dbContext(t)
	fake := indextest.Fake(t, "k")
	ix, err := vectorindex.Open(ctx)
	require.NoError(t, err)
	_, err = ix.Stage(vectorindex.Doc{Source: "a", Text: "old text about a"}, 1000, 0, true)
	require.NoError(t, err)
	_, err = ix.Stage(vectorindex.Doc{Source: "b", Text: "text about b"}, 1000, 0, true)
	require.NoError(t, err)
	require.NoError(t, ix.Commit(ctx))
	requests := fake.Requests.Load()

	// The page now has no text: its old chunks go, nothing is embedded.
	ix, err = vectorindex.Open(ctx)
	require.NoError(t, err)
	n, err := ix.Stage(vectorindex.Doc{Source: "a", Text: " \n "}, 1000, 0, true)
	require.NoError(t, err)
	assert.Zero(t, n)
	require.NoError(t, ix.Commit(ctx))
	assert.Equal(t, requests, fake.Requests.Load())
	hits, _, err := vectorindex.Search(ctx, "text about", 10)
	require.NoError(t, err)
	assert.Equal(t, []string{"b"}, sources(hits))
}

func TestEmbeddingBatches(t *testing.T) {
	ctx := dbContext(t)
	fake := indextest.Fake(t, "k")
	ix, err := vectorindex.Open(ctx)
	require.NoError(t, err)
	for i := range 1100 {
		_, err := ix.Stage(vectorindex.Doc{Source: fmt.Sprintf("s%d", i), Text: fmt.Sprintf("word%d text", i)}, 1000, 0, true)
		require.NoError(t, err)
	}
	require.NoError(t, ix.Commit(ctx))
	assert.EqualValues(t, 3, fake.Requests.Load(), "512 inputs per request")
	assert.EqualValues(t, 1100, fake.Inputs.Load())

	hits, _, err := vectorindex.Search(ctx, "word1017", 2)
	require.NoError(t, err)
	require.Len(t, hits, 2)
	// The fake hashes words into buckets, so another chunk may tie.
	assert.Contains(t, sources(hits), "s1017", "vectors are matched to inputs by index")
}

func TestStageFull(t *testing.T) {
	ctx := dbContext(t)
	fake := indextest.Fake(t, "k")
	ix, err := vectorindex.Open(ctx)
	require.NoError(t, err)
	ix.SetBudget(ix.Bytes() + 1000)
	_, err = ix.Stage(vectorindex.Doc{Source: "s", Text: "too big once the vector is counted"}, 1000, 0, true)
	assert.ErrorIs(t, err, vectorindex.ErrFull)
	require.NoError(t, ix.Commit(ctx), "nothing staged")
	assert.Zero(t, fake.Requests.Load(), "no embeddings for content that does not fit")
}

func TestEmbeddingError(t *testing.T) {
	ctx := dbContext(t)
	indextest.Fake(t, "other")
	ix, err := vectorindex.Open(ctx)
	require.NoError(t, err)
	_, err = ix.Stage(vectorindex.Doc{Source: "s", Text: "some text"}, 1000, 0, true)
	require.NoError(t, err)
	err = ix.Commit(ctx)
	require.ErrorContains(t, err, "compute embeddings")
	assert.ErrorContains(t, err, "401")
	ok, err := models.GetAgentToolData(ctx, tool.ScopeFrom(ctx).Env.DB, "agent1", "web_scraper", "vector_store_agent1", nil)
	require.NoError(t, err)
	assert.False(t, ok, "nothing saved")
}

func TestNoEmbeddingKey(t *testing.T) {
	ctx := tooltest.Context(tooltest.Env(t))
	_, err := vectorindex.Open(ctx)
	assert.ErrorIs(t, err, vectorindex.ErrNoEmbeddingKey)
	_, _, err = vectorindex.Search(ctx, "q", 1)
	assert.ErrorIs(t, err, vectorindex.ErrNoEmbeddingKey)
}

func TestLegacyRowAndClear(t *testing.T) {
	ctx := dbContext(t)
	indextest.Fake(t, "k")
	db := tool.ScopeFrom(ctx).Env.DB
	// An incompatible FAISS index from an older deployment.
	require.NoError(t, models.SaveAgentToolData(ctx, db, "agent1", "web_scraper", "vector_store_agent1",
		map[string]any{"faiss_files": map[string]string{"index.faiss": "AAAA"}, "chunk_size": 1000}))
	require.NoError(t, models.SaveAgentToolData(ctx, db, "agent1", "web_scraper", "indexed_urls_agent1",
		map[string]any{"https://x.example": map[string]any{"chunks": 1}}))

	_, found, err := vectorindex.Search(ctx, "q", 4)
	require.NoError(t, err)
	assert.False(t, found, "legacy rows read as empty")

	ix, err := vectorindex.Open(ctx)
	require.NoError(t, err)
	assert.False(t, ix.Existed())
	_, err = ix.Stage(vectorindex.Doc{Source: "s", Text: "fresh content"}, 1000, 0, true)
	require.NoError(t, err)
	require.NoError(t, ix.Commit(ctx))
	_, found, err = vectorindex.Search(ctx, "fresh", 4)
	require.NoError(t, err)
	assert.True(t, found, "the legacy row was replaced")
	ok, err := models.GetAgentToolData(ctx, db, "agent1", "web_scraper", "indexed_urls_agent1", nil)
	require.NoError(t, err)
	assert.False(t, ok, "the legacy metadata row is dropped on write")
	require.NoError(t, models.SaveAgentToolData(ctx, db, "agent1", "web_scraper", "indexed_urls_agent1", map[string]any{}))

	require.NoError(t, vectorindex.Clear(ctx))
	for _, key := range []string{"vector_store_agent1", "indexed_urls_agent1"} {
		ok, err := models.GetAgentToolData(ctx, db, "agent1", "web_scraper", key, nil)
		require.NoError(t, err)
		assert.False(t, ok, key)
	}
}

// TestConcurrentCommits checks that writers staging against the same
// snapshot keep each other's chunks.
func TestConcurrentCommits(t *testing.T) {
	ctx := dbContext(t)
	indextest.Fake(t, "k")
	var wg sync.WaitGroup
	for i := range 4 {
		ix, err := vectorindex.Open(ctx)
		require.NoError(t, err)
		_, err = ix.Stage(vectorindex.Doc{Source: fmt.Sprintf("s%d", i), Text: fmt.Sprintf("text number%d", i)}, 1000, 0, true)
		require.NoError(t, err)
		wg.Go(func() { assert.NoError(t, ix.Commit(ctx)) })
	}
	wg.Wait()
	hits, _, err := vectorindex.Search(ctx, "text", 10)
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"s0", "s1", "s2", "s3"}, sources(hits))
}
