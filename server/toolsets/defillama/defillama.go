// Package defillama reads DeFi market data (TVL, token prices, stablecoins,
// yields, DEX volumes and fees) from the public DeFi Llama API.
//
// Several endpoints return megabytes of JSON, more than a model can read:
// tools shape them into bounded summaries (top entries, sampled histories)
// and share slow-moving results across agents for a few minutes.
package defillama

import (
	"cmp"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/crestalnetwork/intentkit/server/tool"
)

//go:embed defillama.jpeg
var icon []byte

// Upstream base URLs; variables so tests can point them at a fake.
var (
	apiBaseURL         = "https://api.llama.fi"
	coinsBaseURL       = "https://coins.llama.fi"
	stablecoinsBaseURL = "https://stablecoins.llama.fi"
	yieldsBaseURL      = "https://yields.llama.fi"
)

func init() {
	tool.Register(&tool.Toolset{
		Name:  "defillama",
		Title: "DeFiLlama",
		Description: "Integration with DeFi Llama API providing comprehensive decentralized finance data " +
			"including token prices, protocol TVL, DEX volumes, and stablecoin metrics",
		Tags:     []string{"Analytics", "DeFi"},
		Web3:     true,
		Icon:     "defillama.jpeg",
		IconData: icon,
		Tools: []*tool.Tool{
			// TVL
			fetchProtocols, fetchProtocol, fetchTotalHistoricalTVL, fetchChainHistoricalTVL,
			fetchProtocolTVL, fetchChains,
			// Coins
			fetchCurrentPrices, fetchHistoricalPrices, fetchBatchHistoricalPrices, fetchPriceChart,
			fetchPricePercentage, fetchFirstPrice, fetchBlock,
			// Stablecoins
			fetchStablecoins, fetchStablecoinCharts, fetchStablecoinChains, fetchStablecoinPrices,
			// Yields
			fetchPools, fetchPoolChart,
			// Volumes and fees
			fetchDexOverview, fetchDexSummary, fetchOptionsOverview, fetchFeesOverview,
		},
	})
}

// Each tool allows an agent 30 calls per 5 minutes.
const (
	callLimit  = 30
	callWindow = 5 * time.Minute
)

// newTool builds a read-only DeFi Llama tool guarded by the per-agent limit.
func newTool[In any](spec tool.Spec, run func(context.Context, In) (tool.Result, error)) *tool.Tool {
	spec.Parallel = true
	return tool.New(spec, func(ctx context.Context, in In) (tool.Result, error) {
		key := spec.Name + ":" + tool.ScopeFrom(ctx).Agent.ID
		if err := tool.RateLimit(ctx, key, callLimit, callWindow); err != nil {
			return tool.Result{}, err
		}
		return run(ctx, in)
	})
}

// fetch GETs one endpoint, decodes it into T and returns shape's view of it
// as JSON.
func fetch[T any](ctx context.Context, rawURL string, query url.Values, shape func(T) any) (tool.Result, error) {
	var raw T
	if err := getJSON(ctx, rawURL, query, &raw); err != nil {
		return tool.Result{}, err
	}
	return tool.JSON(shape(raw))
}

// fetchShared is fetch for slow-moving data: the shaped result is shared by
// every caller for cacheTTL.
func fetchShared[T any](ctx context.Context, rawURL string, query url.Values, shape func(T) any) (tool.Result, error) {
	key := rawURL
	if len(query) > 0 {
		key += "?" + query.Encode()
	}
	return cache.get(ctx, key, func(ctx context.Context) (tool.Result, error) {
		return fetch(ctx, rawURL, query, shape)
	})
}

const (
	// maxBody caps an upstream response. The protocol list, the pool list
	// and a large protocol's history exceed the 10 MB cap of tool.Do.
	maxBody        = 64 << 20
	requestTimeout = 60 * time.Second
)

// getJSON GETs rawURL with the shared client and decodes the JSON body. It
// is tool.Do with a larger body cap.
func getJSON(ctx context.Context, rawURL string, query url.Values, out any) error {
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	if len(query) > 0 {
		rawURL += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := tool.ScopeFrom(ctx).Env.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return fmt.Errorf("DeFi Llama API error: %w",
			&tool.HTTPError{Status: resp.StatusCode, Body: tool.Truncate(strings.TrimSpace(string(body)), 200)})
	}
	if len(body) > maxBody {
		return fmt.Errorf("DeFi Llama response is larger than %d MB", maxBody>>20)
	}
	if err := json.Unmarshal(body, out); err != nil && !scalarDrift(err) {
		return fmt.Errorf("decode DeFi Llama response: %w", err)
	}
	return nil
}

// scalarDrift reports whether err only means a field held a scalar of an
// unexpected type. Such fields are left empty instead of failing a response
// of thousands of entries; a changed object or array shape still fails.
func scalarDrift(err error) bool {
	var typeErr *json.UnmarshalTypeError
	return errors.As(err, &typeErr) && typeErr.Field != "" &&
		typeErr.Value != "object" && typeErr.Value != "array"
}

