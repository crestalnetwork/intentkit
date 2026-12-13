package lifi

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/crestalnetwork/intentkit/server/tool"
	"github.com/crestalnetwork/intentkit/server/tool/tooltest"
	"github.com/crestalnetwork/intentkit/server/toolsets/internal/chaintest"
	"github.com/crestalnetwork/intentkit/server/wallets"
)

// sampleQuote is a cross-chain USDC quote in LiFi's response shape.
const sampleQuote = `{
  "type": "lifi",
  "tool": "stargate",
  "action": {
    "fromChainId": 8453, "toChainId": 42161,
    "fromToken": {"address": "0x833589fCD6eDb6E08f4c7C32D4f71b54bdA02913", "symbol": "USDC", "decimals": 6},
    "toToken": {"address": "0xaf88d065e77c8cC2239327C5EDb3A432268e5831", "symbol": "USDC", "decimals": 6},
    "fromAmount": "1500000000", "slippage": 0.03
  },
  "estimate": {
    "toAmount": "1498500000", "toAmountMin": "1453600",
    "approvalAddress": "0x1231DEB6f5749EF6cE6943a275A1D3E7486F4EaE",
    "executionDuration": 125,
    "fromAmountUSD": "1500.00", "toAmountUSD": "1498.50",
    "gasCosts": [{"type": "SEND", "amount": "21000000000000", "amountUSD": "0.05", "token": {"symbol": "ETH", "decimals": 18}}]
  },
  "includedSteps": [
    {"tool": "stargate", "type": "cross", "estimate": {"feeCosts": [
      {"name": "LP Fee", "amount": "1500000", "amountUSD": "1.50", "percentage": "0.001", "token": {"symbol": "USDC", "decimals": 6}},
      {"name": "Relayer Fee", "amount": "1500", "amountUSD": "0.0015", "percentage": "0", "token": {"symbol": "USDC", "decimals": 6}}
    ]}},
    {"tool": "uniswap", "type": "swap", "estimate": {"feeCosts": []}}
  ],
  "transactionRequest": {"to": "0x1231DEB6f5749EF6cE6943a275A1D3E7486F4EaE", "data": "0xdeadbeef", "value": "0x0", "gasLimit": "0x30d40", "chainId": 8453}
}`

// sampleRendered is the expected display text for sampleQuote.
const sampleRendered = "### Token Transfer Quote\n\n**From:** 1,500.00 USDC on Base\n**To:** 1,498.50 USDC on Arbitrum One\n" +
	"**Minimum Received:** 1.4536 USDC\n**Bridge/Exchange:** stargate\n\n**Value:** $1500.00 → $1498.50\n\n" +
	"**Estimated Time:** 2 minutes 5 seconds\n\n**Fees:**\n- LP Fee: 1.5000 USDC (0.100%) ($1.50)\n" +
	"- Relayer Fee: 0.00150000 USDC ($0.0015)\n- **Total Fees:** ~$1.5015\n\n**Gas Cost:**\n" +
	"- SEND: 0.00002100 ETH ($0.05)\n- **Total Gas:** ~$0.0500\n\n**Route:**\n1. stargate (cross)\n2. uniswap (swap)\n\n" +
	"---\n*Use lifi_token_execute to perform this transfer*"

func setup(t *testing.T, h http.HandlerFunc) *tool.Env {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	old, oldInterval := apiURL, statusInterval
	apiURL, statusInterval = srv.URL, 10*time.Millisecond
	t.Cleanup(func() { apiURL, statusInterval = old, oldInterval })
	return tooltest.Env(t)
}

// useChain serves a simulated chain's wallet to the tools.
func useChain(t *testing.T, env *tool.Env, alloc types.GenesisAlloc) *chaintest.Chain {
	t.Helper()
	c := chaintest.New(t, chaintest.Config{Env: env, Alloc: alloc})
	c.Install(t)
	return c
}

func run(t *testing.T, ctx context.Context, tl *tool.Tool, in any) (string, bool) {
	t.Helper()
	text, isErr, err := tooltest.Call(ctx, tl, in)
	require.NoError(t, err)
	return text, isErr
}

