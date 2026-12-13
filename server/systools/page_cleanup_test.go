package systools

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"unicode/utf8"

	"charm.land/fantasy"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/crestalnetwork/intentkit/server/config"
	"github.com/crestalnetwork/intentkit/server/llm"
	"github.com/crestalnetwork/intentkit/server/tool"
	"github.com/crestalnetwork/intentkit/server/tool/tooltest"
	"github.com/crestalnetwork/intentkit/server/tracing"
)

func setPageModel(t *testing.T, env *tool.Env, fm *synthModel, window int) {
	t.Helper()
	info := &llm.ModelInfo{ID: "cleanup", Name: "Test", Provider: llm.ProviderOpenRouter, ContextLength: window, OutputLength: 1000, Enabled: true}
	reg, err := llm.NewRegistry(&config.LLM{}, llm.NewCatalog([]*llm.ModelInfo{info}), http.DefaultClient)
	require.NoError(t, err)
	reg.Override(info, fm)
	env.LLM = reg
}

func TestWebpageCleanupPerRun(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var renders int
		article := "[Home](/)\n\n" + strings.Repeat("sample text ", 1800)
		pages := []string{"# Status\n\n- All services\n    - healthy", article, article, article + " update", article}
		env := pageEnv(t, func(*http.Request) (*http.Response, error) {
			body, err := json.Marshal(map[string]any{"success": true, "result": pages[renders]})
			renders++
			return pageResponse(200, string(body)), err
		})
		fm := &synthModel{reply: func(_ int, c fantasy.Call) (string, error) {
			if strings.HasSuffix(c.Prompt[1].Content[0].(fantasy.TextPart).Text, "update") {
				return "updated", nil
			}
			return "article", nil
		}}
		setPageModel(t, env, fm, 250_000)
		var charged atomic.Int64
		run := func() (context.Context, *tool.Tool) {
			ctx := tooltest.Context(env)
			s := tool.ScopeFrom(ctx)
			s.ChargeInternalLLM = func(context.Context, *llm.ModelInfo, tool.InternalUsage) { charged.Add(1) }
			return ctx, searchTools(s)[1]
		}
		ctx, reader := run()
		for i, want := range []string{pages[0], "article", "article", "updated", "article"} {
			if i == 4 {
				ctx, reader = run()
			}
			got, failed, err := tooltest.Call(ctx, reader, map[string]any{"url": "https://example.com"})
			require.NoError(t, err)
			require.False(t, failed)
			assert.Equal(t, want, got)
		}
		assert.Equal(t, len(pages), renders, "each read uses fresh source data")
		assert.Equal(t, 3, fm.count())
		assert.EqualValues(t, 3, charged.Load(), "only actual model calls incur an internal charge")
		t.Logf("read requests=%d renders=%d cleanup calls=%d internal charges=%d", len(pages), renders, fm.count(), charged.Load())
	})
}

func TestWebpageCleanupConcurrent(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		env := tooltest.Env(t)
		fm := &synthModel{reply: func(_ int, _ fantasy.Call) (string, error) {
			<-release
			return "article", nil
		}}
		setPageModel(t, env, fm, 250_000)
		ctx := tooltest.Context(env)
		scope := tool.ScopeFrom(ctx)
		var charged atomic.Int64
		scope.ChargeInternalLLM = func(context.Context, *llm.ModelInfo, tool.InternalUsage) { charged.Add(1) }
		reader := new(pageReader)
		article := "[Home](/)\n\nbody"
		type result struct{ text, mode string }
		read := func(ctx context.Context) result {
			var stats tracing.WebpageStats
			text := reader.clean(ctx, scope, article, &stats)
			return result{text, stats.Cleanup}
		}
		const n = 20
		done := make(chan result, n)
		go func() { done <- read(ctx) }()
		synctest.Wait()
		for range n - 1 {
			go func() { done <- read(ctx) }()
		}
		cancelCtx, cancel := context.WithCancel(ctx)
		cancelled := make(chan result, 1)
		go func() { cancelled <- read(cancelCtx) }()
		synctest.Wait()
		cancel()
		assert.Equal(t, result{article, "fallback"}, <-cancelled)
		assert.Equal(t, 1, fm.count())
		close(release)
		modes := make(map[string]int)
		for range n {
			got := <-done
			assert.Equal(t, "article", got.text)
			modes[got.mode]++
		}
		assert.Equal(t, map[string]int{"generated": 1, "reused": n - 1}, modes)
		assert.EqualValues(t, 1, charged.Load())
		assert.Equal(t, 1, fm.count())
		for i := range len(reader.pages) {
			var stats tracing.WebpageStats
			reader.clean(ctx, scope, article+strings.Repeat("!", i+1), &stats)
			assert.Equal(t, "generated", stats.Cleanup)
		}
		assert.Equal(t, "generated", read(ctx).mode, "the oldest page was evicted")
	})
}

func TestWebpageCleanupBoundedInputAndFallback(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		article := "[Header](/)\n" + strings.Repeat("网页测试", 30_000)
		body, err := json.Marshal(map[string]any{"success": true, "result": article})
		require.NoError(t, err)
		env := pageEnv(t, func(*http.Request) (*http.Response, error) { return pageResponse(200, string(body)), nil })
		fm := &synthModel{reply: func(i int, c fantasy.Call) (string, error) {
			switch i {
			case 0:
				return "", errors.New("temporary")
			case 1:
				return " ", nil
			default:
				return "main text", nil
			}
		}}
		setPageModel(t, env, fm, 250_000)
		ctx := tooltest.Context(env)
		reader := searchTools(tool.ScopeFrom(ctx))[1]
		for i := range 4 {
			got, failed, err := tooltest.Call(ctx, reader, map[string]any{"url": "https://example.com"})
			require.NoError(t, err)
			require.False(t, failed)
			require.True(t, utf8.ValidString(got))
			require.LessOrEqual(t, len(got), 50_000)
			assert.True(t, strings.Contains(got, "truncated"))
			if i < 2 {
				assert.True(t, strings.HasPrefix(got, "[Header]"))
			} else {
				assert.True(t, strings.HasPrefix(got, "main text"))
			}
		}
		assert.Equal(t, 3, fm.count(), "failed and empty results are never cached")
		_, input := fm.prompt(0)
		assert.True(t, utf8.ValidString(input))
		assert.LessOrEqual(t, len(input), 100_000)
		t.Logf("rendered bytes=%d cleanup input bytes=%d", len(article), len(input))
	})
}
