package enso

import (
	"context"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/crestalnetwork/intentkit/server/tool"
	"github.com/crestalnetwork/intentkit/server/tool/tooltest"
	"github.com/crestalnetwork/intentkit/server/toolsets/internal/chaintest"
	"github.com/crestalnetwork/intentkit/server/toolsets/internal/lending/lendingtest"
	"github.com/crestalnetwork/intentkit/server/wallets"
)

const (
	usdc         = "0x833589fcd6edb6e08f4c7c32d4f71b54bda02913"
	aUSDC        = "0x4e65fe4dba92790696d040ac24aa414708f5c0ab"
	networksJSON = `[{"id":8453,"name":"Base","isConnected":true},{"id":1337,"name":"Sim","isConnected":true}]`
)

var spender = common.HexToAddress("0x80EbA3855878739F4710233A8a19d89Bdd2ffB8E")

// reset clears the process-wide caches between tests.
func reset() {
	networkList.list = nil
	yieldCache.byChain = nil
	tokenDecimals.m = nil
}

// setup points the API at a stub and returns an env with the API key set;
// env is fresh when nil.
func setup(t *testing.T, env *tool.Env, h http.HandlerFunc) *tool.Env {
	t.Helper()
	reset()
	t.Cleanup(reset)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "Bearer k", r.Header.Get("Authorization"))
		h(w, r)
	}))
	t.Cleanup(srv.Close)
	old := baseURL
	baseURL = srv.URL
	t.Cleanup(func() { baseURL = old })
	if env == nil {
		env = tooltest.Env(t)
	}
	env.Config.Tools.Enso = "k"
	return env
}

func call(t *testing.T, ctx context.Context, tl *tool.Tool, in any) (string, bool) {
	t.Helper()
	text, isErr, err := tooltest.Call(ctx, tl, in)
	require.NoError(t, err)
	return text, isErr
}

func TestRegistered(t *testing.T) {
	ts, ok := tool.Get("enso")
	require.True(t, ok)
	assert.Equal(t, "Enso Finance", ts.Title)
	assert.Equal(t, []string{"Analytics", "DeFi"}, ts.Tags)
	assert.True(t, ts.Wallet)
	assert.NotEmpty(t, ts.IconData)
	env := tooltest.Env(t)
	assert.False(t, ts.IsAvailable(env))
	env.Config.Tools.Enso = "k"
	assert.True(t, ts.IsAvailable(env))
	signing := map[string]bool{"enso_wallet_approve": true, "enso_route_shortcut": true}
	var names []string
	for _, tl := range ts.Tools {
		names = append(names, tl.Name)
		assert.Equal(t, signing[tl.Name], tl.TeamOnly, tl.Name)
		assert.Equal(t, !signing[tl.Name], tl.Parallel, tl.Name)
	}
	assert.Equal(t, []string{
		"enso_get_networks", "enso_get_tokens", "enso_get_prices", "enso_get_wallet_approvals",
		"enso_get_wallet_balances", "enso_wallet_approve", "enso_route_shortcut", "enso_get_best_yield",
	}, names)
}

func TestGetNetworksCached(t *testing.T) {
	var hits atomic.Int32
	env := setup(t, nil, func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/api/v1/networks", r.URL.Path)
		hits.Add(1)
		_, _ = w.Write([]byte(networksJSON))
	})
	ctx := tooltest.Context(env)
	for range 2 {
		text, isErr := call(t, ctx, getNetworks, map[string]any{})
		require.False(t, isErr, text)
		assert.JSONEq(t, `{"res":`+networksJSON+`}`, text)
	}
	assert.Equal(t, int32(1), hits.Load())
}