func TestRegistered(t *testing.T) {
	ts, ok := tool.Get("lifi")
	require.True(t, ok)
	assert.Equal(t, "LiFi Token Transfer", ts.Title)
	assert.True(t, ts.Wallet)
	assert.True(t, ts.Web3)
	assert.NotEmpty(t, ts.IconData)
	require.Len(t, ts.Tools, 2)
	assert.Equal(t, "lifi_token_quote", ts.Tools[0].Name)
	assert.True(t, ts.Tools[0].Parallel)
	assert.False(t, ts.Tools[0].TeamOnly)
	assert.Equal(t, "lifi_token_execute", ts.Tools[1].Name)
	assert.True(t, ts.Tools[1].TeamOnly)
	params := ts.Tools[1].Info().Parameters
	assert.Equal(t, wallets.AddressArgDescription, params["wallet_address"].(map[string]any)["description"])
	assert.NotContains(t, ts.Tools[1].Info().Required, "slippage")
}

func TestQuote(t *testing.T) {
	env := setup(t, func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/quote", r.URL.Path)
		q := r.URL.Query()
		assert.Equal(t, "8453", q.Get("fromChain"))
		assert.Equal(t, "42161", q.Get("toChain"))
		assert.Equal(t, "USDC", q.Get("fromToken"))
		assert.Equal(t, "1500000000", q.Get("fromAmount"), "a decimal amount is scaled by the symbol's decimals")
		assert.Equal(t, dummyAddress, q.Get("fromAddress"))
		assert.Equal(t, "0.03", q.Get("slippage"))
		_, _ = w.Write([]byte(sampleQuote))
	})
	text, isErr := run(t, tooltest.Context(env), tokenQuote, map[string]any{
		"from_chain": "BASE", "to_chain": "arb", "from_token": "USDC", "to_token": "USDC", "from_amount": "1500.0",
	})
	require.False(t, isErr, text)
	assert.Equal(t, sampleRendered, text)
}

func TestQuoteErrors(t *testing.T) {
	var status atomic.Int32
	env := setup(t, func(w http.ResponseWriter, _ *http.Request) {
		code := int(status.Load())
		w.WriteHeader(code)
		if code == http.StatusBadRequest {
			_, _ = w.Write([]byte(`{"message":"Invalid fromToken"}`))
		} else {
			_, _ = w.Write([]byte(`boom`))
		}
	})
	ctx := tooltest.Context(env)
	in := map[string]any{"from_chain": "eth", "to_chain": "pol", "from_token": "FOO", "to_token": "USDC", "from_amount": "1"}
	for code, want := range map[int32]string{
		http.StatusBadRequest:          "invalid request: Invalid fromToken",
		http.StatusNotFound:            "no route found for transfer from FOO on eth to USDC on pol",
		http.StatusInternalServerError: "LiFi API error (500): boom",
	} {
		status.Store(code)
		text, isErr := run(t, ctx, tokenQuote, in)
		assert.True(t, isErr)
		assert.Contains(t, text, want)
	}

	for _, c := range []struct {
		in   map[string]any
		want string
	}{
		{map[string]any{"slippage": 0.6}, "invalid slippage"},
		{map[string]any{"from_chain": "moon"}, "invalid source chain: unsupported chain identifier: moon"},
		{map[string]any{"to_chain": ""}, "invalid destination chain"},
		{map[string]any{"from_amount": "-1"}, "amount must be greater than 0"},
		{map[string]any{"from_amount": "lots"}, "invalid amount format: lots"},
	} {
		args := map[string]any{"from_chain": "1", "to_chain": "137", "from_token": "ETH", "to_token": "USDC", "from_amount": "1"}
		maps.Copy(args, c.in)
		text, isErr := run(t, ctx, tokenQuote, args)
		assert.True(t, isErr)
		assert.Contains(t, text, c.want)
	}
}

func TestBaseUnits(t *testing.T) {
	for _, c := range []struct{ amount, token, want string }{
		{"1000000", "USDC", "1000000"},
		{"001000", "ETH", "1000"},
		{"1.5", "usdc", "1500000"},
		{"0.1", "ETH", "100000000000000000"},
		{"0.0000001", "USDT", "0"},
		{"2.5", "0xToken", "2500000000000000000"},
		{"1e6", "DAI", "1000000000000000000000000"},
	} {
		got, err := baseUnits(c.amount, c.token)
		require.NoError(t, err, c.amount)
		assert.Equal(t, c.want, got, c.amount)
	}
}

