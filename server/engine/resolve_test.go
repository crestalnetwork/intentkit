package engine

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"charm.land/fantasy"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/crestalnetwork/intentkit/server/models"
	"github.com/crestalnetwork/intentkit/server/tool"
)

var registerDynOnce sync.Once

// dynResolves counts the resolutions of the registered dynamic toolset.
var dynResolves atomic.Int32

func registerDynamicToolset() {
	registerDynOnce.Do(func() {
		remote := tool.NewDynamic(tool.Spec{Name: "remote_echo", Description: "Echo remotely."},
			map[string]any{"text": map[string]any{"type": "string"}}, []string{"text"},
			func(_ context.Context, input []byte) (tool.Result, error) {
				return tool.Text("remote:" + string(input)), nil
			})
		tool.Register(&tool.Toolset{
			Name: "testdyn", Title: "Dynamic", Description: "remote tools",
			Resolve: func(_ context.Context, s *tool.Scope) ([]*tool.Tool, error) {
				dynResolves.Add(1)
				if s.UserID == "" {
					return nil, nil
				}
				return []*tool.Tool{remote}, nil
			},
		})
	})
}

func TestDynamicToolsetsStableOrder(t *testing.T) {
	makeTool := func(name string) *tool.Tool { return &tool.Tool{Spec: tool.Spec{Name: name}} }
	z, a, duplicate := makeTool("z"), makeTool("a"), makeTool("a")
	hidden := makeTool("hidden")
	hidden.TeamOnly = true
	tools := []*tool.Tool{z, a, hidden}
	set := func(list []*tool.Tool) *tool.Toolset {
		return &tool.Toolset{Resolve: func(context.Context, *tool.Scope) ([]*tool.Tool, error) { return list, nil }}
	}
	st := runState{e: &Engine{}, scope: &tool.Scope{Agent: &models.Agent{}}}
	st.req.ExtraToolsets = []*tool.Toolset{set(tools), set([]*tool.Tool{duplicate})}
	bound := st.bindTools(t.Context())
	require.Len(t, bound, 2)
	assert.Same(t, a, bound[0], "keep the first selected resolver's definition")
	assert.Same(t, z, bound[1])
	assert.Same(t, z, tools[0], "do not mutate a shared resolver result")
	st.req.ExtraToolsets[0] = set([]*tool.Tool{a, hidden, z})
	assert.Equal(t, bound, st.bindTools(t.Context()))
}

func TestDynamicToolsetsResolvePerRun(t *testing.T) {
	registerDynamicToolset()
	before := dynResolves.Load()
	old := resolveTimeout
	resolveTimeout = 200 * time.Millisecond
	t.Cleanup(func() { resolveTimeout = old })

	fm := &fakeModel{script: func(n int, _ fantasy.Call) []fantasy.StreamPart {
		if n == 0 {
			return toolParts("c1", "remote_echo", `{"text":"hi","display_message":"Echoing"}`)
		}
		return textParts("done", 10, 2)
	}}
	h := newHarness(t, fm, 100_000)
	require.NoError(t, h.db.Model(&models.Agent{}).Where("id = ?", "a1").
		Update("toolsets", models.NewJSONB([]string{"testkit", "testdyn"})).Error)

	var slowCalled atomic.Bool
	slow := &tool.Toolset{Name: "slow", Resolve: func(ctx context.Context, _ *tool.Scope) ([]*tool.Tool, error) {
		slowCalled.Store(true)
		<-ctx.Done() // a stuck server: the run goes on without its tools
		return nil, ctx.Err()
	}}
	off := &tool.Toolset{Name: "off", Available: func(*tool.Env) bool { return false },
		Resolve: func(context.Context, *tool.Scope) ([]*tool.Tool, error) {
			t.Error("an unavailable toolset was resolved")
			return nil, nil
		}}

	uid := "u1"
	start := time.Now()
	r := h.e.Stream(context.Background(), Request{
		Message: models.ChatMessage{AgentID: "a1", ChatID: "dyn", UserID: &uid, AuthorID: uid,
			AuthorType: models.AuthorWeb, Message: "echo hi"},
		TeamID:        "t1",
		ExtraToolsets: []*tool.Toolset{slow, off},
	})
	var frames []models.ChatMessage
	for f := range r.Frames() {
		if !f.Pending {
			frames = append(frames, f)
		}
	}
	assert.Less(t, time.Since(start), 5*time.Second)
	assert.True(t, slowCalled.Load())
	assert.EqualValues(t, 1, dynResolves.Load()-before)

	var names []string
	for _, tl := range fm.call(0).Tools {
		names = append(names, tl.GetName())
	}
	assert.Contains(t, names, "echo", "static toolsets still bind")
	assert.Contains(t, names, "remote_echo")

	require.Len(t, frames, 2)
	tc := frames[0].ToolCalls.Data[0]
	assert.Equal(t, "remote_echo", tc.Name)
	assert.True(t, *tc.Success)
	assert.Equal(t, `remote:{"text":"hi"}`, tc.Response)
}
