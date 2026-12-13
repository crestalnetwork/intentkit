package engine

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"runtime"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"charm.land/fantasy"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"github.com/crestalnetwork/intentkit/server/config"
	"github.com/crestalnetwork/intentkit/server/internal/testdb"
	"github.com/crestalnetwork/intentkit/server/llm"
	"github.com/crestalnetwork/intentkit/server/models"
	"github.com/crestalnetwork/intentkit/server/tool"
)

// slowModel streams a tool call, then a reply, each after a delay that
// stands in for provider latency.
type slowModel struct {
	fakeModel
	delay time.Duration
	live  atomic.Int64
	peak  atomic.Int64
}

func (m *slowModel) Stream(ctx context.Context, call fantasy.Call) (fantasy.StreamResponse, error) {
	hasResult := false
	for _, msg := range call.Prompt {
		for _, p := range msg.Content {
			if _, ok := p.(fantasy.ToolResultPart); ok {
				hasResult = true
			}
		}
	}
	return func(yield func(fantasy.StreamPart) bool) {
		n := m.live.Add(1)
		defer m.live.Add(-1)
		for {
			p := m.peak.Load()
			if n <= p || m.peak.CompareAndSwap(p, n) {
				break
			}
		}
		select {
		case <-ctx.Done():
			yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeError, Error: ctx.Err()})
			return
		case <-time.After(m.delay):
		}
		parts := toolParts("c1", "echo", `{"message":"ping","display_message":"Echoing"}`)
		if hasResult {
			parts = textParts("done", 100, 10)
		}
		for _, p := range parts {
			if !yield(p) {
				return
			}
		}
	}, nil
}

// Count round trips without formatting or collecting SQL or parameters.
type loadQueries struct {
	logger.Interface
	n atomic.Int64
}

func (q *loadQueries) Trace(context.Context, time.Time, func() (string, int64), error) {
	q.n.Add(1)
}

// TestLoad runs many concurrent two-step runs (tool call + reply) on
// distinct threads. It is skipped unless INTENTKIT_LOAD_RUNS is set:
//
//	INTENTKIT_LOAD_RUNS=1000 INTENTKIT_TEST_PG=... go test ./engine -run TestLoad -v
func TestLoad(t *testing.T) {
	runs, _ := strconv.Atoi(os.Getenv("INTENTKIT_LOAD_RUNS"))
	if runs <= 0 {
		t.Skip("set INTENTKIT_LOAD_RUNS to run the load test")
	}
	registerTestToolset()
	queries := &loadQueries{Interface: logger.Discard}
	db := testdb.New(t).Session(&gorm.Session{Logger: queries})
	sqlDB, err := db.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(20)
	m := &slowModel{delay: 2 * time.Second}
	info := &llm.ModelInfo{ID: "fake", Name: "Fake", Provider: llm.ProviderOpenRouter,
		ContextLength: 100_000, OutputLength: 1000, Enabled: true}
	reg, err := llm.NewRegistry(&config.LLM{}, llm.NewCatalog([]*llm.ModelInfo{info}), http.DefaultClient)
	require.NoError(t, err)
	reg.Override(info, m)
	env := &tool.Env{
		Config:   &config.Config{MaxConcurrentRuns: runs, MaxSteps: 10},
		DB:       db,
		HTTP:     http.DefaultClient,
		Guarded:  http.DefaultClient,
		LLM:      reg,
		Settings: models.NewSettings(db),
		Log:      zap.NewNop(),
	}
	e := New(Options{Env: env})
	require.NoError(t, db.Create(&models.Agent{ID: "a1", Model: "fake", Toolsets: models.NewJSONB([]string{"testkit"})}).Error)

	latencies := make([]time.Duration, runs)
	queries.n.Store(0)
	poolBefore := sqlDB.Stats()
	runtime.GC()
	var before runtime.MemStats
	runtime.ReadMemStats(&before)
	goBefore := runtime.NumGoroutine()

	var peakHeap atomic.Uint64
	peakHeap.Store(before.HeapInuse)
	stop := make(chan struct{})
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		ticker := time.NewTicker(50 * time.Millisecond)
		defer ticker.Stop()
		var ms runtime.MemStats
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				runtime.ReadMemStats(&ms)
				if ms.HeapInuse > peakHeap.Load() {
					peakHeap.Store(ms.HeapInuse)
				}
			}
		}
	}()

	start := time.Now()
	var wg sync.WaitGroup
	var ok atomic.Int64
	for i := range runs {
		wg.Go(func() {
			uid := "u1"
			begin := time.Now()
			out := e.Execute(context.Background(), Request{Message: models.ChatMessage{
				AgentID: "a1", ChatID: fmt.Sprintf("load-%d", i), UserID: &uid, AuthorID: uid,
				AuthorType: models.AuthorWeb, Message: "go"}, TeamID: "t1"})
			latencies[i] = time.Since(begin)
			if len(out) == 2 && out[0].AuthorType == models.AuthorTool && len(out[0].ToolCalls.Data) == 1 &&
				out[0].ToolCalls.Data[0].Response == "echo:ping" && out[1].Message == "done" {
				ok.Add(1)
			}
		})
	}
	wg.Wait()
	elapsed := time.Since(start)
	close(stop)
	<-stopped
	e.Wait()
	poolAfter := sqlDB.Stats()

	runtime.GC()
	var after runtime.MemStats
	runtime.ReadMemStats(&after)
	slices.Sort(latencies)
	percentile := func(p int) time.Duration { return latencies[(runs*p+99)/100-1].Round(time.Millisecond) }
	t.Logf("p50=%s p95=%s p99=%s alloc_per_run=%dB queries=%d pool_waits=%d cumulative_pool_wait=%s",
		percentile(50), percentile(95), percentile(99), (after.TotalAlloc-before.TotalAlloc)/uint64(runs),
		queries.n.Load(), poolAfter.WaitCount-poolBefore.WaitCount, (poolAfter.WaitDuration - poolBefore.WaitDuration).Round(time.Millisecond))
	t.Logf("runs=%d ok=%d elapsed=%s (model latency 2x%s) peak concurrent model streams=%d",
		runs, ok.Load(), elapsed.Round(time.Millisecond), m.delay, m.peak.Load())
	t.Logf("heap in use: before=%.1fMB peak=%.1fMB after=%.1fMB; peak per run≈%.1fKB; goroutines before=%d after=%d",
		mb(before.HeapInuse), mb(peakHeap.Load()), mb(after.HeapInuse),
		float64(peakHeap.Load()-before.HeapInuse)/float64(runs)/1024, goBefore, runtime.NumGoroutine())
	require.EqualValues(t, runs, ok.Load())
	require.Zero(t, poolAfter.InUse)
	require.Zero(t, m.live.Load())
}

func mb(b uint64) float64 { return float64(b) / (1 << 20) }
