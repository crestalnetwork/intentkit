package moralis

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sync"

	"github.com/crestalnetwork/intentkit/server/tool"
	"github.com/crestalnetwork/intentkit/server/toolsets/internal/moralisapi"
)

// solMint is the wrapped SOL mint, used to price native SOL.
const solMint = "So11111111111111111111111111111111111111112"

// maxPriced caps the mints priced per call: one batch of the prices
// endpoint.
const maxPriced = 100

func solanaNetwork(n string) (string, error) {
	switch n {
	case "":
		return "mainnet", nil
	case "mainnet", "devnet":
		return n, nil
	}
	return "", fmt.Errorf("invalid Solana network %q: use mainnet or devnet", n)
}

// splToken is an SPL token balance of the Solana gateway.
type splToken struct {
	AssociatedTokenAddress string            `json:"associatedTokenAddress"`
	Mint                   string            `json:"mint"`
	Name                   string            `json:"name"`
	Symbol                 string            `json:"symbol"`
	Amount                 moralisapi.Number `json:"amount"`
	AmountRaw              string            `json:"amountRaw"`
	Decimals               moralisapi.Number `json:"decimals"`
}

// solBalance is a native SOL balance (both fields arrive as strings).
type solBalance struct {
	Solana   moralisapi.Number `json:"solana"`
	Lamports moralisapi.Int    `json:"lamports"`
}

// solWallet is a Solana wallet's native balance and SPL tokens, as the
// portfolio endpoint returns them.
type solWallet struct {
	NativeBalance *solBalance `json:"nativeBalance"`
	Tokens        []splToken  `json:"tokens"`
}

// fetchSolana reads a wallet from the portfolio endpoint. When that
// endpoint is unavailable (404, 5xx, transport error) it falls back to the
// balance and tokens endpoints; other errors (key, address, rate limit)
// would only repeat there.
func fetchSolana(ctx context.Context, network, address string) (solWallet, error) {
	var w solWallet
	err := moralisapi.GetSolana(ctx, moralisapi.Path("account", network, address, "portfolio"), &w)
	he, isHTTP := errors.AsType[*tool.HTTPError](err)
	if err == nil || (isHTTP && he.Status != http.StatusNotFound && he.Status < http.StatusInternalServerError) {
		return w, err
	}
	var (
		wg     sync.WaitGroup
		tokens []splToken
		tokErr error
	)
	wg.Go(func() {
		tokErr = moralisapi.GetSolana(ctx, moralisapi.Path("account", network, address, "tokens"), &tokens)
	})
	var b solBalance
	err = moralisapi.GetSolana(ctx, moralisapi.Path("account", network, address, "balance"), &b)
	wg.Wait()
	if err != nil {
		return solWallet{}, err
	}
	w = solWallet{NativeBalance: &b}
	// Token failures leave the list empty, like the Python tool.
	if tokErr == nil {
		w.Tokens = tokens
	}
	return w, nil
}

// usdPrices prices the wallet's SOL (when it has a native balance) and its
// non-empty tokens in one batch call. Mints without a price are left out;
// a failed call prices nothing, as failed lookups did in the Python tool.
func usdPrices(ctx context.Context, network string, w solWallet) map[string]float64 {
	mints := make([]string, 0, min(len(w.Tokens)+1, maxPriced))
	seen := map[string]bool{}
	add := func(mint string) {
		if mint != "" && !seen[mint] && len(mints) < maxPriced {
			seen[mint] = true
			mints = append(mints, mint)
		}
	}
	if w.NativeBalance != nil {
		add(solMint)
	}
	for _, t := range w.Tokens {
		if t.Amount != 0 {
			add(t.Mint)
		}
	}
	if len(mints) == 0 {
		return nil
	}
	var resp []struct {
		TokenAddress string             `json:"tokenAddress"`
		USDPrice     *moralisapi.Number `json:"usdPrice"`
	}
	body := map[string][]string{"addresses": mints}
	if err := moralisapi.PostSolana(ctx, moralisapi.Path("token", network, "prices"), body, &resp); err != nil {
		return nil
	}
	prices := make(map[string]float64, len(resp))
	for _, p := range resp {
		if p.USDPrice != nil {
			prices[p.TokenAddress] = float64(*p.USDPrice)
		}
	}
	return prices
}

// solanaHoldings values a Solana wallet for the cross-chain portfolio: SOL
// (when the response carries a native balance) and every SPL token.
func solanaHoldings(ctx context.Context, network, address string) (chainHoldings, error) {
	w, err := fetchSolana(ctx, network, address)
	if err != nil {
		return chainHoldings{}, err
	}
	prices := usdPrices(ctx, network, w)
	var h chainHoldings
	if w.NativeBalance != nil {
		sol := float64(w.NativeBalance.Solana)
		h.add(holding{Symbol: "SOL", Name: "Solana", Balance: sol, USDValue: sol * prices[solMint], Chain: solanaChain})
	}
	for _, t := range w.Tokens {
		symbol, name := unknownOr(t.Symbol, t.Name)
		amount := float64(t.Amount)
		h.add(holding{Symbol: symbol, Name: name, Balance: amount, USDValue: amount * prices[t.Mint], Chain: solanaChain})
	}
	return h, nil
}