func TestGetTokens(t *testing.T) {
	env := setup(t, nil, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		assert.Equal(t, "8453", q.Get("chainId"))
		assert.Equal(t, "aave-v3", q.Get("protocolSlug"))
		assert.Equal(t, "1", q.Get("page"))
		assert.Equal(t, "true", q.Get("includeMetadata"))
		_, _ = w.Write([]byte(`{"data":[
			{"address":"` + aUSDC + `","symbol":"aBasUSDC","decimals":6,"apy":"4.2","type":"defi","logosUri":["x"],
			 "underlyingTokens":[{"address":"` + usdc + `","symbol":"USDC","decimals":6}]},
			{"address":"0x1","symbol":"NOAPY","decimals":18,"apy":0},
			{"address":"0x2","symbol":"NULLAPY","apy":null}],"meta":{"total":3}}`))
	})
	text, isErr := call(t, tooltest.Context(env), getTokens, map[string]any{"protocolSlug": "aave-v3"})
	require.False(t, isErr, text)
	assert.JSONEq(t, `{"res":[{"address":"`+aUSDC+`","symbol":"aBasUSDC","decimals":6,"apy":4.2,"type":"defi",
		"underlyingTokens":[{"address":"`+usdc+`","symbol":"USDC","decimals":6}]}]}`, text)
	// Decimals are remembered for routes (the stub would fail a lookup).
	for _, addr := range []string{usdc, strings.ToUpper(aUSDC)} {
		d, err := decimalsOf(tooltest.Context(env), 8453, addr)
		require.NoError(t, err)
		assert.Equal(t, uint8(6), d)
	}
}

func TestGetPrices(t *testing.T) {
	env := setup(t, nil, func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/api/v1/prices/8453/"+ethAddress, r.URL.Path)
		_, _ = w.Write([]byte(`{"decimals":18,"price":3456.78,"address":"` + ethAddress + `","symbol":"ETH","timestamp":1700000000,"chainId":8453,"confidence":0.9}`))
	})
	ctx := tooltest.Context(env)
	text, isErr := call(t, ctx, getPrices, map[string]any{})
	require.False(t, isErr, text)
	assert.JSONEq(t, `{"decimals":18,"price":3456.78,"address":"`+ethAddress+`","symbol":"ETH","timestamp":1700000000,"chainId":8453}`, text)

	text, isErr = call(t, ctx, getPrices, map[string]any{"address": "../networks"})
	assert.True(t, isErr)
	assert.Contains(t, text, "Invalid address")
}

func TestGetBestYield(t *testing.T) {
	var tokenCalls atomic.Int32
	env := setup(t, nil, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		switch r.URL.Path {
		case "/api/v1/networks":
			_, _ = w.Write([]byte(networksJSON))
		case "/api/v1/protocols":
			assert.Equal(t, "8453", q.Get("chainId"))
			_, _ = w.Write([]byte(`[{"slug":"aave-v3","name":"Aave V3"},{"slug":"morpho","name":"Morpho"},{"slug":"broken","name":"Broken"}]`))
		case "/api/v1/tokens":
			tokenCalls.Add(1)
			switch q.Get("protocolSlug") {
			case "aave-v3":
				_, _ = w.Write([]byte(`{"data":[
					{"name":"Aave USDC","symbol":"aBasUSDC","address":"` + aUSDC + `","primaryAddress":"0xpool","apy":4.2,"tvl":1000000,
					 "underlyingTokens":[{"symbol":"USDC"}]},
					{"name":"Aave WETH","symbol":"aBasWETH","address":"0xa2","apy":2.0,"underlyingTokens":[{"symbol":"WETH"}]}]}`))
			case "morpho":
				_, _ = w.Write([]byte(`{"data":[
					{"name":"Morpho USDC","symbol":"mUSDC","address":"0xm1","apy":7.5,"underlyingTokens":[{"symbol":"usdc"}]},
					{"name":"Plain USDC","symbol":"USDC","address":"0xm2","apy":0.5},
					{"name":"No APY","symbol":"USDC","address":"0xm3"}]}`))
			default:
				http.Error(w, "boom", http.StatusInternalServerError)
			}
		}
	})
	ctx := tooltest.Context(env)
	text, isErr := call(t, ctx, getBestYield, map[string]any{"top_n": 2})
	require.False(t, isErr, text)
	assert.JSONEq(t, `{"token_symbol":"USDC","chain_id":8453,"chain_name":"Base","best_options":[
		{"protocol_name":"Morpho","protocol_slug":"morpho","token_name":"Morpho USDC","token_symbol":"mUSDC","token_address":"0xm1","apy":7.5,"underlying_tokens":["usdc"]},
		{"protocol_name":"Aave V3","protocol_slug":"aave-v3","token_name":"Aave USDC","token_symbol":"aBasUSDC","token_address":"`+aUSDC+`",
		 "primary_address":"0xpool","apy":4.2,"tvl":1000000,"underlying_tokens":["USDC"]}]}`, text)
	assert.Equal(t, int32(3), tokenCalls.Load())

	// A failed protocol makes the result incomplete: it is served for a
	// minute only, then fetched again.
	text, isErr = call(t, ctx, getBestYield, map[string]any{"token_symbol": "weth"})
	require.False(t, isErr, text)
	assert.Contains(t, text, `"token_symbol":"aBasWETH"`)
	assert.Equal(t, int32(3), tokenCalls.Load())
	e := yieldCache.byChain[8453]
	assert.WithinDuration(t, time.Now().Add(retryAfter), e.expiresAt, 5*time.Second)
	e.expiresAt = time.Now()
	_, isErr = call(t, ctx, getBestYield, map[string]any{})
	require.False(t, isErr)
	assert.Equal(t, int32(6), tokenCalls.Load())
}