// pathList escapes items as path segments joined by commas.
func pathList(items []string) string {
	escaped := make([]string, len(items))
	for i, s := range items {
		escaped[i] = url.PathEscape(strings.TrimSpace(s))
	}
	return strings.Join(escaped, ",")
}

// value dereferences an optional number (nil counts as zero).
func value(f *float64) float64 {
	if f == nil {
		return 0
	}
	return *f
}

// sortDesc orders s by key, largest first, keeping ties in upstream order.
func sortDesc[T any](s []T, key func(T) float64) {
	slices.SortStableFunc(s, func(a, b T) int { return cmp.Compare(key(b), key(a)) })
}

// maxListed caps list endpoints that return thousands of entries; the
// largest entries are kept.
const maxListed = 100

// top returns the maxListed largest entries of s by key.
func top[T any](s []T, key func(T) float64) []T {
	sortDesc(s, key)
	return s[:min(maxListed, len(s))]
}

// Long daily histories keep their most recent points and an even sample of
// the older ones.
const (
	recentPoints = 60
	olderPoints  = 100
)

// history is a possibly sampled time series.
type history[T any] struct {
	Data        []T    `json:"data"`
	TotalPoints int    `json:"total_points"`
	Note        string `json:"note,omitempty"`
}

func sampleHistory[T any](pts []T) history[T] {
	h := history[T]{Data: pts, TotalPoints: len(pts)}
	if len(pts) <= recentPoints+olderPoints {
		return h
	}
	older := pts[:len(pts)-recentPoints]
	step := (len(older) + olderPoints - 1) / olderPoints
	data := make([]T, 0, olderPoints+recentPoints)
	// Start so that the last older point is kept and the spacing runs into
	// the recent part evenly.
	for i := (len(older) - 1) % step; i < len(older); i += step {
		data = append(data, older[i])
	}
	h.Data = append(data, pts[len(older):]...)
	h.Note = fmt.Sprintf("The most recent %d points are complete; older history is sampled every %d points.",
		recentPoints, step)
	return h
}

// Shaped results of slow-moving endpoints are shared for cacheTTL; about
// cacheSize distinct requests are kept (fetches in flight are never evicted).
const (
	cacheTTL  = 5 * time.Minute
	cacheSize = 256
)

// fetchSlots bounds concurrent upstream fetches: each holds a response of up
// to several megabytes while it is decoded.
var fetchSlots = make(chan struct{}, 8)

type cacheEntry struct {
	ready   chan struct{} // closed once res and err are set
	res     tool.Result
	err     error
	expires time.Time
}

func (e *cacheEntry) done() bool {
	select {
	case <-e.ready:
		return true
	default:
		return false
	}
}

// responseCache shares shaped results across agents. Concurrent misses for
// one request wait on a single upstream fetch.
type responseCache struct {
	mu      sync.Mutex
	entries map[string]*cacheEntry
}

func newResponseCache() *responseCache {
	return &responseCache{entries: map[string]*cacheEntry{}}
}

var cache = newResponseCache()

func (c *responseCache) get(ctx context.Context, key string, load func(context.Context) (tool.Result, error)) (tool.Result, error) {
	c.mu.Lock()
	e, ok := c.entries[key]
	if !ok || (e.done() && time.Now().After(e.expires)) {
		c.evictLocked()
		e = &cacheEntry{ready: make(chan struct{})}
		c.entries[key] = e
		// The fetch outlives a cancelled caller so the others still get it.
		// Its result is shared across agents, so load may only use the
		// scope's Env, never the caller's identity.
		go c.fill(context.WithoutCancel(ctx), key, e, load)
	}
	c.mu.Unlock()
	select {
	case <-e.ready:
		return e.res, e.err
	case <-ctx.Done():
		return tool.Result{}, ctx.Err()
	}
}

func (c *responseCache) fill(ctx context.Context, key string, e *cacheEntry, load func(context.Context) (tool.Result, error)) {
	fetchSlots <- struct{}{}
	res, err := load(ctx)
	<-fetchSlots
	c.mu.Lock()
	e.res, e.err, e.expires = res, err, time.Now().Add(cacheTTL)
	if err != nil && c.entries[key] == e {
		delete(c.entries, key) // failures are not cached
	}
	c.mu.Unlock()
	close(e.ready)
}

// evictLocked makes room for one entry: expired entries go first, then the
// one expiring soonest. Fetches in flight are kept.
func (c *responseCache) evictLocked() {
	if len(c.entries) < cacheSize {
		return
	}
	now := time.Now()
	maps.DeleteFunc(c.entries, func(_ string, e *cacheEntry) bool { return e.done() && now.After(e.expires) })
	if len(c.entries) < cacheSize {
		return
	}
	var oldest string
	for k, e := range c.entries {
		if e.done() && (oldest == "" || e.expires.Before(c.entries[oldest].expires)) {
			oldest = k
		}
	}
	delete(c.entries, oldest)
}
