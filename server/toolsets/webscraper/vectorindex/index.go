// Package vectorindex is the per-agent semantic index shared by the
// web_scraper and firecrawl toolsets.
//
// The Python tools kept a FAISS index in agent tool data. Here the index is
// a plain list of text chunks with their OpenAI embeddings, stored as one
// agent tool data row and searched by cosine similarity in memory. The row
// is bounded by the agent's tool storage cap (models.MaxAgentToolDataBytes),
// so a search scans at most a few thousand chunks.
//
// Both toolsets write the same row, under the key the Python tools used; a
// legacy FAISS row there cannot be read and is treated as an empty index
// that the next write replaces.
package vectorindex

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode"

	"gorm.io/gorm"

	"github.com/crestalnetwork/intentkit/server/models"
	"github.com/crestalnetwork/intentkit/server/tool"
)

// namespace is the agent tool data namespace of the index. The Python
// firecrawl tools wrote into web_scraper's store, so the index is shared.
const namespace = "web_scraper"

// storeVersion marks rows written by this package (FAISS rows have none).
const storeVersion = 1

func storeKey(agentID string) string { return "vector_store_" + agentID }

// metadataKey is the per-URL bookkeeping row of the Python tools. Nothing
// read it: it is dropped on the next write and by Clear.
func metadataKey(agentID string) string { return "indexed_urls_" + agentID }

// ErrFull reports content that does not fit the agent's tool storage.
var ErrFull = fmt.Errorf("agent tool storage is full (%d MB limit); no new content could be indexed",
	models.MaxAgentToolDataBytes>>20)

// ErrNoEmbeddingKey reports a deployment without an OpenAI key.
var ErrNoEmbeddingKey = errors.New("OpenAI API key not found in system configuration")

// Chunk is one indexed piece of text.
type Chunk struct {
	Text       string `json:"text"`
	Source     string `json:"source"`
	SourceType string `json:"source_type,omitempty"`
	// Vector is the base64 float32 embedding of Text.
	Vector string `json:"vector"`
}

type store struct {
	Version int     `json:"version"`
	Model   string  `json:"model"`
	Chunks  []Chunk `json:"chunks"`
}

// envelopeSize is the encoded size of an empty store.
var envelopeSize = func() int {
	b, _ := json.Marshal(store{Version: storeVersion, Model: EmbeddingModel, Chunks: []Chunk{}})
	return len(b)
}()

// vectorSize is the encoded size of one embedding.
var vectorSize = base64.StdEncoding.EncodedLen(EmbeddingDims * 4)

// chunkSize is the encoded size of c in the store, separator included. The
// base64 vector needs no JSON escaping, so only the rest is encoded.
func chunkSize(c Chunk) int {
	vec := len(c.Vector)
	c.Vector = ""
	b, _ := json.Marshal(c)
	return len(b) + vec + 1
}

// Doc is content to index.
type Doc struct {
	Source     string
	SourceType string
	Text       string
}

// Index stages new content against a snapshot of an agent's index. Nothing
// is locked while content is fetched and staged; Commit merges the staged
// chunks into the stored index under a per-agent database lock, so
// concurrent writers (in any process) never lose each other's chunks.
type Index struct {
	db       *gorm.DB
	agentID  string
	apiKey   string
	srcBytes map[string]int
	staged   []Chunk
	replace  map[string]bool
	bytes    int
	budget   int
}

// Open snapshots the calling agent's index for staging.
func Open(ctx context.Context) (*Index, error) {
	apiKey, err := embeddingKey(ctx)
	if err != nil {
		return nil, err
	}
	db, agentID, err := scopeDB(ctx)
	if err != nil {
		return nil, err
	}
	s, err := load(ctx, db, agentID)
	if err != nil {
		return nil, err
	}
	// The legacy metadata row is dropped on commit, so it does not count.
	var used int64
	err = db.WithContext(ctx).Model(&models.AgentToolData{}).
		Where("agent_id = ? AND NOT (tool = ? AND key IN ?)", agentID, namespace, []string{storeKey(agentID), metadataKey(agentID)}).
		Select("COALESCE(SUM(size), 0)").Scan(&used).Error
	if err != nil {
		return nil, fmt.Errorf("check tool storage: %w", err)
	}
	ix := &Index{
		db: db, agentID: agentID, apiKey: apiKey, srcBytes: map[string]int{}, replace: map[string]bool{},
		bytes: envelopeSize, budget: models.MaxAgentToolDataBytes - int(used),
	}
	for _, c := range s.Chunks {
		n := chunkSize(c)
		ix.bytes += n
		ix.srcBytes[c.Source] += n
	}
	return ix, nil
}