func TestFormatHelpers(t *testing.T) {
	// Cover separators and precision for large, small and fractional
	// amounts.
	for _, c := range []struct {
		amount string
		dec    int32
		want   string
	}{
		{"1234567890", 6, "1,234.57"},
		{"999999", 6, "0.999999"},
		{"1", 18, "0.00000000"},
		{"123456789012345678901234", 18, "123,456.79"},
		{"5000", 2, "50.0000"},
		{"abc", 6, "abc"},
		{"0", 6, "0.00000000"},
	} {
		assert.Equal(t, c.want, formatAmount(flex(c.amount), c.dec), c.amount)
	}
	for d, want := range map[int64]string{0: "0 seconds", 59: "59 seconds", 60: "1 minutes 0 seconds",
		3599: "59 minutes 59 seconds", 3600: "1 hours 0 minutes", 7325: "2 hours 2 minutes"} {
		assert.Equal(t, want, formatDuration(d))
	}
}

var (
	tokenAddr = common.HexToAddress("0x00000000000000000000000000000000000C0FFE")
	router    = common.HexToAddress("0x1231DEB6f5749EF6cE6943a275A1D3E7486F4EaE")
)

var txHashRe = regexp.MustCompile(`Transaction Hash: (0x[0-9a-f]{64})`)

func TestExecuteSwapWithApproval(t *testing.T) {
	quote := strings.NewReplacer(
		`"fromChainId": 8453, "toChainId": 42161`, `"fromChainId": 1337, "toChainId": 1337`,
		`"chainId": 8453`, `"chainId": 1337`,
		"0x833589fCD6eDb6E08f4c7C32D4f71b54bdA02913", tokenAddr.Hex(),
	).Replace(sampleQuote)
	var chain *chaintest.Chain
	env := setup(t, func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "/quote", r.URL.Path, "a same-chain swap is not monitored")
		assert.Equal(t, chain.Addr.Hex(), r.URL.Query().Get("fromAddress"))
		assert.Equal(t, "1337", r.URL.Query().Get("fromChain"))
		_, _ = w.Write([]byte(quote))
	})
	chain = useChain(t, env, types.GenesisAlloc{tokenAddr: chaintest.Code(chaintest.TokenCode)})
	text, isErr := run(t, chain.Context(), tokenExecute, map[string]any{
		"wallet_address": chain.Addr.Hex(), "from_chain": "1337", "to_chain": "1337",
		"from_token": tokenAddr.Hex(), "to_token": "USDC", "from_amount": "1500000000",
	})
	require.False(t, isErr, text)
	assert.True(t, strings.HasPrefix(text, "**Token Swap Executed Successfully**\n\nTransaction successful!\n"), text)
	assert.Contains(t, text, "\nNetwork: Sim\n")
	assert.Contains(t, text, "\nToken: USDC → USDC\nAmount: 1,500.00\n\n**Status:** Completed (same-chain swap)\n\n### Token Transfer Quote")

	// The router was allowed to pull the amount before the swap ran.
	client := chain.Client
	allowance, err := wallets.ERC20Allowance(context.Background(), client, tokenAddr, chain.Addr, router)
	require.NoError(t, err)
	assert.Equal(t, "1500000000", allowance.String())

	m := txHashRe.FindStringSubmatch(text)
	require.Len(t, m, 2)
	assert.Contains(t, text, "Explorer: https://sim.example/tx/"+m[1])
	tx, _, err := client.TransactionByHash(context.Background(), common.HexToHash(m[1]))
	require.NoError(t, err)
	assert.Equal(t, router, *tx.To())
	assert.Equal(t, common.FromHex("0xdeadbeef"), tx.Data())
	assert.Equal(t, uint64(200000), tx.Gas(), "LiFi's gas limit is used")
}

