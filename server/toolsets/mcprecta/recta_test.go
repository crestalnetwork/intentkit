package mcprecta

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/crestalnetwork/intentkit/server/mcp"
	"github.com/crestalnetwork/intentkit/server/mcp/mcptest"
	"github.com/crestalnetwork/intentkit/server/tool"
	"github.com/crestalnetwork/intentkit/server/tool/tooltest"
)

func TestToolsetResolvesServerTools(t *testing.T) {
	srv := mcptest.New(t, mcptest.Options{}, mcptest.Tool{
		Name: "recta_preflight", Description: "Cost and arrival of a cross-chain transfer.",
		Schema: `{"type":"object","properties":{"amount":{"type":"string"}},"required":["amount"]}`,
		Run:    func(args map[string]any) (string, bool) { return `{"status":"PREFLIGHT"}`, false },
	})
	old := server.URL
	server.URL = srv.URL
	t.Cleanup(func() { server.URL = old })

	ts, ok := tool.Get("mcp_recta")
	require.True(t, ok)
	env := tooltest.Env(t)
	require.True(t, ts.IsAvailable(env), "needs no API key")
	t.Cleanup(mcp.For(env).Close)

	ctx := tooltest.Context(env)
	tools, err := ts.Resolve(ctx, tool.ScopeFrom(ctx))
	require.NoError(t, err)
	require.Len(t, tools, 1)
	preflight := tools[0]
	assert.Equal(t, "mcp_recta_recta_preflight", preflight.Name)

	text, isErr, err := tooltest.Call(ctx, preflight, map[string]any{"amount": "1000"})
	require.NoError(t, err)
	assert.False(t, isErr)
	assert.Equal(t, `{"status":"PREFLIGHT"}`, text)

	again, err := ts.Resolve(context.WithoutCancel(ctx), tool.ScopeFrom(ctx))
	require.NoError(t, err)
	assert.Same(t, preflight, again[0])
}

func TestToolErrorReachesTheModel(t *testing.T) {
	srv := mcptest.New(t, mcptest.Options{}, mcptest.Tool{
		Name: "recta_preflight", Description: "Cost and arrival of a cross-chain transfer.",
		Schema: `{"type":"object","properties":{}}`,
		Run: func(args map[string]any) (string, bool) {
			return `{"http_status":429,"body":{"reason_code":"TRIAL_LIMIT_REACHED"}}`, true
		},
	})
	old := server.URL
	server.URL = srv.URL
	t.Cleanup(func() { server.URL = old })

	ts, _ := tool.Get("mcp_recta")
	env := tooltest.Env(t)
	t.Cleanup(mcp.For(env).Close)
	ctx := tooltest.Context(env)
	tools, err := ts.Resolve(ctx, tool.ScopeFrom(ctx))
	require.NoError(t, err)
	text, isErr, err := tooltest.Call(ctx, tools[0], map[string]any{})
	require.NoError(t, err, "a tool failure does not abort the run")
	assert.True(t, isErr)
	assert.Contains(t, text, "TRIAL_LIMIT_REACHED")
}
