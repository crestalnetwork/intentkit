// Package moralis reads wallet portfolios (token balances, approvals, NFTs,
// Solana holdings) across EVM chains and Solana from the Moralis API.
package moralis

import (
	"cmp"
	"context"
	_ "embed"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/crestalnetwork/intentkit/server/tool"
	"github.com/crestalnetwork/intentkit/server/toolsets/internal/moralisapi"
)

//go:embed moralis.png
var icon []byte

func init() {
	tool.Register(&tool.Toolset{
		Name:  "moralis",
		Title: "Moralis",
		Description: "Comprehensive blockchain data access via Moralis API providing wallet portfolio information, " +
			"NFT data, and transaction details across multiple EVM chains and Solana networks",
		Tags:      []string{"Analytics", "Crypto", "DeFi"},
		Web3:      true,
		Icon:      "moralis.png",
		IconData:  icon,
		Available: moralisapi.Available,
		Tools:     []*tool.Tool{fetchWalletPortfolio, fetchChainPortfolio, fetchNftPortfolio, fetchSolanaPortfolio},
	})
}

// evmChains are the chains queried when none is given, with their Moralis
// names.
var evmChains = []struct {
	id   int64
	name string
}{
	{1, "eth"}, {56, "bsc"}, {137, "polygon"}, {42161, "arbitrum"},
	{10, "optimism"}, {43114, "avalanche"}, {250, "fantom"}, {8453, "base"},
}

// solanaChain names Solana among the chains of a cross-chain result.
const solanaChain = "solana"

// maxChains caps the chains one call may query.
const maxChains = 20

// chainName returns the Moralis chain of id. Ids outside the table are sent
// as hex, which Moralis also accepts (the Python tool silently used eth).
func chainName(id int64) string {
	for _, c := range evmChains {
		if c.id == id {
			return c.name
		}
	}
	return "0x" + strconv.FormatInt(id, 16)
}

