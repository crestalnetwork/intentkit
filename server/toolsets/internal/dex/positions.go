package dex

import (
	"context"
	"fmt"
	"math/big"
	"slices"
	"strings"

	"github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/common"

	"github.com/crestalnetwork/intentkit/server/toolsets/internal/lending"
	"github.com/crestalnetwork/intentkit/server/wallets"
)

// position is a liquidity position NFT.
type position struct {
	id                        *big.Int
	token0, token1            common.Address
	key, tickLower, tickUpper int64
	liquidity, owed0, owed1   *big.Int
	// pending is the farm reward of a staked position, nil when not staked.
	pending *big.Int
}

// empty reports a position with nothing left in it.
func (p position) empty() bool {
	return p.liquidity.Sign() == 0 && p.owed0.Sign() == 0 && p.owed1.Sign() == 0
}

func (p *Protocol) readPosition(ctx context.Context, c ethereum.ContractCaller, d *Deployment, id *big.Int) (position, error) {
	out, err := wallets.Call(ctx, c, d.PositionManager, p.Kind.pm, "positions", id)
	if err != nil {
		return position{}, fmt.Errorf("read position %s: %w", id, err)
	}
	i64 := func(v any) int64 { return v.(*big.Int).Int64() }
	return position{
		id: id, token0: out[2].(common.Address), token1: out[3].(common.Address),
		key: i64(out[4]), tickLower: i64(out[5]), tickUpper: i64(out[6]),
		liquidity: out[7].(*big.Int), owed0: out[10].(*big.Int), owed1: out[11].(*big.Int),
	}, nil
}

// Positions lists owner's positions: the NFTs it holds, then the ones it
// staked in the farm. Empty positions are left out.
func (p *Protocol) Positions(ctx context.Context, c ethereum.ContractCaller, n *wallets.Network, owner common.Address, st Store) (string, error) {
	d, err := p.deployment(n.ID)
	if err != nil {
		return "", err
	}
	// Held and staked positions are read concurrently; staked ones that
	// fail to read are skipped, held ones fail the listing.
	var held, staked []position
	err = parallel(ctx,
		func(ctx context.Context) (err error) { held, err = p.heldPositions(ctx, c, d, owner); return err },
		func(ctx context.Context) error {
			if p.Farm != nil {
				staked = p.stakedPositions(ctx, c, d, st, owner)
			}
			return nil
		},
	)
	if err != nil {
		return "", fmt.Errorf("failed to get positions: %w", err)
	}

	var list []position
	for _, pos := range append(held, staked...) {
		if pos.id != nil && !pos.empty() {
			list = append(list, pos)
		}
	}
	if len(list) == 0 {
		return fmt.Sprintf("No active %s liquidity positions found.", p.Name), nil
	}
	// Distinct tokens only: positions often share a pair.
	var tokens []common.Address
	for _, pos := range list {
		for _, t := range []common.Address{pos.token0, pos.token1} {
			if !slices.Contains(tokens, t) {
				tokens = append(tokens, t)
			}
		}
	}
	metas, _ := reader{c: c, chainID: n.ChainID, d: d}.tokens(ctx, false, tokens...)
	meta := make(map[common.Address]lending.Token, len(tokens))
	for i, t := range tokens {
		meta[t] = metas[i]
	}
	entries := make([]string, len(list))
	for i, pos := range list {
		entries[i] = p.formatPosition(pos, meta)
	}
	return fmt.Sprintf("**%s Positions** (%d found)\n\n", p.Name, len(entries)) + strings.Join(entries, "\n---\n"), nil
}

// formatPosition renders a position with its tokens' metadata.
func (p *Protocol) formatPosition(pos position, meta map[common.Address]lending.Token) string {
	m0, m1 := meta[pos.token0], meta[pos.token1]
	lines := []string{
		fmt.Sprintf("**Position #%s**", pos.id),
		fmt.Sprintf("Pool: %s/%s (%s)", m0.Symbol, m1.Symbol, p.Kind.label(pos.key)),
		fmt.Sprintf("Tick range: [%d, %d]", pos.tickLower, pos.tickUpper),
		fmt.Sprintf("Liquidity: %s", pos.liquidity),
		fmt.Sprintf("Uncollected fees: %s %s, %s %s", fixed(pos.owed0, m0.Decimals, 8), m0.Symbol, fixed(pos.owed1, m1.Decimals, 8), m1.Symbol),
	}
	if p.Farm != nil {
		if pos.pending != nil {
			lines = append(lines, fmt.Sprintf("Farming: Staked | Pending %s: %s", p.Farm.Reward(), fixed(pos.pending, 18, 6)))
		} else {
			lines = append(lines, "Farming: Not staked")
		}
	}
	return strings.Join(lines, "\n")
}

// heldPositions reads the positions owner holds (up to maxPositions).
func (p *Protocol) heldPositions(ctx context.Context, c ethereum.ContractCaller, d *Deployment, owner common.Address) ([]position, error) {
	out, err := wallets.Call(ctx, c, d.PositionManager, p.Kind.pm, "balanceOf", owner)
	if err != nil {
		return nil, err
	}
	count := maxPositions
	if bal := out[0].(*big.Int); bal.Cmp(big.NewInt(maxPositions)) < 0 {
		count = int(bal.Int64())
	}
	held := make([]position, count)
	err = forEach(ctx, count, func(ctx context.Context, i int) error {
		out, err := wallets.Call(ctx, c, d.PositionManager, p.Kind.pm, "tokenOfOwnerByIndex", owner, big.NewInt(int64(i)))
		if err != nil {
			return err
		}
		held[i], err = p.readPosition(ctx, c, d, out[0].(*big.Int))
		return err
	})
	return held, err
}
