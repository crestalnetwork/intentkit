package mcpcoingecko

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
	srv := mcptest.New(t, mcptest.Options{SSE: true}, mcptest.Tool{
		Name: "get_simple_price", Description: "Price of coins.",
		Schema: `{"type":"object","properties":{"ids":{"type":"string"}},"required":["ids"]}`,
		Run:    func(args map[string]any) (string, bool) { return `{"bitcoin":{"usd":1}}`, false },
	})
	old := server.URL
	server.URL = srv.URL
	t.Cleanup(func() { server.URL = old })

	ts, ok := tool.Get("mcp_coingecko")
	require.True(t, ok)
	env := tooltest.Env(t)
	assert.False(t, ts.IsAvailable(env), "needs COINGECKO_API_KEY")
	env.Config.Tools.CoinGecko = "cg-key"
	require.True(t, ts.IsAvailable(env))
	t.Cleanup(mcp.For(env).Close)

	ctx := tooltest.Context(env)
	tools, err := ts.Resolve(ctx, tool.ScopeFrom(ctx))
	require.NoError(t, err)
	require.Len(t, tools, 1)
	price := tools[0]
	assert.Equal(t, "mcp_coingecko_get_simple_price", price.Name)
	assert.True(t, price.Parallel)

	text, isErr, err := tooltest.Call(ctx, price, map[string]any{"ids": "bitcoin"})
	require.NoError(t, err)
	assert.False(t, isErr)
	assert.Equal(t, `{"bitcoin":{"usd":1}}`, text)
	assert.Equal(t, map[string]any{"ids": "bitcoin"}, srv.Calls()[0].Args)
	for _, h := range srv.Headers() {
		assert.Equal(t, "cg-key", h.Get("x-cg-demo-api-key"))
	}

	// The list is cached: resolving again needs no server round trip.
	n := len(srv.Headers())
	again, err := ts.Resolve(context.WithoutCancel(ctx), tool.ScopeFrom(ctx))
	require.NoError(t, err)
	assert.Same(t, price, again[0])
	assert.Len(t, srv.Headers(), n)
}

func TestLegacyToolNameMapsToToolset(t *testing.T) {
	// Older agents may have only the MCP server name in their selection.
	assert.Equal(t, []string{"mcp_coingecko"}, tool.FromToolNames([]string{"mcp_coingecko", "unknown"}))
}
