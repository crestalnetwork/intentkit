package moralis

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/crestalnetwork/intentkit/server/tool"
	"github.com/crestalnetwork/intentkit/server/tool/tooltest"
	"github.com/crestalnetwork/intentkit/server/toolsets/internal/moralisapi"
)

const (
	evmAddr = "0x1111111111111111111111111111111111111111"
	solAddr = "7xKXtg2CW87d97TXJSDpbD5jBkheTqA83TZRuJosgAsU"
	mintA   = "MintAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
	mintB   = "MintBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB"
)

// fake serves Moralis routes keyed by "path" or "path?chain=x"; unknown
// routes answer 404 and a body "!NNN" answers status NNN. EVM paths are
// prefixed /evm, Solana ones /sol. POST .../prices answers from prices,
// or fails when prices is nil. Tests swap the package's base URLs, so they
// must not run in parallel.
type fake struct {
	mu     sync.Mutex
	calls  []string
	priced []string
	prices map[string]float64
	routes map[string]string
}

func setup(t *testing.T, routes map[string]string, prices map[string]float64) (context.Context, *fake) {
	f := &fake{routes: routes, prices: prices}
	srv := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(srv.Close)
	oldEVM, oldSol := moralisapi.BaseURL, moralisapi.SolanaURL
	moralisapi.BaseURL, moralisapi.SolanaURL = srv.URL+"/evm", srv.URL+"/sol"
	t.Cleanup(func() { moralisapi.BaseURL, moralisapi.SolanaURL = oldEVM, oldSol })
	env := tooltest.Env(t)
	env.Config.Tools.Moralis = "key1"
	return tooltest.Context(env), f
}