// Existed reports whether the index held chunks when opened.
func (ix *Index) Existed() bool { return len(ix.srcBytes) > 0 }

// Bytes is the encoded size of the index including staged chunks.
func (ix *Index) Bytes() int { return ix.bytes }

// OtherSources counts the distinct sources of the existing chunks other
// than source.
func (ix *Index) OtherSources(source string) int {
	n := len(ix.srcBytes)
	if _, ok := ix.srcBytes[source]; ok {
		n--
	}
	return n
}

// Stage splits doc into chunks to be embedded and stored on Commit and
// returns how many it made. With replace, the existing chunks of
// doc.Source are dropped on Commit, even when doc has no content left.
// ErrFull means the chunks do not fit; nothing is staged then.
func (ix *Index) Stage(doc Doc, size, overlap int, replace bool) (int, error) {
	text := strings.ReplaceAll(doc.Text, "\x00", "")
	freed := 0
	if replace && !ix.replace[doc.Source] {
		freed = ix.srcBytes[doc.Source]
	}
	room := ix.budget - ix.bytes + freed
	// A chunk holds at most size characters: reject text needing more
	// vectors than fit before splitting it.
	if nonSpace(text)/max(size, 1)*vectorSize > room {
		return 0, ErrFull
	}
	pieces := split(text, size, overlap)
	chunks := make([]Chunk, len(pieces))
	delta := 0
	for i, p := range pieces {
		chunks[i] = Chunk{Text: p, Source: doc.Source, SourceType: doc.SourceType}
		if delta += chunkSize(chunks[i]) + vectorSize; delta > room {
			return 0, ErrFull
		}
	}
	if replace {
		ix.replace[doc.Source] = true
	}
	ix.bytes += delta - freed
	ix.staged = append(ix.staged, chunks...)
	return len(chunks), nil
}

func nonSpace(s string) int {
	n := 0
	for _, r := range s {
		if !unicode.IsSpace(r) {
			n++
		}
	}
	return n
}

// Commit embeds the staged chunks and merges them into the stored index:
// the row is re-read and rewritten in one transaction holding a per-agent
// advisory lock. An Index is committed once.
func (ix *Index) Commit(ctx context.Context) error {
	if len(ix.staged) == 0 && len(ix.replace) == 0 {
		return nil
	}
	if len(ix.staged) > 0 {
		texts := make([]string, len(ix.staged))
		for i, c := range ix.staged {
			texts[i] = c.Text
		}
		vectors, err := embed(ctx, ix.apiKey, texts)
		if err != nil {
			return err
		}
		for i := range ix.staged {
			ix.staged[i].Vector = vectors[i]
		}
	}
	return ix.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := lockAgent(tx, ix.agentID); err != nil {
			return err
		}
		s, err := load(ctx, tx, ix.agentID)
		if err != nil {
			return err
		}
		kept := make([]Chunk, 0, len(s.Chunks)+len(ix.staged))
		for _, c := range s.Chunks {
			if !ix.replace[c.Source] {
				kept = append(kept, c)
			}
		}
		kept = append(kept, ix.staged...)
		size := envelopeSize
		for _, c := range kept {
			size += chunkSize(c)
		}
		if err := models.DeleteAgentToolData(ctx, tx, ix.agentID, namespace, metadataKey(ix.agentID)); err != nil {
			return err
		}
		st := store{Version: storeVersion, Model: EmbeddingModel, Chunks: kept}
		if err := models.SaveAgentToolData(ctx, tx, ix.agentID, namespace, storeKey(ix.agentID), st); err != nil {
			return fmt.Errorf("save index: %w", err)
		}
		ix.bytes = size
		return nil
	})
}

