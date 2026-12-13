package dex

import (
	"context"
	"fmt"
	"math/big"
	"strings"

	"github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/common"

	"github.com/crestalnetwork/intentkit/server/toolsets/internal/lending"
	"github.com/crestalnetwork/intentkit/server/wallets"
)

// QuoteRequest asks for the output of a swap.
type QuoteRequest struct {
	TokenIn, TokenOut string
	// Amount is human-readable ("1.5").
	Amount string
}

// SwapRequest is a swap to execute.
type SwapRequest struct {
	TokenIn, TokenOut, Amount string
	// Slippage tolerance in percent.
	Slippage float64
}

// quote is the best quote across a pair's pools.
type quote struct {
	out, gas *big.Int
	key      int64
}

// pricedSwap is a resolved swap with its best quote.
type pricedSwap struct {
	d             *Deployment
	in, out       token
	decIn, decOut uint8
	amount        *big.Int
	best          quote
}

// price resolves the tokens and amount of a swap and finds its best pool.
func (p *Protocol) price(ctx context.Context, c ethereum.ContractCaller, n *wallets.Network, tokenIn, tokenOut, amount string) (*pricedSwap, error) {
	d, err := p.deployment(n.ID)
	if err != nil {
		return nil, err
	}
	s := &pricedSwap{d: d}
	if s.in, err = resolveToken(tokenIn, d); err != nil {
		return nil, err
	}
	if s.out, err = resolveToken(tokenOut, d); err != nil {
		return nil, err
	}
	tokens, err := reader{c: c, chainID: n.ChainID, d: d}.tokens(ctx, true, s.in.addr, s.out.addr)
	if err != nil {
		return nil, err
	}
	s.decIn, s.decOut = tokens[0].Decimals, tokens[1].Decimals
	if s.amount, err = parseAmount(amount, s.decIn); err != nil {
		return nil, err
	}
	if s.best, err = p.bestQuote(ctx, c, d, s.in.addr, s.out.addr, s.amount); err != nil {
		return nil, err
	}
	return s, nil
}

// bestQuote probes every pool of the pair concurrently and keeps the
// largest output (the first key wins ties).
func (p *Protocol) bestQuote(ctx context.Context, c ethereum.ContractCaller, d *Deployment, in, out common.Address, amount *big.Int) (quote, error) {
	k := p.Kind
	quotes := make([]quote, len(p.Pools))
	errs := make([]error, len(p.Pools))
	// Probes fail independently (a missing pool reverts), so none cancels
	// the others.
	_ = forEach(ctx, len(p.Pools), func(ctx context.Context, i int) error {
		key := p.Pools[i].Key
		raw, err := c.CallContract(ctx, ethereum.CallMsg{To: &d.Quoter, Data: k.quote(in, out, amount, big.NewInt(key))}, nil)
		if err == nil {
			var vals []any
			if vals, err = k.quoter.Unpack("quoteExactInputSingle", raw); err == nil {
				quotes[i] = quote{out: vals[0].(*big.Int), gas: vals[3].(*big.Int), key: key}
			}
		}
		errs[i] = err
		return nil
	})
	if err := ctx.Err(); err != nil {
		return quote{}, err
	}
	var best quote
	for _, q := range quotes {
		if q.out != nil && q.out.Sign() > 0 && (best.out == nil || q.out.Cmp(best.out) > 0) {
			best = q
		}
	}
	if best.out != nil {
		return best, nil
	}
	// A missing pool reverts; anything else (RPC down) is not "no liquidity".
	for _, err := range errs {
		if err != nil && !isRevert(err) {
			return quote{}, fmt.Errorf("quote failed: %w", err)
		}
	}
	return quote{}, fmt.Errorf("no liquidity found for this pair on %s", p.Name)
}

// Quote returns the best swap output across the pair's pools.
func (p *Protocol) Quote(ctx context.Context, c ethereum.ContractCaller, n *wallets.Network, r QuoteRequest) (string, error) {
	s, err := p.price(ctx, c, n, r.TokenIn, r.TokenOut, r.Amount)
	if err != nil {
		return "", err
	}
	return strings.Join([]string{
		fmt.Sprintf("**%s Quote**", p.Name),
		fmt.Sprintf("Input: %s (decimals: %d)", r.Amount, s.decIn),
		fmt.Sprintf("Output: %s (decimals: %d)", fixed(s.best.out, s.decOut, 8), s.decOut),
		p.Kind.line(s.best.key),
		fmt.Sprintf("Gas estimate: %s", s.best.gas),
		fmt.Sprintf("Use %s_swap to execute this trade.", p.Prefix),
	}, "\n"), nil
}

// Swap swaps through the pair's best pool, approving the router first.
// Native input is sent as value (the router wraps it); native output
// arrives wrapped.
func (p *Protocol) Swap(ctx context.Context, w wallets.Wallet, r SwapRequest) (string, error) {
	if err := checkSlippage(r.Slippage); err != nil {
		return "", err
	}
	s, err := p.price(ctx, w.Client(), w.Network(), r.TokenIn, r.TokenOut, r.Amount)
	if err != nil {
		return "", err
	}
	minOut := minAmount(s.best.out, r.Slippage)
	var value *big.Int
	if s.in.native {
		value = s.amount
	} else if err := lending.EnsureAllowance(ctx, w, s.in.addr, s.d.Router, s.amount); err != nil {
		return "", err
	}
	data := p.Kind.swap(s.in.addr, s.out.addr, big.NewInt(s.best.key), w.Address(), s.amount, minOut)
	h, _, err := Transact(ctx, w, s.d.Router, value, data, "swap transaction")
	if err != nil {
		return "", err
	}
	return strings.Join([]string{
		"**Swap Executed**",
		fmt.Sprintf("Sent: %s (token: %s)", r.Amount, r.TokenIn),
		fmt.Sprintf("Expected: ~%s (token: %s)", fixed(s.best.out, s.decOut, 8), r.TokenOut),
		fmt.Sprintf("Minimum: %s (slippage: %s%%)", fixed(minOut, s.decOut, 8), decimalPercent(r.Slippage)),
		"Tx: " + w.Network().TxURL(h),
	}, "\n"), nil
}
