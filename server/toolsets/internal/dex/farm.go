package dex

import (
	"context"
	"math/big"
	"slices"
	"strconv"
	"strings"

	"github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/common"

	"github.com/crestalnetwork/intentkit/server/wallets"
)

// stakedList is the tool data listing the positions a wallet staked
// through a toolset, in the Python tools' layout so their data stays
// readable. Farm contracts are not enumerable by owner, so this list is how
// listings find staked positions; entries are always re-checked on chain.
type stakedList struct {
	TokenIDs []int64 `json:"token_ids"`
	// Holders maps token ids to the contract holding them (the Python
	// Aerodrome tools named it after gauges).
	Holders map[string]string `json:"gauges,omitempty"`
}

// StakedKey is the tool-data key of a wallet's staked position list.
func StakedKey(wallet common.Address) string {
	return "staked_token_ids:" + strings.ToLower(wallet.Hex())
}

func (p *Protocol) loadStaked(ctx context.Context, st Store, wallet common.Address) (stakedList, error) {
	var l stakedList
	_, err := st.Get(ctx, p.StakedTool, StakedKey(wallet), &l)
	return l, err
}

// saveStaked writes a wallet's list, deleting it once empty.
func (p *Protocol) saveStaked(ctx context.Context, st Store, wallet common.Address, l stakedList) error {
	if len(l.TokenIDs) == 0 {
		return st.Delete(ctx, p.StakedTool, StakedKey(wallet))
	}
	return st.Save(ctx, p.StakedTool, StakedKey(wallet), l)
}

func (l stakedList) holder(id int64) common.Address {
	return common.HexToAddress(l.Holders[strconv.FormatInt(id, 10)])
}

// stake stakes a new position in the farm and records it.
func (p *Protocol) stake(ctx context.Context, w wallets.Wallet, d *Deployment, st Store, tokenID *big.Int, pool common.Address) string {
	holder, status := p.Farm.Stake(ctx, w, d, tokenID, pool)
	if holder == (common.Address{}) {
		return status
	}
	l, err := p.loadStaked(ctx, st, w.Address())
	if err == nil {
		if id := tokenID.Int64(); !slices.Contains(l.TokenIDs, id) {
			l.TokenIDs = append(l.TokenIDs, id)
		}
		if l.Holders == nil {
			l.Holders = map[string]string{}
		}
		l.Holders[tokenID.String()] = holder.Hex()
		err = p.saveStaked(ctx, st, w.Address(), l)
	}
	if err != nil {
		// Unlisted, the position is missing from listings and, for gauges,
		// cannot be unstaked by the tools.
		return status + " (not recorded: " + err.Error() + ")"
	}
	return status
}

// forget drops a position from the wallet's list. A stale entry is
// harmless (listings re-check on chain), so this is best effort.
func (p *Protocol) forget(ctx context.Context, st Store, wallet common.Address, l stakedList, id int64) {
	if !slices.Contains(l.TokenIDs, id) {
		return
	}
	l.TokenIDs = slices.DeleteFunc(l.TokenIDs, func(v int64) bool { return v == id })
	delete(l.Holders, strconv.FormatInt(id, 10))
	_ = p.saveStaked(ctx, st, wallet, l)
}

// unstake withdraws a position the wallet staked, returning the reward it
// paid out; false when the position is not staked.
func (p *Protocol) unstake(ctx context.Context, w wallets.Wallet, d *Deployment, st Store, tokenID *big.Int) (bool, *big.Int, error) {
	l, err := p.loadStaked(ctx, st, w.Address())
	if err != nil {
		return false, nil, err
	}
	id := tokenID.Int64()
	holder := l.holder(id)
	reward, staked := p.Farm.Pending(ctx, w.Client(), d, holder, w.Address(), tokenID)
	if !staked {
		p.forget(ctx, st, w.Address(), l, id) // withdrawn elsewhere
		return false, nil, nil
	}
	if err := p.Farm.Withdraw(ctx, w, d, holder, tokenID); err != nil {
		return true, nil, err
	}
	p.forget(ctx, st, w.Address(), l, id)
	return true, reward, nil
}

// stakedPositions reads the listed positions owner still has staked.
func (p *Protocol) stakedPositions(ctx context.Context, c ethereum.ContractCaller, d *Deployment, st Store, owner common.Address) []position {
	l, err := p.loadStaked(ctx, st, owner)
	if err != nil {
		return nil
	}
	ids := l.TokenIDs[:min(len(l.TokenIDs), maxPositions)]
	found := make([]position, len(ids))
	_ = forEach(ctx, len(ids), func(ctx context.Context, i int) error {
		id := big.NewInt(ids[i])
		var pending *big.Int
		var staked bool
		var pos position
		var posErr error
		_ = parallel(ctx,
			func(ctx context.Context) error {
				pending, staked = p.Farm.Pending(ctx, c, d, l.holder(ids[i]), owner, id)
				return nil
			},
			func(ctx context.Context) error { pos, posErr = p.readPosition(ctx, c, d, id); return nil },
		)
		// Positions no longer staked or that fail to read are skipped.
		if staked && posErr == nil {
			pos.pending = pending
			found[i] = pos
		}
		return nil
	})
	return slices.DeleteFunc(found, func(pos position) bool { return pos.id == nil })
}
