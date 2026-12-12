package aerodrome

import (
	"context"
	"math/big"

	"github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/common"

	"github.com/crestalnetwork/intentkit/server/toolsets/internal/dex"
	"github.com/crestalnetwork/intentkit/server/wallets"
)

var (
	voterABI = wallets.MustABI(`[{"type":"function","name":"gauges","stateMutability":"view",
"inputs":[{"name":"pool","type":"address"}],"outputs":[{"name":"gauge","type":"address"}]}]`)

	gaugeABI = wallets.MustABI(`[
{"type":"function","name":"deposit","stateMutability":"nonpayable","inputs":[{"name":"tokenId","type":"uint256"}],"outputs":[]},
{"type":"function","name":"withdraw","stateMutability":"nonpayable","inputs":[{"name":"tokenId","type":"uint256"}],"outputs":[]},
{"type":"function","name":"earned","stateMutability":"view","inputs":[{"name":"account","type":"address"},
{"name":"tokenId","type":"uint256"}],"outputs":[{"name":"","type":"uint256"}]},
{"type":"function","name":"stakedContains","stateMutability":"view","inputs":[{"name":"depositor","type":"address"},
{"name":"tokenId","type":"uint256"}],"outputs":[{"name":"","type":"bool"}]}]`)
)

// gaugeFarm stakes positions in their pool's CL gauge, found through the
// deployment's Farm (the Voter), for AERO rewards. Gauges are per pool, so
// a position's gauge is known only from the protocol's record.
type gaugeFarm struct{}

func (gaugeFarm) Reward() string { return "AERO" }

// Stake approves the pool's gauge for the position and deposits it.
func (gaugeFarm) Stake(ctx context.Context, w wallets.Wallet, d *dex.Deployment, tokenID *big.Int, pool common.Address) (common.Address, string) {
	var gauge common.Address
	if out, err := wallets.Call(ctx, w.Client(), d.Farm, voterABI, "gauges", pool); err == nil {
		gauge = out[0].(common.Address)
	}
	if tokenID == nil || gauge == (common.Address{}) {
		return common.Address{}, "Not staked (no gauge found)"
	}
	approve := dex.Pack(dex.PositionManagerABI, "approve", gauge, tokenID)
	if _, _, err := dex.Transact(ctx, w, d.PositionManager, nil, approve, "approve gauge"); err != nil {
		return common.Address{}, "Not staked (pool not eligible for gauge)"
	}
	if h, _, err := dex.Transact(ctx, w, gauge, nil, dex.Pack(gaugeABI, "deposit", tokenID), "gauge deposit"); err != nil {
		if h != (common.Hash{}) {
			return common.Address{}, "Not staked (gauge deposit failed)"
		}
		return common.Address{}, "Not staked (pool not eligible for gauge)"
	}
	return gauge, "Staked in gauge for AERO rewards"
}

// Pending checks the recorded gauge still holds owner's position.
func (gaugeFarm) Pending(ctx context.Context, c ethereum.ContractCaller, _ *dex.Deployment, gauge, owner common.Address, tokenID *big.Int) (*big.Int, bool) {
	if gauge == (common.Address{}) {
		return nil, false
	}
	var staked, earned []any
	var stakedErr, earnedErr error
	done := make(chan struct{})
	go func() {
		defer close(done)
		earned, earnedErr = wallets.Call(ctx, c, gauge, gaugeABI, "earned", owner, tokenID)
	}()
	staked, stakedErr = wallets.Call(ctx, c, gauge, gaugeABI, "stakedContains", owner, tokenID)
	<-done
	if stakedErr != nil || !staked[0].(bool) {
		return nil, false
	}
	if earnedErr != nil {
		return new(big.Int), true
	}
	return earned[0].(*big.Int), true
}

// Withdraw takes the position out of its gauge, which pays the earned AERO.
func (gaugeFarm) Withdraw(ctx context.Context, w wallets.Wallet, _ *dex.Deployment, gauge common.Address, tokenID *big.Int) error {
	_, _, err := dex.Transact(ctx, w, gauge, nil, dex.Pack(gaugeABI, "withdraw", tokenID), "gauge unstake")
	return err
}
