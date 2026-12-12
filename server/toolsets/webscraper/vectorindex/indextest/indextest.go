// Package indextest fakes the OpenAI embeddings endpoint for tests of
// toolsets using vectorindex.
package indextest

import (
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"hash/fnv"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"unicode"

	"github.com/crestalnetwork/intentkit/server/toolsets/webscraper/vectorindex"
)

// dims is the vector length of the fake embeddings.
const dims = vectorindex.EmbeddingDims

// Embeddings counts calls to the fake endpoint.
type Embeddings struct {
	Requests atomic.Int64
	Inputs   atomic.Int64
}

// Fake points vectorindex at a fake embeddings endpoint for the test. The
// vectors are hashed bags of words, so texts sharing words are similar.
// Requests must carry "Bearer <apiKey>".
func Fake(t testing.TB, apiKey string) *Embeddings {
	t.Helper()
	e := &Embeddings{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+apiKey {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"message":"Incorrect API key provided"}}`))
			return
		}
		var req struct {
			Model          string   `json:"model"`
			Input          []string `json:"input"`
			EncodingFormat string   `json:"encoding_format"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Model != vectorindex.EmbeddingModel ||
			req.EncodingFormat != "base64" || len(req.Input) == 0 {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		e.Requests.Add(1)
		e.Inputs.Add(int64(len(req.Input)))
		type item struct {
			Index     int    `json:"index"`
			Embedding string `json:"embedding"`
		}
		data := make([]item, len(req.Input))
		// Answer in reverse order: clients must place results by index.
		for i, text := range req.Input {
			data[len(req.Input)-1-i] = item{Index: i, Embedding: vector(text)}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
	}))
	t.Cleanup(srv.Close)
	old := vectorindex.EmbeddingsURL
	vectorindex.EmbeddingsURL = srv.URL
	t.Cleanup(func() { vectorindex.EmbeddingsURL = old })
	return e
}

// vector returns the fake base64 embedding of text.
func vector(text string) string {
	v := make([]float32, dims)
	for _, w := range strings.FieldsFunc(strings.ToLower(text), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsNumber(r)
	}) {
		h := fnv.New32a()
		_, _ = h.Write([]byte(w))
		v[h.Sum32()%dims]++
	}
	var norm float64
	for _, x := range v {
		norm += float64(x) * float64(x)
	}
	b := make([]byte, dims*4)
	for i, x := range v {
		if norm > 0 {
			x = float32(float64(x) / math.Sqrt(norm))
		}
		binary.LittleEndian.PutUint32(b[i*4:], math.Float32bits(x))
	}
	return base64.StdEncoding.EncodeToString(b)
}
