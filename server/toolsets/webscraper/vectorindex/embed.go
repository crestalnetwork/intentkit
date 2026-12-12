package vectorindex

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"net/http"
	"time"

	"github.com/crestalnetwork/intentkit/server/tool"
)

// EmbeddingModel embeds every chunk of the shared index. One index needs
// one model, so both toolsets use the one the Python firecrawl tools used.
const EmbeddingModel = "text-embedding-3-small"

// EmbeddingDims is the vector length of EmbeddingModel, used to size
// chunks before they are embedded.
const EmbeddingDims = 1536

// EmbeddingsURL is the OpenAI embeddings endpoint; a variable so tests can
// point it at a fake.
var EmbeddingsURL = "https://api.openai.com/v1/embeddings"

const (
	// Batch limits keep a request well under the API caps (2048 inputs and
	// 300k tokens per request).
	maxBatchInputs = 512
	maxBatchChars  = 100_000
	// maxParallelBatches bounds the requests in flight for one call.
	maxParallelBatches = 4
)

// embed returns the base64 float32 (little-endian) embedding of each text,
// the API's compact wire format, stored as is. Batches run concurrently.
func embed(ctx context.Context, apiKey string, texts []string) ([]string, error) {
	out := make([]string, len(texts))
	var batches [][2]int
	for start := 0; start < len(texts); {
		end, chars := start, 0
		for end < len(texts) && end-start < maxBatchInputs && (end == start || chars+len(texts[end]) <= maxBatchChars) {
			chars += len(texts[end])
			end++
		}
		batches = append(batches, [2]int{start, end})
		start = end
	}
	if len(batches) == 1 {
		return out, embedBatch(ctx, apiKey, texts, out)
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	sem := make(chan struct{}, maxParallelBatches)
	errs := make(chan error, len(batches))
	for _, b := range batches {
		go func() {
			sem <- struct{}{}
			defer func() { <-sem }()
			err := ctx.Err()
			if err == nil {
				err = embedBatch(ctx, apiKey, texts[b[0]:b[1]], out[b[0]:b[1]])
			}
			if err != nil {
				cancel() // stop the other batches
			}
			errs <- err
		}()
	}
	var first error
	for range batches {
		// Report the failure itself, not the cancellations it caused.
		if err := <-errs; err != nil && (first == nil || errors.Is(first, context.Canceled)) {
			first = err
		}
	}
	return out, first
}

// embedBatch embeds texts into dst (same length).
func embedBatch(ctx context.Context, apiKey string, texts, dst []string) error {
	var resp struct {
		Data []struct {
			Index     int    `json:"index"`
			Embedding string `json:"embedding"`
		} `json:"data"`
	}
	err := tool.DoJSON(ctx, tool.Request{
		Method:  http.MethodPost,
		URL:     EmbeddingsURL,
		Headers: map[string]string{"Authorization": "Bearer " + apiKey},
		Body:    map[string]any{"model": EmbeddingModel, "input": texts, "encoding_format": "base64"},
		Timeout: 60 * time.Second,
	}, &resp)
	if err != nil {
		return fmt.Errorf("compute embeddings: %w", err)
	}
	for _, d := range resp.Data {
		if d.Index < 0 || d.Index >= len(dst) {
			return fmt.Errorf("compute embeddings: unexpected index %d", d.Index)
		}
		dst[d.Index] = d.Embedding
	}
	for _, v := range dst {
		if v == "" {
			return fmt.Errorf("compute embeddings: %d inputs, %d embeddings returned", len(dst), len(resp.Data))
		}
	}
	return nil
}

// vectorDecoder decodes stored embeddings, reusing its buffers: a decoded
// vector is valid until the next call.
type vectorDecoder struct {
	raw []byte
	vec []float32
}

func (d *vectorDecoder) decode(enc string) ([]float32, bool) {
	n := base64.StdEncoding.DecodedLen(len(enc))
	if cap(d.raw) < n {
		d.raw = make([]byte, n)
	}
	m, err := base64.StdEncoding.Decode(d.raw[:n], []byte(enc))
	if err != nil || m%4 != 0 || m == 0 {
		return nil, false
	}
	dims := m / 4
	if cap(d.vec) < dims {
		d.vec = make([]float32, dims)
	}
	d.vec = d.vec[:dims]
	for i := range dims {
		d.vec[i] = math.Float32frombits(binary.LittleEndian.Uint32(d.raw[i*4:]))
	}
	return d.vec, true
}

// cosine returns the cosine similarity of equal-length vectors.
func cosine(a, b []float32) float64 {
	var dot, na, nb float64
	for i := range a {
		x, y := float64(a[i]), float64(b[i])
		dot += x * y
		na += x * x
		nb += y * y
	}
	if na == 0 || nb == 0 {
		return 0
	}
	return dot / (math.Sqrt(na) * math.Sqrt(nb))
}