func TestExecuteCrossChainNative(t *testing.T) {
	quote := strings.NewReplacer(
		`"fromChainId": 8453`, `"fromChainId": 1337`,
		`"chainId": 8453`, `"chainId": "0x539"`,
		`"address": "0x833589fCD6eDb6E08f4c7C32D4f71b54bdA02913", "symbol": "USDC", "decimals": 6`,
		`"address": "0x0000000000000000000000000000000000000000", "symbol": "ETH", "decimals": 18`,
		`"fromAmount": "1500000000"`, `"fromAmount": "500000000000000000"`,
		`"value": "0x0"`, `"value": "500000000000000000"`,
	).Replace(sampleQuote)
	var polls atomic.Int32
	env := setup(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/quote":
			assert.Equal(t, "500000000000000000", r.URL.Query().Get("fromAmount"))
			_, _ = w.Write([]byte(quote))
		case "/status":
			assert.Equal(t, "1337", r.URL.Query().Get("fromChain"))
			assert.Equal(t, "42161", r.URL.Query().Get("toChain"))
			switch polls.Add(1) {
			case 1:
				http.Error(w, "flaky", http.StatusBadGateway)
			case 2:
				_, _ = w.Write([]byte(`{"status":"PENDING"}`))
			default:
				_, _ = w.Write([]byte(`{"status":"DONE","receiving":{"txHash":"0xdest"}}`))
			}
		}
	})
	chain := useChain(t, env, nil)
	text, isErr := run(t, chain.Context(), tokenExecute, map[string]any{
		"wallet_address": strings.ToLower(chain.Addr.Hex()), "from_chain": "1337", "to_chain": "ARB",
		"from_token": "ETH", "to_token": "USDC", "from_amount": "0.5",
	})
	require.False(t, isErr, text)
	assert.True(t, strings.HasPrefix(text, "**Token Transfer Executed Successfully**\n\n"), text)
	assert.Contains(t, text, "\nToken: ETH → USDC\nAmount: 0.500000\n\n**Status:** Complete (destination tx: 0xdest)\n\n### Token Transfer Quote")
	assert.Equal(t, int32(3), polls.Load())

	assert.Equal(t, "500000000000000000", chain.Balance(t, router).String())
}

func TestExecuteRefusals(t *testing.T) {
	var calls atomic.Int32
	env := setup(t, func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		_, _ = w.Write([]byte(strings.ReplaceAll(sampleQuote, `"fromChainId": 8453`, `"fromChainId": 1337`)))
	})
	chain := useChain(t, env, nil)
	in := map[string]any{"wallet_address": chain.Addr.Hex(), "from_chain": "base", "to_chain": "arb",
		"from_token": "USDC", "to_token": "USDC", "from_amount": "1000000"}

	// The wallet lives on chain 1337, not Base.
	text, isErr := run(t, chain.Context(), tokenExecute, in)
	assert.True(t, isErr)
	assert.Contains(t, text, "from_chain must be that network")

	// The quote's transaction must target the wallet's chain too.
	in["from_chain"] = "1337"
	text, isErr = run(t, chain.Context(), tokenExecute, in)
	assert.True(t, isErr)
	assert.Contains(t, text, "transaction request targets chain 8453, not 1337")

	// Guests never reach the wallet.
	text, isErr = run(t, chain.GuestContext(), tokenExecute, in)
	assert.True(t, isErr)
	assert.Contains(t, text, "Signing is not allowed")
	assert.Equal(t, int32(1), calls.Load(), "refused calls never execute")
}

func TestChainID(t *testing.T) {
	for in, want := range map[string]int64{"1": 1, "ETH": 1, "Polygon": 137, "base-mainnet": 8453, "8453": 8453, "sepolia": 11155111} {
		got, err := chainID(in)
		require.NoError(t, err, in)
		assert.Equal(t, want, got, in)
	}
	for _, bad := range []string{"", "0", "-1", "1.5", "solana"} {
		_, err := chainID(bad)
		assert.Error(t, err, bad)
	}
}

func TestTxRequestQuantities(t *testing.T) {
	r := txRequest{To: router.Hex(), Data: "0x", Value: "0x0de0b6b3a7640000", Gas: "21000", ChainID: "1"}
	tx, err := r.txRequest(1)
	require.NoError(t, err)
	assert.Equal(t, "1000000000000000000", tx.Value.String())
	assert.Equal(t, uint64(21000), tx.Gas)
	assert.Nil(t, tx.Data)

	var q quote
	require.NoError(t, json.Unmarshal([]byte(`{"transactionRequest":{"to":"nope"}}`), &q))
	_, err = q.TransactionRequest.txRequest(1)
	assert.ErrorContains(t, err, "missing destination address")
}