// simWallet runs the signing wallet of a simulated chain (chain 1337)
// served as base-mainnet, with the onchain seams pointed at it.
func simWallet(t *testing.T, env *tool.Env) (*chaintest.Chain, walletRef) {
	t.Helper()
	c := chaintest.New(t, chaintest.Config{Env: env, NetworkID: "base-mainnet"})
	c.Install(t)
	w := c.Wallet(t)
	return c, walletRef{addr: w.Address(), net: w.Network(), signer: w}
}

func TestBalancesAndApprovals(t *testing.T) {
	var c *chaintest.Chain
	env := setup(t, nil, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		assert.Equal(t, "1337", q.Get("chainId"))
		switch r.URL.Path {
		case "/api/v1/wallet/balances":
			assert.Equal(t, c.Addr.Hex(), q.Get("eoaAddress"))
			assert.Equal(t, "true", q.Get("useEoa"))
			items := make([]string, 25)
			for i := range items {
				items[i] = `{"token":"` + usdc + `","amount":"123456789012345678901234","decimals":6,"price":1.0,"name":"USD Coin"}`
			}
			_, _ = w.Write([]byte("[" + strings.Join(items, ",") + "]"))
		case "/api/v1/wallet/approvals":
			assert.Equal(t, c.Addr.Hex(), q.Get("fromAddress"))
			assert.Equal(t, "router", q.Get("routingStrategy"))
			_, _ = w.Write([]byte(`[{"token":"` + usdc + `","allowance":"1000","spender":"` + spender.Hex() + `"}]`))
		}
	})
	c, _ = simWallet(t, env)
	ctx := c.Context()

	text, isErr := call(t, ctx, getWalletBalances, map[string]any{"wallet_address": c.Addr.Hex()})
	require.False(t, isErr, text)
	var out struct {
		Res []map[string]any `json:"res"`
	}
	require.NoError(t, json.Unmarshal([]byte(text), &out))
	assert.Len(t, out.Res, maxBalances)
	assert.Contains(t, text, `"amount":"123456789012345678901234"`, "large amounts pass through exactly")
	assert.NotContains(t, text, "USD Coin")

	text, isErr = call(t, ctx, getWalletApprovals, map[string]any{"wallet_address": c.Addr.Hex(), "routingStrategy": "router"})
	require.False(t, isErr, text)
	assert.JSONEq(t, `{"res":[{"token":"`+usdc+`","allowance":"1000","spender":"`+spender.Hex()+`"}]}`, text)

	text, isErr = call(t, ctx, getWalletApprovals, map[string]any{"wallet_address": c.Addr.Hex(), "routingStrategy": "teleport"})
	assert.True(t, isErr)
	assert.Contains(t, text, "routingStrategy must be one of ensowallet, router, delegate")

	text, isErr = call(t, ctx, getWalletBalances, map[string]any{"wallet_address": "0x000000000000000000000000000000000000bEEF"})
	assert.True(t, isErr)
	assert.Contains(t, text, "is not one of this team's wallets")
}

