package dex

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"strconv"
	"strings"

	"github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"
	"github.com/shopspring/decimal"

	"github.com/crestalnetwork/intentkit/server/toolsets/internal/lending"
	"github.com/crestalnetwork/intentkit/server/wallets"
)

// maxUint128 collects everything owed to a position.
var maxUint128 = new(big.Int).Sub(new(big.Int).Lsh(big.NewInt(1), 128), big.NewInt(1))

// AddRequest mints a full-range position.
type AddRequest struct {
	TokenA, TokenB, AmountA, AmountB string
	// Key is the pool's fee tier or tick spacing.
	Key int64
	// Slippage tolerance in percent, applied to both amounts.
	Slippage float64
}

// RemoveRequest withdraws liquidity from a position.
type RemoveRequest struct {
	TokenID int64
	// Percentage of the position's liquidity to remove (1-100).
	Percentage float64
	// Slippage, when set, bounds the withdrawn amounts by a simulation of
	// the withdrawal; nil accepts any amounts.
	Slippage *float64
}

// AddLiquidity mints a full-range position, wrapping a native side first,
// and stakes it in the protocol's farm when it has one.
func (p *Protocol) AddLiquidity(ctx context.Context, w wallets.Wallet, st Store, r AddRequest) (string, error) {
	d, err := p.deployment(w.Network().ID)
	if err != nil {
		return "", err
	}
	spacing, ok := p.tickSpacing(r.Key)
	if !ok {
		return "", p.invalidKey(r.Key)
	}
	if err := checkSlippage(r.Slippage); err != nil {
		return "", err
	}
	a, err := resolveToken(r.TokenA, d)
	if err != nil {
		return "", err
	}
	b, err := resolveToken(r.TokenB, d)
	if err != nil {
		return "", err
	}
	// Pools order their tokens by address.
	t0, t1, amount0, amount1 := a, b, r.AmountA, r.AmountB
	if !sortPair(a.addr, b.addr) {
		t0, t1, amount0, amount1 = b, a, r.AmountB, r.AmountA
	}
	key := big.NewInt(r.Key)
	var meta []lending.Token
	var pool common.Address
	err = parallel(ctx,
		func(ctx context.Context) (err error) {
			meta, err = reader{c: w.Client(), chainID: w.Network().ChainID, d: d}.tokens(ctx, true, t0.addr, t1.addr)
			return err
		},
		func(ctx context.Context) error {
			out, err := wallets.Call(ctx, w.Client(), d.Factory, p.Kind.factory, "getPool", t0.addr, t1.addr, key)
			if err == nil {
				pool = out[0].(common.Address)
			}
			return err
		},
	)
	if err != nil {
		return "", err
	}
	amt0, err := parseAmount(amount0, meta[0].Decimals)
	if err != nil {
		return "", err
	}
	amt1, err := parseAmount(amount1, meta[1].Decimals)
	if err != nil {
		return "", err
	}
	if pool == (common.Address{}) {
		return "", fmt.Errorf("no pool exists for this pair with %s %d", p.Kind.name, r.Key)
	}

	if t0.native || t1.native {
		native := amt0
		if t1.native {
			native = amt1
		}
		if err := wrapNative(ctx, w, d.Wrapped, native); err != nil {
			return "", err
		}
	}
	if err := lending.EnsureAllowance(ctx, w, t0.addr, d.PositionManager, amt0); err != nil {
		return "", err
	}
	if err := lending.EnsureAllowance(ctx, w, t1.addr, d.PositionManager, amt1); err != nil {
		return "", err
	}

	lower, upper := fullRange(spacing)
	data := p.Kind.mint(mintArgs{
		token0: t0.addr, token1: t1.addr, key: key, tickLower: big.NewInt(lower), tickUpper: big.NewInt(upper),
		amount0: amt0, amount1: amt1, min0: minAmount(amt0, r.Slippage), min1: minAmount(amt1, r.Slippage),
		recipient: w.Address(), deadline: deadline(),
	})
	h, receipt, err := Transact(ctx, w, d.PositionManager, nil, data, "mint transaction")
	if err != nil {
		return "", err
	}
	tokenID := mintedTokenID(receipt, d.PositionManager)

	var farming string
	if p.Farm != nil {
		farming = p.stake(ctx, w, d, st, tokenID, pool)
	}
	sym0, sym1 := meta[0].Symbol, meta[1].Symbol
	id := "unknown"
	if tokenID != nil {
		id = tokenID.String()
	}
	lines := []string{
		"**Liquidity Added**",
		"Position ID: " + id,
		fmt.Sprintf("Pool: %s/%s (%s)", sym0, sym1, p.Kind.label(r.Key)),
		fmt.Sprintf("Deposited: %s %s, %s %s", fixed(amt0, meta[0].Decimals, 8), sym0, fixed(amt1, meta[1].Decimals, 8), sym1),
		fmt.Sprintf("Range: Full range [%d, %d]", lower, upper),
	}
	if p.Farm != nil {
		lines = append(lines, "Farming: "+farming)
	}
	lines = append(lines, "Tx: "+w.Network().TxURL(h))
	return strings.Join(lines, "\n"), nil
}