type solanaInput struct {
	Address          string `json:"address" description:"Solana wallet address."`
	Network          string `json:"network,omitempty" description:"Network: mainnet or devnet." enum:"mainnet,devnet"`
	IncludeNFTs      bool   `json:"include_nfts,omitempty" description:"Include NFTs."`
	IncludePriceData *bool  `json:"include_price_data,omitempty" description:"Include token prices."`
}

type solTokenInfo struct {
	Symbol                 string `json:"symbol"`
	Name                   string `json:"name"`
	Decimals               int    `json:"decimals"`
	Mint                   string `json:"mint"`
	AssociatedTokenAddress string `json:"associated_token_address"`
}

type solTokenBalance struct {
	TokenInfo solTokenInfo `json:"token_info"`
	Amount    float64      `json:"amount"`
	AmountRaw string       `json:"amount_raw"`
	USDValue  float64      `json:"usd_value"`
}

// splNFT is an NFT of the Solana gateway.
type splNFT struct {
	AssociatedTokenAddress string          `json:"associatedTokenAddress"`
	Mint                   string          `json:"mint"`
	Name                   string          `json:"name"`
	Symbol                 string          `json:"symbol"`
	Metadata               json.RawMessage `json:"metadata"`
}

// solanaNFTs lists a wallet's NFTs; it returns nil on any error.
func solanaNFTs(ctx context.Context, network, address string) ([]splNFT, error) {
	var nfts []splNFT
	if err := moralisapi.GetSolana(ctx, moralisapi.Path("account", network, address, "nft"), &nfts); err != nil {
		return nil, err
	}
	return nfts, nil
}

type solNFTInfo struct {
	Mint                   string          `json:"mint"`
	Name                   string          `json:"name,omitempty"`
	Symbol                 string          `json:"symbol,omitempty"`
	AssociatedTokenAddress string          `json:"associated_token_address"`
	Metadata               json.RawMessage `json:"metadata,omitempty"`
}

var fetchSolanaPortfolio = tool.New(tool.Spec{
	Name:        "moralis_fetch_solana_portfolio",
	Title:       "Fetch Solana Portfolio",
	Description: "Fetch Solana wallet portfolio: SOL balance, SPL tokens, and optional NFTs.",
	Parallel:    true,
}, func(ctx context.Context, in solanaInput) (tool.Result, error) {
	network, err := solanaNetwork(in.Network)
	if err != nil {
		return tool.Result{}, err
	}
	// NFTs do not depend on the holdings, so they load alongside. They are
	// best effort: a failure leaves the list empty.
	var (
		wg   sync.WaitGroup
		nfts []splNFT
	)
	if in.IncludeNFTs {
		wg.Go(func() { nfts, _ = solanaNFTs(ctx, network, in.Address) })
	}
	w, err := fetchSolana(ctx, network, in.Address)
	if err != nil {
		wg.Wait()
		return tool.Result{}, err
	}
	var prices map[string]float64
	if moralisapi.Or(in.IncludePriceData, true) {
		prices = usdPrices(ctx, network, w)
	}

	out := struct {
		Address            string            `json:"address"`
		SolBalance         float64           `json:"sol_balance"`
		SolBalanceLamports int64             `json:"sol_balance_lamports"`
		SolPriceUSD        *float64          `json:"sol_price_usd,omitempty"`
		SolValueUSD        *float64          `json:"sol_value_usd,omitempty"`
		Tokens             []solTokenBalance `json:"tokens"`
		NFTs               []solNFTInfo      `json:"nfts"`
		TotalValueUSD      float64           `json:"total_value_usd"`
	}{Address: in.Address, Tokens: make([]solTokenBalance, 0, len(w.Tokens)), NFTs: []solNFTInfo{}}
	if w.NativeBalance != nil {
		out.SolBalance = float64(w.NativeBalance.Solana)
		out.SolBalanceLamports = int64(w.NativeBalance.Lamports)
	}
	if p, ok := prices[solMint]; ok {
		value := p * out.SolBalance
		out.SolPriceUSD, out.SolValueUSD = &p, &value
		out.TotalValueUSD += value
	}
	for _, t := range w.Tokens {
		b := solTokenBalance{
			TokenInfo: solTokenInfo{
				Symbol: t.Symbol, Name: t.Name, Decimals: int(t.Decimals), Mint: t.Mint,
				AssociatedTokenAddress: t.AssociatedTokenAddress,
			},
			Amount:    float64(t.Amount),
			AmountRaw: cmp.Or(t.AmountRaw, "0"),
		}
		if p, ok := prices[t.Mint]; ok {
			b.USDValue = p * b.Amount
			out.TotalValueUSD += b.USDValue
		}
		out.Tokens = append(out.Tokens, b)
	}

	wg.Wait()
	for _, n := range nfts {
		out.NFTs = append(out.NFTs, solNFTInfo{
			Mint: n.Mint, Name: n.Name, Symbol: n.Symbol,
			AssociatedTokenAddress: n.AssociatedTokenAddress, Metadata: nonNull(n.Metadata),
		})
	}
	return tool.JSON(out)
})

// nonNull drops a JSON null so the field is omitted.
func nonNull(raw json.RawMessage) json.RawMessage {
	if string(raw) == "null" {
		return nil
	}
	return raw
}