func TestApproveBuildsTheApproval(t *testing.T) {
	token := common.HexToAddress("0x0000000000000000000000000000000000000a0b")
	env := setup(t, nil, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		assert.Equal(t, "/api/v1/wallet/approve", r.URL.Path)
		assert.Equal(t, "1000000000000000000000", q.Get("amount"))
		assert.Equal(t, strings.ToLower(token.Hex()), q.Get("tokenAddress"))
		// The API's tx is ignored: only its spender is used.
		_, _ = w.Write([]byte(`{"gas":"50000","token":"` + strings.ToLower(token.Hex()) + `","amount":"1000000000000000000000",
			"spender":"` + spender.Hex() + `","tx":{"to":"0x000000000000000000000000000000000000dEaD","data":"0xdeadbeef"}}`))
	})
	c, ref := simWallet(t, env)
	ctx := c.Context()
	var in approveInput
	require.NoError(t, json.Unmarshal([]byte(`{"tokenAddress":"`+token.Hex()+`","amount":"1e21"}`), &in))
	res, err := approve(ctx, ref, in)
	require.NoError(t, err)
	amount := new(big.Int).Exp(big.NewInt(10), big.NewInt(21), nil)
	assert.Equal(t, []string{lendingtest.Packed(token, wallets.ERC20ABI, "approve", spender, amount)}, lendingtest.Calls(t, c))
	assert.JSONEq(t, `{"gas":"50000","token":"`+strings.ToLower(token.Hex())+`","amount":"1000000000000000000000",
		"spender":"`+spender.Hex()+`","txHash":"`+lendingtest.LastTx(t, c).Hex()+`"}`, res.Text)

	_, err = approve(ctx, ref, approveInput{TokenAddress: token.Hex(), Amount: "1", ChainID: 8453})
	assert.EqualError(t, err, "chainId 8453 does not match the wallet's network base-mainnet (chain 1337)")
	_, err = approve(ctx, ref, approveInput{TokenAddress: token.Hex()})
	assert.EqualError(t, err, "amount is required")

	text, isErr := call(t, c.GuestContext(), walletApprove,
		map[string]any{"wallet_address": c.Addr.Hex(), "tokenAddress": usdc, "amount": 1})
	assert.True(t, isErr)
	assert.Contains(t, text, "Signing is not allowed")
}

