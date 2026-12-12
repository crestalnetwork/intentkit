package dex

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math/big"
	"strconv"
	"strings"
	"time"

	"github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/common"
	"github.com/shopspring/decimal"
	"golang.org/x/sync/errgroup"

	"github.com/crestalnetwork/intentkit/server/toolsets/internal/lending"
	"github.com/crestalnetwork/intentkit/server/wallets"
)

// Full-range tick bounds of concentrated-liquidity pools.
const maxTick = 887272

// maxPositions caps how many positions a listing reads per source.
const maxPositions = 20

// readConcurrency bounds parallel RPC reads of one tool call.
const readConcurrency = 8

// token is a resolved token argument.
type token struct {
	addr   common.Address
	native bool
}

// resolveToken maps "native" to the wrapped native token and validates
// anything else as an address.
func resolveToken(s string, d *Deployment) (token, error) {
	if strings.EqualFold(strings.TrimSpace(s), "native") {
		return token{addr: d.Wrapped, native: true}, nil
	}
	a, err := wallets.ParseAddress(s)
	if err != nil {
		return token{}, err
	}
	return token{addr: a}, nil
}

// reader reads token metadata on one network.
type reader struct {
	c       ethereum.ContractCaller
	chainID int64
	d       *Deployment
}

// tokens reads the metadata of tokens concurrently, through the
// process-wide cache. The wrapped native token is known. An unreadable
// token fails the call when strict; otherwise it shows as an 18-decimal
// token named by its shortened address.
func (r reader) tokens(ctx context.Context, strict bool, addrs ...common.Address) ([]lending.Token, error) {
	out := make([]lending.Token, len(addrs))
	err := forEach(ctx, len(addrs), func(ctx context.Context, i int) error {
		a := addrs[i]
		if a == r.d.Wrapped {
			out[i] = lending.Token{Decimals: 18, Symbol: r.d.WrappedSymbol}
			return nil
		}
		t, err := lending.TokenInfo(ctx, r.c, r.chainID, a)
		if err != nil && !strict {
			t, err = lending.Token{Decimals: 18, Symbol: a.Hex()[:10] + "..."}, nil
		}
		out[i] = t
		return err
	})
	return out, err
}

// parseAmount converts a human-readable amount to base units; digits
// beyond the token's decimals are dropped, as the Python tools did.
func parseAmount(amount string, decimals uint8) (*big.Int, error) {
	d, err := decimal.NewFromString(strings.TrimSpace(amount))
	if err != nil {
		return nil, fmt.Errorf("invalid amount %q", amount)
	}
	v, err := wallets.DecimalToUnits(d.Truncate(int32(decimals)), decimals)
	if err != nil {
		return nil, err
	}
	if v.Sign() <= 0 {
		return nil, errors.New("amount must be positive")
	}
	return v, nil
}

// checkSlippage validates a slippage tolerance in percent.
func checkSlippage(pct float64) error {
	if pct < 0 || pct > 100 {
		return fmt.Errorf("slippage must be between 0 and 100, got %s", pyFloat(pct))
	}
	return nil
}

// minAmount applies a slippage tolerance in percent: floor(v * (100-pct) / 100).
func minAmount(v *big.Int, pct float64) *big.Int {
	keep := decimal.NewFromInt(100).Sub(decimal.NewFromFloat(pct))
	return decimal.NewFromBigInt(v, 0).Mul(keep).Shift(-2).Truncate(0).BigInt()
}

// fixed renders base units with a fixed number of places, rounding half to
// even like Python's Decimal formatting.
func fixed(v *big.Int, decimals uint8, places int32) string {
	return decimal.NewFromBigInt(v, -int32(decimals)).StringFixedBank(places)
}

// feePct renders a fee tier in percent ("0.3", "1").
func feePct(fee int64) string {
	return decimal.New(fee, -4).String()
}

// pyFloat renders a float like Python's str() for ordinary values
// ("0.5", "100.0").
func pyFloat(f float64) string {
	s := strconv.FormatFloat(f, 'f', -1, 64)
	if !strings.Contains(s, ".") {
		s += ".0"
	}
	return s
}

// fullRange returns the widest ticks on a spacing.
func fullRange(spacing int64) (lower, upper int64) {
	upper = maxTick / spacing * spacing
	return -upper, upper
}

// sortPair orders two addresses the way pools order their tokens.
func sortPair(a, b common.Address) bool {
	return bytes.Compare(a[:], b[:]) < 0
}

// deadline is ten minutes from now.
func deadline() *big.Int {
	return big.NewInt(time.Now().Add(10 * time.Minute).Unix())
}

// forEach runs fn for 0..n-1 with bounded concurrency; the first error
// cancels the others and is returned.
func forEach(ctx context.Context, n int, fn func(ctx context.Context, i int) error) error {
	g, ctx := errgroup.WithContext(ctx)
	g.SetLimit(readConcurrency)
	for i := range n {
		g.Go(func() error { return fn(ctx, i) })
	}
	return g.Wait()
}

// parallel runs fns concurrently; the first error cancels the others and
// is returned.
func parallel(ctx context.Context, fns ...func(ctx context.Context) error) error {
	return forEach(ctx, len(fns), func(ctx context.Context, i int) error { return fns[i](ctx) })
}
