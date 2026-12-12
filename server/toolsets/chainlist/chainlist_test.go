package chainlist

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/crestalnetwork/intentkit/server/tool"
	"github.com/crestalnetwork/intentkit/server/tool/tooltest"
)

const fixture = `[
 {"name":"Ethereum Mainnet","chain":"ETH","chainId":1,"networkId":1,"shortName":"eth",
  "rpc":[{"url":"https://a.example","tracking":"none"},"https://b.example",{"url":"https://c.example","tracking":"yes"}],
  "explorers":[{"name":"etherscan","url":"https://etherscan.io"}]},
 {"name":"Base","chain":"ETH","chainId":8453,"networkId":8453,"shortName":"base","rpc":["https://base.example"]}
]`

func setup(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(fixture))
	}))
	t.Cleanup(srv.Close)
	old := rpcsURL
	rpcsURL = srv.URL
	registry = &chainRegistry{}
	t.Cleanup(func() { rpcsURL = old; registry = &chainRegistry{} })
}

func TestRegistered(t *testing.T) {
	ts, ok := tool.Get("chainlist")
	require.True(t, ok)
	assert.Equal(t, "chain_lookup", ts.Tools[0].Name)
	assert.NotEmpty(t, ts.IconData)
	info := ts.Tools[0].Info()
	assert.Contains(t, info.Required, tool.DisplayMessageArg)
	assert.NotContains(t, info.Required, "search_term")
}

func TestLookupByID(t *testing.T) {
	setup(t)
	ctx := tooltest.Context(tooltest.Env(t))
	text, isErr, err := tooltest.Call(ctx, chainLookup, map[string]any{"chain_id": 8453, "display_message": "x"})
	require.NoError(t, err)
	require.False(t, isErr, text)
	var out map[string]any
	require.NoError(t, json.Unmarshal([]byte(text), &out))
	assert.Equal(t, true, out["found"])
	assert.EqualValues(t, 1, out["count"])
}

func TestLookupNoTracking(t *testing.T) {
	setup(t)
	ctx := tooltest.Context(tooltest.Env(t))
	text, _, err := tooltest.Call(ctx, chainLookup, map[string]any{"search_term": "eth", "no_tracking": true})
	require.NoError(t, err)
	var out struct {
		Chains []struct {
			RPC []map[string]string `json:"rpc"`
		} `json:"chains"`
	}
	require.NoError(t, json.Unmarshal([]byte(text), &out))
	require.Len(t, out.Chains, 1, "Base has no no-tracking RPC")
	assert.Equal(t, []map[string]string{{"url": "https://a.example", "tracking": "none"}}, out.Chains[0].RPC)
}

func TestLookupRequiresInput(t *testing.T) {
	ctx := tooltest.Context(tooltest.Env(t))
	text, _, err := tooltest.Call(ctx, chainLookup, map[string]any{})
	require.NoError(t, err)
	assert.Contains(t, text, "Please provide")
}