// chainIDs returns the requested chains deduplicated, or every known chain.
func chainIDs(ids []int64) []int64 {
	if len(ids) == 0 {
		all := make([]int64, len(evmChains))
		for i, c := range evmChains {
			all[i] = c.id
		}
		return all
	}
	var out []int64
	for _, id := range ids {
		if !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	return out
}

const base58Alphabet = "123456789ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz"

// isEVMAddress and isSolanaAddress tell the address families apart, so a
// call skips endpoints that could only reject the address.
func isEVMAddress(a string) bool {
	return len(a) > 2 && strings.EqualFold(a[:2], "0x")
}

func isSolanaAddress(a string) bool {
	if len(a) < 32 || len(a) > 44 {
		return false
	}
	// An EVM address without its 0x prefix is not Solana.
	if _, err := hex.DecodeString(a); err == nil && len(a) == 40 {
		return false
	}
	for _, r := range a {
		if !strings.ContainsRune(base58Alphabet, r) {
			return false
		}
	}
	return true
}

// sources lists the chains to query for address: the EVM chains unless it
// is a Solana address, then Solana when wanted unless it is an EVM address.
func sources(address string, ids []int64, withSolana bool) []string {
	var out []string
	if !isSolanaAddress(address) {
		for _, id := range ids {
			out = append(out, chainName(id))
		}
	}
	if withSolana && !isEVMAddress(address) {
		out = append(out, solanaChain)
	}
	return out
}

// maxInFlight bounds the concurrent upstream calls of one fan-out.
const maxInFlight = 4

// sourced is the result of one chain of a fan-out.
type sourced[T any] struct {
	chain string
	val   T
	err   error
}

// fanOut calls fetch for every chain, at most maxInFlight at a time, and
// returns the results in order. Failed chains are skipped by callers, like
// the Python tools did; only when every chain failed is the first error
// returned, so a bad key or address is not reported as an empty result.
func fanOut[T any](chains []string, fetch func(chain string) (T, error)) ([]sourced[T], error) {
	out := make([]sourced[T], len(chains))
	var wg sync.WaitGroup
	sem := make(chan struct{}, maxInFlight)
	for i, chain := range chains {
		sem <- struct{}{}
		wg.Go(func() {
			defer func() { <-sem }()
			val, err := fetch(chain)
			out[i] = sourced[T]{chain: chain, val: val, err: err}
		})
	}
	wg.Wait()
	for _, r := range out {
		if r.err == nil {
			return out, nil
		}
	}
	if len(out) > 0 {
		return nil, out[0].err
	}
	return out, nil
}

// unknownOr fills in a missing token symbol and name.
func unknownOr(symbol, name string) (string, string) {
	return cmp.Or(symbol, "UNKNOWN"), cmp.Or(name, "Unknown Token")
}

// evmToken is an entry of /wallets/{address}/tokens.
type evmToken struct {
	TokenAddress     string             `json:"token_address"`
	Symbol           string             `json:"symbol"`
	Name             string             `json:"name"`
	Logo             string             `json:"logo"`
	Decimals         *moralisapi.Number `json:"decimals"`
	Balance          string             `json:"balance"`
	BalanceFormatted moralisapi.Number  `json:"balance_formatted"`
	USDValue         moralisapi.Number  `json:"usd_value"`
	NativeToken      bool               `json:"native_token"`
}

func walletTokens(ctx context.Context, address, chain string) ([]evmToken, error) {
	var resp struct {
		Result []evmToken `json:"result"`
	}
	q := moralisapi.Query{}.Set("chain", chain)
	err := moralisapi.Get(ctx, moralisapi.Path("wallets", address, "tokens"), q, &resp)
	return resp.Result, err
}

type walletInput struct {
	Address       string  `json:"address" description:"Wallet address (EVM or Solana)."`
	Chains        []int64 `json:"chains,omitempty" description:"EVM chain IDs to check (all if empty)."`
	IncludeSolana *bool   `json:"include_solana,omitempty" description:"Include Solana."`
	SolanaNetwork string  `json:"solana_network,omitempty" description:"Network: mainnet or devnet." enum:"mainnet,devnet"`
}

// holding is one token of a cross-chain portfolio.
type holding struct {
	Symbol   string  `json:"symbol"`
	Name     string  `json:"name"`
	Balance  float64 `json:"balance"`
	USDValue float64 `json:"usd_value"`
	Chain    string  `json:"chain"`
}

// chainHoldings are the tokens of a wallet on one chain.
type chainHoldings struct {
	tokens []holding
	total  float64
}

func (h *chainHoldings) add(t holding) {
	h.tokens = append(h.tokens, t)
	h.total += t.USDValue
}

// evmHoldings returns the tokens with a USD value a wallet holds on chain.
func evmHoldings(ctx context.Context, address, chain string) (chainHoldings, error) {
	tokens, err := walletTokens(ctx, address, chain)
	if err != nil {
		return chainHoldings{}, err
	}
	var h chainHoldings
	for _, t := range tokens {
		if t.USDValue == 0 {
			continue
		}
		symbol, name := unknownOr(t.Symbol, t.Name)
		h.add(holding{Symbol: symbol, Name: name, Balance: float64(t.BalanceFormatted), USDValue: float64(t.USDValue), Chain: chain})
	}
	return h, nil
}

var fetchWalletPortfolio = tool.New(tool.Spec{
	Name:        "moralis_fetch_wallet_portfolio",
	Title:       "Fetch Wallet Portfolio",
	Description: "Fetch wallet portfolio across EVM chains and Solana, including balances and net worth.",
	Parallel:    true,
}, func(ctx context.Context, in walletInput) (tool.Result, error) {
	network, err := solanaNetwork(in.SolanaNetwork)
	if err != nil {
		return tool.Result{}, err
	}
	ids := chainIDs(in.Chains)
	if len(ids) > maxChains {
		return tool.Result{}, fmt.Errorf("at most %d chains can be queried at once", maxChains)
	}
	// The total is the sum of the queried chains. The Python tool also
	// called /wallets/{address}/net-worth, but only applied a "result"
	// field that response never has, so that call is dropped.
	chains := sources(in.Address, ids, moralisapi.Or(in.IncludeSolana, true))
	results, err := fanOut(chains, func(chain string) (chainHoldings, error) {
		if chain == solanaChain {
			return solanaHoldings(ctx, network, in.Address)
		}
		return evmHoldings(ctx, in.Address, chain)
	})
	if err != nil {
		return tool.Result{}, err
	}
	out := struct {
		Address       string             `json:"address"`
		TotalNetWorth float64            `json:"total_net_worth"`
		Chains        map[string]float64 `json:"chains"`
		Tokens        []holding          `json:"tokens"`
	}{Address: in.Address, Chains: map[string]float64{}, Tokens: []holding{}}
	for _, r := range results {
		if r.err != nil {
			continue
		}
		out.Tokens = append(out.Tokens, r.val.tokens...)
		out.Chains[r.chain] = r.val.total
		out.TotalNetWorth += r.val.total
	}
	return tool.JSON(out)
})

type chainInput struct {
	Address          string `json:"address" description:"Wallet address."`
	ChainID          int64  `json:"chain_id" description:"Chain ID."`
	IncludeApprovals bool   `json:"include_approvals,omitempty" description:"Include token approvals."`
}

// tokenBalance is a token held on one chain.
type tokenBalance struct {
	ContractAddress string  `json:"contract_address"`
	Symbol          string  `json:"symbol"`
	Name            string  `json:"name"`
	Logo            string  `json:"logo,omitempty"`
	Decimals        int     `json:"decimals"`
	Balance         float64 `json:"balance"`
	BalanceRaw      string  `json:"balance_raw"`
	BalanceUSD      float64 `json:"balance_usd"`
}

// approval is an ERC20 allowance granted by the wallet.
type approval struct {
	TokenAddress       string  `json:"token_address"`
	TokenSymbol        string  `json:"token_symbol,omitempty"`
	TokenName          string  `json:"token_name,omitempty"`
	Spender            string  `json:"spender"`
	SpenderName        string  `json:"spender_name,omitempty"`
	Allowance          string  `json:"allowance"`
	AllowanceFormatted float64 `json:"allowance_formatted"`
	Unlimited          bool    `json:"unlimited"`
}

// maxUint256 is the allowance of an unlimited approval.
const maxUint256 = "115792089237316195423570985008687907853269984665640564039457584007913129639935"

var fetchChainPortfolio = tool.New(tool.Spec{
	Name:        "moralis_fetch_chain_portfolio",
	Title:       "Fetch Chain Portfolio",
	Description: "Fetch wallet token balances and USD values for a specific blockchain.",
	Parallel:    true,
}, func(ctx context.Context, in chainInput) (tool.Result, error) {
	if in.ChainID == 0 {
		return tool.Result{}, errors.New("chain_id is required")
	}
	chain := chainName(in.ChainID)
	out := struct {
		Address       string         `json:"address"`
		ChainID       int64          `json:"chain_id"`
		ChainName     string         `json:"chain_name"`
		NativeToken   *tokenBalance  `json:"native_token,omitempty"`
		Tokens        []tokenBalance `json:"tokens"`
		TotalUSDValue float64        `json:"total_usd_value"`
		Approvals     *[]approval    `json:"approvals,omitempty"`
	}{Address: in.Address, ChainID: in.ChainID, ChainName: chain, Tokens: []tokenBalance{}}

	var (
		wg        sync.WaitGroup
		approvals []approval
		apprErr   error
	)
	if in.IncludeApprovals {
		wg.Go(func() { approvals, apprErr = tokenApprovals(ctx, in.Address, chain) })
	}
	tokens, err := walletTokens(ctx, in.Address, chain)
	wg.Wait()
	if err != nil {
		return tool.Result{}, err
	}
	// Approvals are best effort: a failure leaves them out.
	if in.IncludeApprovals && apprErr == nil {
		out.Approvals = &approvals
	}
	for _, t := range tokens {
		symbol, name := unknownOr(t.Symbol, t.Name)
		b := tokenBalance{
			ContractAddress: t.TokenAddress,
			Symbol:          symbol,
			Name:            name,
			Logo:            t.Logo,
			Decimals:        int(moralisapi.Or(t.Decimals, 18)),
			Balance:         float64(t.BalanceFormatted),
			BalanceRaw:      cmp.Or(t.Balance, "0"),
			BalanceUSD:      float64(t.USDValue),
		}
		if t.NativeToken {
			out.NativeToken = &b
		} else {
			out.Tokens = append(out.Tokens, b)
		}
		out.TotalUSDValue += b.BalanceUSD
	}
	return tool.JSON(out)
})

// tokenApprovals reads /wallets/{address}/approvals, whose token and
// spender are nested objects.
func tokenApprovals(ctx context.Context, address, chain string) ([]approval, error) {
	var resp struct {
		Result []struct {
			Value          string            `json:"value"`
			ValueFormatted moralisapi.Number `json:"value_formatted"`
			Token          struct {
				Address string `json:"address"`
				Name    string `json:"name"`
				Symbol  string `json:"symbol"`
			} `json:"token"`
			Spender struct {
				Address      string `json:"address"`
				AddressLabel string `json:"address_label"`
				Entity       string `json:"entity"`
			} `json:"spender"`
		} `json:"result"`
	}
	q := moralisapi.Query{}.Set("chain", chain)
	if err := moralisapi.Get(ctx, moralisapi.Path("wallets", address, "approvals"), q, &resp); err != nil {
		return nil, err
	}
	out := make([]approval, 0, len(resp.Result))
	for _, a := range resp.Result {
		allowance := cmp.Or(a.Value, "0")
		out = append(out, approval{
			TokenAddress:       a.Token.Address,
			TokenSymbol:        a.Token.Symbol,
			TokenName:          a.Token.Name,
			Spender:            a.Spender.Address,
			SpenderName:        cmp.Or(a.Spender.AddressLabel, a.Spender.Entity),
			Allowance:          allowance,
			AllowanceFormatted: float64(a.ValueFormatted),
			Unlimited:          allowance == maxUint256,
		})
	}
	return out, nil
}