func TestRoute(t *testing.T) {
	to := common.HexToAddress("0x000000000000000000000000000000000000bEEF")
	var (
		c              *chaintest.Chain
		decimalLookups atomic.Int32
	)
	env := setup(t, nil, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		switch r.URL.Path {
		case "/api/v1/networks":
			_, _ = w.Write([]byte(networksJSON))
		case "/api/v1/tokens":
			decimalLookups.Add(1)
			assert.Equal(t, aUSDC, q.Get("address"))
			_, _ = w.Write([]byte(`{"data":[{"address":"` + aUSDC + `","decimals":6}]}`))
		case "/api/v1/shortcuts/route":
			assert.Equal(t, "1337", q.Get("chainId"))
			assert.Equal(t, c.Addr.Hex(), q.Get("fromAddress"))
			assert.Equal(t, []string{"20000000000000000000"}, q["amountIn"])
			assert.Equal(t, []string{ethAddress}, q["tokenIn"])
			assert.Equal(t, []string{aUSDC}, q["tokenOut"])
			assert.Empty(t, q.Get("broadcast_requested"))
			_, _ = w.Write([]byte(`{"amountOut":"1234567","priceImpact":12,"gas":"300000",
				"tx":{"to":"` + to.Hex() + `","data":"0x1234","value":"5","from":"` + c.Addr.Hex() + `"}}`))
		}
	})
	c, _ = simWallet(t, env)
	in := map[string]any{"wallet_address": c.Addr.Hex(), "amountIn": []string{"20000000000000000000"},
		"tokenIn": []string{ethAddress}, "tokenOut": []string{aUSDC}}

	text, isErr := call(t, c.Context(), routeShortcut, in)
	require.False(t, isErr, text)
	assert.JSONEq(t, `{"network":"Sim","amountOut":"1.234567","priceImpact":12}`, text)
	assert.Empty(t, lendingtest.Calls(t, c), "quotes never send")

	text, isErr = call(t, c.GuestContext(), routeShortcut, map[string]any{"wallet_address": c.Addr.Hex(),
		"amountIn": []string{"1"}, "tokenIn": []string{usdc}, "tokenOut": []string{aUSDC}, "broadcast_requested": true})
	assert.True(t, isErr)
	assert.Contains(t, text, "Signing is not allowed")

	in["broadcast_requested"] = true
	text, isErr = call(t, c.Context(), routeShortcut, in)
	require.False(t, isErr, text)
	tx, _, err := c.Client.TransactionByHash(context.Background(), lendingtest.LastTx(t, c))
	require.NoError(t, err)
	assert.Equal(t, []string{lendingtest.Call(to, []byte{0x12, 0x34})}, lendingtest.Calls(t, c))
	assert.Equal(t, big.NewInt(5), tx.Value())
	assert.JSONEq(t, `{"network":"Sim","amountOut":"1.234567","priceImpact":12,"txHash":"`+tx.Hash().Hex()+`"}`, text)
	assert.Equal(t, int32(1), decimalLookups.Load(), "decimals are cached")

	in["tokenOut"] = []string{}
	text, isErr = call(t, c.Context(), routeShortcut, in)
	assert.True(t, isErr)
	assert.Contains(t, text, "amountIn, tokenIn and tokenOut must not be empty")
	in["tokenOut"], in["chainId"] = []string{aUSDC}, 1
	text, isErr = call(t, c.Context(), routeShortcut, in)
	assert.True(t, isErr)
	assert.Contains(t, text, "does not match the wallet's network")
	in["broadcast_requested"], in["chainId"] = false, 999
	text, isErr = call(t, c.Context(), routeShortcut, in)
	assert.True(t, isErr)
	assert.Contains(t, text, "network name not found for chainId: 999")
}

func TestWeiAmount(t *testing.T) {
	for raw, want := range map[string]string{
		`"1000"`: "1000", `1000`: "1000", `1e21`: "1000000000000000000000", `"0x10"`: "16",
		`"123456789012345678901234567890"`: "123456789012345678901234567890",
	} {
		var a weiAmount
		require.NoError(t, json.Unmarshal([]byte(raw), &a), raw)
		assert.Equal(t, want, a.value().String(), raw)
	}
	for _, raw := range []string{`"-1"`, `1.5`, `"abc"`, `true`} {
		var a weiAmount
		assert.Error(t, json.Unmarshal([]byte(raw), &a), raw)
	}
	assert.Equal(t, `"1.5"`, string(scaleAmount([]byte(`"1500000"`), 6)))
	assert.Equal(t, `"0.000001"`, string(scaleAmount([]byte(`1`), 6)))
	assert.Equal(t, `{"a":"1"}`, string(scaleAmount([]byte(`{"a":"1"}`), 6)))
}