// RemoveLiquidity unstakes a position from the farm when staked, removes
// a share of its liquidity, collects the tokens and fees and burns the NFT
// when emptied.
func (p *Protocol) RemoveLiquidity(ctx context.Context, w wallets.Wallet, st Store, r RemoveRequest) (string, error) {
	d, err := p.deployment(w.Network().ID)
	if err != nil {
		return "", err
	}
	if r.Percentage < 1 || r.Percentage > 100 {
		return "", errors.New("percentage must be between 1 and 100")
	}
	if r.Slippage != nil {
		if err := checkSlippage(*r.Slippage); err != nil {
			return "", err
		}
	}
	if r.TokenID <= 0 {
		return "", errors.New("token_id must be a positive position ID")
	}
	tokenID := big.NewInt(r.TokenID)

	// The position's tokens, key and liquidity do not change when it
	// leaves the farm, so it is read while unstaking (which a failed read
	// must not interrupt).
	var pos position
	var posErr error
	read := make(chan struct{})
	go func() {
		defer close(read)
		pos, posErr = p.readPosition(ctx, w.Client(), d, tokenID)
	}()
	var staked bool
	var reward *big.Int
	if p.Farm != nil {
		staked, reward, err = p.unstake(ctx, w, d, st, tokenID)
	}
	<-read
	if err != nil {
		return "", err
	}
	if posErr != nil {
		return "", posErr
	}
	if pos.liquidity.Sign() == 0 {
		return "", fmt.Errorf("position %d has no liquidity to remove", r.TokenID)
	}
	full := r.Percentage == 100
	liquidity := pos.liquidity
	if !full {
		liquidity = decimal.NewFromBigInt(pos.liquidity, 0).Mul(decimal.NewFromFloat(r.Percentage)).Shift(-2).Truncate(0).BigInt()
		if liquidity.Sign() == 0 {
			return "", fmt.Errorf("%s%% of position %d's liquidity rounds to zero", decimalPercent(r.Percentage), r.TokenID)
		}
	}

	pm := p.Kind.pm
	// Symbols are only displayed: read them while the transactions run.
	symbols := make(chan []lending.Token, 1)
	go func() {
		meta, _ := reader{c: w.Client(), chainID: w.Network().ChainID, d: d}.tokens(ctx, false, pos.token0, pos.token1)
		symbols <- meta
	}()
	min0, min1 := new(big.Int), new(big.Int)
	if r.Slippage != nil {
		if min0, min1, err = simulateDecrease(ctx, w, d, pm, tokenID, liquidity); err != nil {
			return "", err
		}
		min0, min1 = minAmount(min0, *r.Slippage), minAmount(min1, *r.Slippage)
	}
	decrease := Pack(pm, "decreaseLiquidity", decreaseParams{tokenID, liquidity, min0, min1, deadline()})
	if _, _, err := Transact(ctx, w, d.PositionManager, nil, decrease, "decrease liquidity"); err != nil {
		return "", err
	}
	collect := Pack(pm, "collect", collectParams{tokenID, w.Address(), maxUint128, maxUint128})
	h, _, err := Transact(ctx, w, d.PositionManager, nil, collect, "collect")
	if err != nil {
		return "", err
	}
	// Burning the emptied NFT is best effort: the tokens are already out.
	burned := false
	if full {
		_, _, err := Transact(ctx, w, d.PositionManager, nil, Pack(pm, "burn", tokenID), "burn")
		burned = err == nil
	}

	meta := <-symbols
	sym0, sym1 := meta[0].Symbol, meta[1].Symbol
	lines := []string{
		"**Liquidity Removed**",
		"Position ID: " + strconv.FormatInt(r.TokenID, 10),
		fmt.Sprintf("Pool: %s/%s (%s)", sym0, sym1, p.Kind.label(pos.key)),
		fmt.Sprintf("Removed: %s%% of liquidity", decimalPercent(r.Percentage)),
	}
	if staked {
		lines = append(lines, fmt.Sprintf("%s rewards harvested: %s", p.Farm.Reward(), wallets.FormatUnits(reward, 18)))
	}
	if burned {
		lines = append(lines, "NFT burned: Yes")
	}
	lines = append(lines, "Tx: "+w.Network().TxURL(h))
	return strings.Join(lines, "\n"), nil
}

// decreaseParams and collectParams are the position manager's call
// tuples.
type decreaseParams struct {
	TokenID                                     *big.Int `abi:"tokenId"`
	Liquidity, Amount0Min, Amount1Min, Deadline *big.Int
}

type collectParams struct {
	TokenID                *big.Int `abi:"tokenId"`
	Recipient              common.Address
	Amount0Max, Amount1Max *big.Int
}

// simulateDecrease returns what removing liquidity would pay out now, by
// calling decreaseLiquidity as the wallet without sending it.
func simulateDecrease(ctx context.Context, w wallets.Wallet, d *Deployment, pm abi.ABI, tokenID, liquidity *big.Int) (*big.Int, *big.Int, error) {
	data := Pack(pm, "decreaseLiquidity", decreaseParams{tokenID, liquidity, new(big.Int), new(big.Int), deadline()})
	raw, err := w.Client().CallContract(ctx, ethereum.CallMsg{From: w.Address(), To: &d.PositionManager, Data: data}, nil)
	if err != nil {
		return nil, nil, fmt.Errorf("simulate decrease liquidity: %w", err)
	}
	out, err := pm.Unpack("decreaseLiquidity", raw)
	if err != nil {
		return nil, nil, fmt.Errorf("simulate decrease liquidity: %w", err)
	}
	return out[0].(*big.Int), out[1].(*big.Int), nil
}