// Search returns the k chunks of the calling agent's index most similar to
// query; found is false when the index is empty.
func Search(ctx context.Context, query string, k int) (hits []Chunk, found bool, err error) {
	apiKey, err := embeddingKey(ctx)
	if err != nil {
		return nil, false, err
	}
	db, agentID, err := scopeDB(ctx)
	if err != nil {
		return nil, false, err
	}
	// Embed the query while the index loads; an empty index cancels it.
	ectx, cancel := context.WithCancel(ctx)
	defer cancel()
	type embedded struct {
		vectors []string
		err     error
	}
	done := make(chan embedded, 1)
	go func() {
		v, err := embed(ectx, apiKey, []string{query})
		done <- embedded{v, err}
	}()
	s, err := load(ctx, db, agentID)
	if err != nil || len(s.Chunks) == 0 {
		// Join the speculative request before releasing the caller's scope.
		// Cancellation alone can leave it accessing an already closed client.
		cancel()
		<-done
		return nil, false, err
	}
	e := <-done
	if e.err != nil {
		return nil, true, e.err
	}
	q, ok := new(vectorDecoder).decode(e.vectors[0])
	if !ok {
		return nil, true, errors.New("compute embeddings: malformed query embedding")
	}
	type scored struct {
		i     int
		score float64
	}
	all := make([]scored, 0, len(s.Chunks))
	var d vectorDecoder
	for i, c := range s.Chunks {
		if v, ok := d.decode(c.Vector); ok && len(v) == len(q) {
			all = append(all, scored{i, cosine(q, v)})
		}
	}
	slices.SortStableFunc(all, func(a, b scored) int { return cmp.Compare(b.score, a.score) })
	hits = make([]Chunk, 0, min(k, len(all)))
	for _, t := range all[:min(k, len(all))] {
		hits = append(hits, s.Chunks[t.i])
	}
	return hits, true, nil
}

// Clear deletes the calling agent's index.
func Clear(ctx context.Context) error {
	db, agentID, err := scopeDB(ctx)
	if err != nil {
		return err
	}
	return db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := lockAgent(tx, agentID); err != nil {
			return err
		}
		if err := models.DeleteAgentToolData(ctx, tx, agentID, namespace, storeKey(agentID)); err != nil {
			return err
		}
		return models.DeleteAgentToolData(ctx, tx, agentID, namespace, metadataKey(agentID))
	})
}

// lockAgent serializes index writers of an agent until tx ends.
func lockAgent(tx *gorm.DB, agentID string) error {
	if err := tx.Exec("SELECT pg_advisory_xact_lock(hashtextextended(?, 0))", "vectorindex:"+agentID).Error; err != nil {
		return fmt.Errorf("lock index: %w", err)
	}
	return nil
}

func embeddingKey(ctx context.Context) (string, error) {
	if key := tool.ScopeFrom(ctx).Env.Config.LLM.OpenAIAPIKey; key != "" {
		return key, nil
	}
	return "", ErrNoEmbeddingKey
}

func scopeDB(ctx context.Context) (*gorm.DB, string, error) {
	s := tool.ScopeFrom(ctx)
	if s.Env.DB == nil {
		return nil, "", errors.New("tool storage is not available")
	}
	return s.Env.DB, s.Agent.ID, nil
}

// load reads the stored index. A missing row, or a legacy FAISS row this
// runtime cannot read, is an empty index.
func load(ctx context.Context, db *gorm.DB, agentID string) (store, error) {
	var s store
	found, err := models.GetAgentToolData(ctx, db, agentID, namespace, storeKey(agentID), &s)
	if err != nil {
		return store{}, fmt.Errorf("load index: %w", err)
	}
	if !found || s.Version != storeVersion || s.Model != EmbeddingModel {
		return store{}, nil
	}
	return s, nil
}