func (f *fake) serve(w http.ResponseWriter, r *http.Request) {
	key := r.URL.Path
	if c := r.URL.Query().Get("chain"); c != "" {
		key += "?chain=" + c
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, key)
	if r.Header.Get("X-API-Key") != "key1" {
		http.Error(w, `{"message":"bad key"}`, http.StatusUnauthorized)
		return
	}
	if r.Method == http.MethodPost && strings.HasSuffix(key, "/prices") {
		if f.prices == nil {
			http.Error(w, `{"message":"down"}`, http.StatusInternalServerError)
			return
		}
		var req struct {
			Addresses []string `json:"addresses"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		f.priced = append(f.priced, req.Addresses...)
		var out []map[string]any
		for _, a := range req.Addresses {
			if p, ok := f.prices[a]; ok {
				out = append(out, map[string]any{"tokenAddress": a, "usdPrice": p})
			}
		}
		_ = json.NewEncoder(w).Encode(out)
		return
	}
	body, ok := f.routes[key]
	switch {
	case !ok:
		http.Error(w, `{"message":"not found"}`, http.StatusNotFound)
	case strings.HasPrefix(body, "!"):
		status, _ := strconv.Atoi(body[1:])
		http.Error(w, `{"message":"failed"}`, status)
	default:
		_, _ = w.Write([]byte(body))
	}
}

func (f *fake) called(prefix string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, c := range f.calls {
		if strings.HasPrefix(c, prefix) {
			out = append(out, c)
		}
	}
	return out
}

func call(t *testing.T, ctx context.Context, tl *tool.Tool, input map[string]any, out any) {
	t.Helper()
	text, isErr, err := tooltest.Call(ctx, tl, input)
	require.NoError(t, err)
	require.False(t, isErr, text)
	require.NoError(t, json.Unmarshal([]byte(text), out), text)
}

func TestRegistered(t *testing.T) {
	ts, ok := tool.Get("moralis")
	require.True(t, ok)
	var names []string
	for _, tl := range ts.Tools {
		names = append(names, tl.Name)
		assert.True(t, tl.Price.Equal(tool.DefaultPrice), tl.Name)
	}
	assert.ElementsMatch(t, []string{
		"moralis_fetch_wallet_portfolio", "moralis_fetch_chain_portfolio",
		"moralis_fetch_nft_portfolio", "moralis_fetch_solana_portfolio",
	}, names)
	assert.NotEmpty(t, ts.IconData)
	assert.False(t, ts.IsAvailable(tooltest.Env(t)))
	info := fetchChainPortfolio.Info()
	assert.Contains(t, info.Required, "chain_id")
	assert.NotContains(t, info.Required, "include_approvals")
}

func TestChainPortfolio(t *testing.T) {
	ctx, _ := setup(t, map[string]string{
		"/evm/wallets/" + evmAddr + "/tokens?chain=base": `{"result":[
			{"token_address":"0xeee","symbol":"ETH","name":"Ether","decimals":18,"balance":"1000000000000000000",
			 "balance_formatted":"1","usd_value":2500.5,"native_token":true},
			{"token_address":"0xusdc","symbol":"USDC","name":"USD Coin","decimals":"6","balance":"5000000",
			 "balance_formatted":"5","usd_value":null,"native_token":false}]}`,
		"/evm/wallets/" + evmAddr + "/approvals?chain=base": `{"result":[{"value":"` + maxUint256 + `",
			"value_formatted":"1.15e+59","token":{"address":"0xusdc","name":"USD Coin","symbol":"USDC"},
			"spender":{"address":"0xrouter","address_label":null,"entity":"Uniswap"}}]}`,
	}, nil)
	var out struct {
		ChainName     string         `json:"chain_name"`
		NativeToken   *tokenBalance  `json:"native_token"`
		Tokens        []tokenBalance `json:"tokens"`
		TotalUSDValue float64        `json:"total_usd_value"`
		Approvals     []approval     `json:"approvals"`
	}
	call(t, ctx, fetchChainPortfolio, map[string]any{"address": evmAddr, "chain_id": 8453, "include_approvals": true}, &out)
	assert.Equal(t, "base", out.ChainName)
	require.NotNil(t, out.NativeToken)
	assert.Equal(t, "ETH", out.NativeToken.Symbol)
	require.Len(t, out.Tokens, 1)
	assert.Equal(t, 6, out.Tokens[0].Decimals)
	assert.InDelta(t, 5, out.Tokens[0].Balance, 1e-9)
	assert.InDelta(t, 2500.5, out.TotalUSDValue, 1e-9)
	require.Len(t, out.Approvals, 1)
	assert.Equal(t, approval{
		TokenAddress: "0xusdc", TokenSymbol: "USDC", TokenName: "USD Coin", Spender: "0xrouter",
		SpenderName: "Uniswap", Allowance: maxUint256, AllowanceFormatted: 1.15e59, Unlimited: true,
	}, out.Approvals[0])
}

func TestChainPortfolioErrors(t *testing.T) {
	ctx, f := setup(t, map[string]string{}, nil)
	// Unknown chains are sent as hex; the upstream rejection surfaces.
	text, isErr, err := tooltest.Call(ctx, fetchChainPortfolio, map[string]any{"address": evmAddr, "chain_id": 59144})
	require.NoError(t, err)
	assert.True(t, isErr)
	assert.Contains(t, text, "Moralis API error: 404")
	assert.Equal(t, []string{"/evm/wallets/" + evmAddr + "/tokens?chain=0xe708"}, f.called("/evm"))

	text, isErr, err = tooltest.Call(ctx, fetchChainPortfolio, map[string]any{"address": evmAddr})
	require.NoError(t, err)
	assert.True(t, isErr)
	assert.Contains(t, text, "chain_id is required")
}

func TestWalletPortfolioEVM(t *testing.T) {
	ctx, f := setup(t, map[string]string{
		"/evm/wallets/" + evmAddr + "/tokens?chain=eth": `{"result":[
			{"symbol":"ETH","name":"Ether","balance_formatted":"2","usd_value":5000,"native_token":true},
			{"symbol":"SPAM","name":"Spam","balance_formatted":"9","usd_value":null}]}`,
	}, nil)
	var out struct {
		TotalNetWorth float64            `json:"total_net_worth"`
		Chains        map[string]float64 `json:"chains"`
		Tokens        []holding          `json:"tokens"`
	}
	// Base fails and is skipped; the duplicate chain is queried once.
	call(t, ctx, fetchWalletPortfolio, map[string]any{"address": evmAddr, "chains": []int{1, 8453, 1}}, &out)
	assert.Equal(t, map[string]float64{"eth": 5000}, out.Chains)
	assert.InDelta(t, 5000, out.TotalNetWorth, 1e-9)
	assert.Equal(t, []holding{{Symbol: "ETH", Name: "Ether", Balance: 2, USDValue: 5000, Chain: "eth"}}, out.Tokens)
	assert.Len(t, f.called("/evm"), 2)
	assert.Empty(t, f.called("/sol"), "an EVM address is not looked up on Solana")
}

func TestWalletPortfolioSolana(t *testing.T) {
	ctx, f := setup(t, map[string]string{
		"/sol/account/mainnet/" + solAddr + "/portfolio": `{"nativeBalance":{"solana":"1.5","lamports":"1500000000"},
			"tokens":[{"mint":"` + mintA + `","symbol":"AAA","name":"A","amount":"10","amountRaw":"10000","decimals":3},
			          {"mint":"` + mintB + `","amount":"4"},
			          {"mint":"MintEmpty","symbol":"E","name":"Empty","amount":"0"}]}`,
	}, map[string]float64{solMint: 100, mintA: 2})
	var out struct {
		TotalNetWorth float64            `json:"total_net_worth"`
		Chains        map[string]float64 `json:"chains"`
		Tokens        []holding          `json:"tokens"`
	}
	call(t, ctx, fetchWalletPortfolio, map[string]any{"address": solAddr}, &out)
	assert.InDelta(t, 170, out.TotalNetWorth, 1e-9)
	assert.Equal(t, map[string]float64{"solana": 170}, out.Chains)
	assert.Equal(t, []holding{
		{Symbol: "SOL", Name: "Solana", Balance: 1.5, USDValue: 150, Chain: "solana"},
		{Symbol: "AAA", Name: "A", Balance: 10, USDValue: 20, Chain: "solana"},
		{Symbol: "UNKNOWN", Name: "Unknown Token", Balance: 4, USDValue: 0, Chain: "solana"},
		{Symbol: "E", Name: "Empty", Balance: 0, USDValue: 0, Chain: "solana"},
	}, out.Tokens)
	// One batch prices SOL and the non-empty tokens.
	assert.Equal(t, []string{solMint, mintA, mintB}, f.priced)
	assert.Empty(t, f.called("/evm"), "a Solana address is not looked up on EVM chains")
}

func TestWalletPortfolioErrors(t *testing.T) {
	ctx, _ := setup(t, map[string]string{}, nil)
	text, isErr, err := tooltest.Call(ctx, fetchWalletPortfolio, map[string]any{"address": evmAddr})
	require.NoError(t, err)
	assert.True(t, isErr, "every chain failed")
	assert.Contains(t, text, "Moralis API error: 404")

	text, isErr, err = tooltest.Call(ctx, fetchWalletPortfolio, map[string]any{"address": solAddr, "solana_network": "testnet"})
	require.NoError(t, err)
	assert.True(t, isErr)
	assert.Contains(t, text, "invalid Solana network")

	many := make([]int, maxChains+1)
	for i := range many {
		many[i] = i + 1
	}
	text, isErr, err = tooltest.Call(ctx, fetchWalletPortfolio, map[string]any{"address": evmAddr, "chains": many})
	require.NoError(t, err)
	assert.True(t, isErr)
	assert.Contains(t, text, "at most 20 chains")
}

func TestSolanaPortfolio(t *testing.T) {
	ctx, _ := setup(t, map[string]string{
		"/sol/account/devnet/" + solAddr + "/portfolio": `{"nativeBalance":{"solana":"2","lamports":"2000000000"},
			"tokens":[{"mint":"` + mintA + `","symbol":"AAA","name":"A","amount":"3","amountRaw":"3000",
			"decimals":3,"associatedTokenAddress":"ata1"}]}`,
		"/sol/account/devnet/" + solAddr + "/nft": `[{"mint":"nft1","name":"Ape","symbol":"APE","associatedTokenAddress":"ata2"}]`,
	}, map[string]float64{solMint: 50, mintA: 1.5})
	var out struct {
		SolBalance         float64           `json:"sol_balance"`
		SolBalanceLamports int64             `json:"sol_balance_lamports"`
		SolPriceUSD        *float64          `json:"sol_price_usd"`
		SolValueUSD        *float64          `json:"sol_value_usd"`
		Tokens             []solTokenBalance `json:"tokens"`
		NFTs               []solNFTInfo      `json:"nfts"`
		TotalValueUSD      float64           `json:"total_value_usd"`
	}
	call(t, ctx, fetchSolanaPortfolio, map[string]any{"address": solAddr, "network": "devnet", "include_nfts": true}, &out)
	assert.InDelta(t, 2, out.SolBalance, 1e-9)
	assert.EqualValues(t, 2000000000, out.SolBalanceLamports)
	require.NotNil(t, out.SolPriceUSD)
	assert.InDelta(t, 50, *out.SolPriceUSD, 1e-9)
	assert.InDelta(t, 100, *out.SolValueUSD, 1e-9)
	require.Len(t, out.Tokens, 1)
	assert.Equal(t, solTokenInfo{Symbol: "AAA", Name: "A", Decimals: 3, Mint: mintA, AssociatedTokenAddress: "ata1"},
		out.Tokens[0].TokenInfo)
	assert.InDelta(t, 4.5, out.Tokens[0].USDValue, 1e-9)
	assert.InDelta(t, 104.5, out.TotalValueUSD, 1e-9)
	assert.Equal(t, []solNFTInfo{{Mint: "nft1", Name: "Ape", Symbol: "APE", AssociatedTokenAddress: "ata2"}}, out.NFTs)
}

func TestSolanaPortfolioFallback(t *testing.T) {
	// The portfolio endpoint is missing: balance and tokens are read
	// separately; prices are off, so no price call is made.
	ctx, f := setup(t, map[string]string{
		"/sol/account/mainnet/" + solAddr + "/balance": `{"solana":"0.5","lamports":"500000000"}`,
		"/sol/account/mainnet/" + solAddr + "/tokens":  `[{"mint":"` + mintA + `","amount":"7","amountRaw":"7"}]`,
	}, nil)
	var out struct {
		SolBalanceLamports int64             `json:"sol_balance_lamports"`
		SolPriceUSD        *float64          `json:"sol_price_usd"`
		Tokens             []solTokenBalance `json:"tokens"`
		TotalValueUSD      float64           `json:"total_value_usd"`
	}
	call(t, ctx, fetchSolanaPortfolio, map[string]any{"address": solAddr, "include_price_data": false}, &out)
	assert.EqualValues(t, 500000000, out.SolBalanceLamports)
	assert.Nil(t, out.SolPriceUSD)
	require.Len(t, out.Tokens, 1)
	assert.InDelta(t, 7, out.Tokens[0].Amount, 1e-9)
	assert.Zero(t, out.TotalValueUSD)
	assert.Empty(t, f.called("/sol/token/"))

	// Without a balance either, the tool fails.
	text, isErr, err := tooltest.Call(ctx, fetchSolanaPortfolio, map[string]any{"address": "unknown"})
	require.NoError(t, err)
	assert.True(t, isErr)
	assert.Contains(t, text, "Moralis API error: 404")
}

func TestSolanaPortfolioNoFallbackOnClientError(t *testing.T) {
	// A rate limit or bad address would fail the fallback endpoints too.
	ctx, f := setup(t, map[string]string{"/sol/account/mainnet/" + solAddr + "/portfolio": "!429"}, nil)
	text, isErr, err := tooltest.Call(ctx, fetchSolanaPortfolio, map[string]any{"address": solAddr})
	require.NoError(t, err)
	assert.True(t, isErr)
	assert.Contains(t, text, "Moralis API error: 429")
	assert.Equal(t, []string{"/sol/account/mainnet/" + solAddr + "/portfolio"}, f.called("/sol"))
}

func TestNftPortfolio(t *testing.T) {
	image := "data:image/svg+xml;base64," + strings.Repeat("A", 1000)
	meta, _ := json.Marshal(map[string]any{
		"name": "Punk #1", "description": strings.Repeat("d", 2000), "image": image,
		"attributes": []map[string]any{{"trait_type": "hat", "value": "cap"}},
	})
	page, _ := json.Marshal(map[string]any{
		"cursor": "next", "total": nil,
		"result": []map[string]any{{
			"token_id": "1", "token_address": "0xpunk", "contract_type": "ERC721", "name": "Punks",
			"symbol": "PUNK", "owner_of": evmAddr, "metadata": string(meta), "floor_price": "1.25",
		}},
	})
	ctx, f := setup(t, map[string]string{"/evm/" + evmAddr + "/nft?chain=eth": string(page)}, nil)
	var out struct {
		NFTs       []nftItem `json:"nfts"`
		TotalCount int       `json:"total_count"`
		Chains     []string  `json:"chains"`
		Cursor     string    `json:"cursor"`
	}
	// Other chains fail and are skipped; Solana is skipped for an EVM
	// address.
	call(t, ctx, fetchNftPortfolio, map[string]any{"address": evmAddr, "include_solana": true}, &out)
	assert.Equal(t, []string{"eth"}, out.Chains)
	assert.Equal(t, 1, out.TotalCount)
	assert.Equal(t, "next", out.Cursor)
	require.Len(t, out.NFTs, 1)
	n := out.NFTs[0]
	assert.Equal(t, "0xpunk", n.TokenAddress)
	require.NotNil(t, n.FloorPrice)
	assert.InDelta(t, 1.25, float64(*n.FloorPrice), 1e-9)
	require.NotNil(t, n.Metadata)
	assert.Equal(t, "Punk #1", n.Metadata.Name)
	assert.LessOrEqual(t, len(n.Metadata.Description), maxDescription+3)
	assert.LessOrEqual(t, len(n.Metadata.Image), maxDataURI+3)
	assert.JSONEq(t, `[{"trait_type":"hat","value":"cap"}]`, string(n.Metadata.Attributes))
	assert.Len(t, f.called("/evm"), len(evmChains))
	for _, c := range f.called("/evm") {
		assert.True(t, strings.HasPrefix(c, "/evm/"+evmAddr+"/nft?chain="), c)
	}
	assert.Empty(t, f.called("/sol"))
}

func TestNftPortfolioSolana(t *testing.T) {
	ctx, f := setup(t, map[string]string{
		"/sol/account/mainnet/" + solAddr + "/nft": `[{"mint":"m1","name":"A","metadata":{"name":"A #1"}},{"mint":"m2"},{"mint":"m3"}]`,
	}, nil)
	var out struct {
		NFTs       []nftItem `json:"nfts"`
		TotalCount int       `json:"total_count"`
		Chains     []string  `json:"chains"`
	}
	call(t, ctx, fetchNftPortfolio, map[string]any{"address": solAddr, "include_solana": true, "limit": 2}, &out)
	assert.Equal(t, []string{"solana"}, out.Chains)
	assert.Equal(t, 2, out.TotalCount)
	require.Len(t, out.NFTs, 2)
	assert.Equal(t, nftItem{
		TokenID: "m1", TokenAddress: "m1", Name: "A", OwnerOf: solAddr,
		Metadata: &nftMetadata{Name: "A #1"}, Chain: "solana",
	}, out.NFTs[0])
	assert.Empty(t, f.called("/evm"))
}

func TestNftPortfolioErrors(t *testing.T) {
	ctx, f := setup(t, map[string]string{}, nil)
	text, isErr, err := tooltest.Call(ctx, fetchNftPortfolio, map[string]any{"address": evmAddr, "chain_id": 137, "limit": 5})
	require.NoError(t, err)
	assert.True(t, isErr)
	assert.Contains(t, text, "Moralis API error: 404")
	assert.Equal(t, []string{"/evm/" + evmAddr + "/nft?chain=polygon"}, f.called("/evm"))
}

func TestHelpers(t *testing.T) {
	assert.True(t, isEVMAddress(evmAddr))
	assert.False(t, isEVMAddress(solAddr))
	assert.True(t, isSolanaAddress(solAddr))
	assert.False(t, isSolanaAddress(evmAddr))
	assert.False(t, isSolanaAddress("vitalik.eth"))
	assert.False(t, isSolanaAddress(evmAddr[2:]), "an unprefixed EVM address")
	assert.Equal(t, "eth", chainName(1))
	assert.Equal(t, "0xe708", chainName(59144))
	assert.Nil(t, parseMetadata(json.RawMessage(`null`)))
	assert.Nil(t, parseMetadata(json.RawMessage(`"not json"`)))
	assert.Nil(t, parseMetadata(json.RawMessage(`{"name": 7}`)), "wrongly typed metadata is dropped")
}

func TestSolanaPortfolioDegraded(t *testing.T) {
	// The portfolio endpoint answers garbage (fallback) and the price
	// batch fails: holdings are still returned, unpriced.
	ctx, _ := setup(t, map[string]string{
		"/sol/account/mainnet/" + solAddr + "/portfolio": `not json`,
		"/sol/account/mainnet/" + solAddr + "/balance":   `{"solana":"1","lamports":"1000000000"}`,
		"/sol/account/mainnet/" + solAddr + "/tokens":    `[{"mint":"` + mintA + `","amount":"2"}]`,
	}, nil)
	var out struct {
		SolBalance    float64           `json:"sol_balance"`
		SolPriceUSD   *float64          `json:"sol_price_usd"`
		Tokens        []solTokenBalance `json:"tokens"`
		TotalValueUSD float64           `json:"total_value_usd"`
	}
	call(t, ctx, fetchSolanaPortfolio, map[string]any{"address": solAddr}, &out)
	assert.InDelta(t, 1, out.SolBalance, 1e-9)
	assert.Nil(t, out.SolPriceUSD)
	require.Len(t, out.Tokens, 1)
	assert.Zero(t, out.Tokens[0].USDValue)
	assert.Zero(t, out.TotalValueUSD)
}
