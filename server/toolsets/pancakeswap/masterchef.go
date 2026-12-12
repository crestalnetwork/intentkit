package pancakeswap

import (
	"context"
	"math/big"

	"github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/common"

	"github.com/crestalnetwork/intentkit/server/toolsets/internal/dex"
	"github.com/crestalnetwork/intentkit/server/wallets"
)

var masterChefABI = wallets.MustABI(`[
{"type":"function","name":"withdraw","stateMutability":"nonpayable","inputs":[{"name":"_tokenId","type":"uint256"},
{"name":"_to","type":"address"}],"outputs":[{"name":"reward","type":"uint256"}]},
{"type":"function","name":"pendingCake","stateMutability":"view","inputs":[{"name":"_tokenId","type":"uint256"}],
"outputs":[{"name":"reward","type":"uint256"}]},
{"type":"function","name":"userPositionInfos","stateMutability":"view","inputs":[{"name":"_tokenId","type":"uint256"}],
"outputs":[{"name":"liquidity","type":"uint128"},{"name":"boostLiquidity","type":"uint128"},{"name":"tickLower","type":"int24"},
{"name":"tickUpper","type":"int24"},{"name":"rewardGrowthInside","type":"uint256"},{"name":"reward","type":"uint256"},
{"name":"user","type":"address"},{"name":"pid","type":"uint256"},{"name":"boostMultiplier","type":"uint256"}]}]`)

// masterChef stakes positions in PancakeSwap's MasterChef V3 (the
// deployment's Farm) for CAKE rewards.
type masterChef struct{}

func (masterChef) Reward() string { return "CAKE" }

// Stake sends the position NFT to MasterChef, which rejects pools without
// a farm.
func (masterChef) Stake(ctx context.Context, w wallets.Wallet, d *dex.Deployment, tokenID *big.Int, _ common.Address) (common.Address, string) {
	if d.Farm == (common.Address{}) || tokenID == nil {
		return common.Address{}, "Not staked (no farm on this chain)"
	}
	data := dex.Pack(dex.PositionManagerABI, "safeTransferFrom", w.Address(), d.Farm, tokenID)
	if h, _, err := dex.Transact(ctx, w, d.PositionManager, nil, data, "stake"); err != nil {
		if h != (common.Hash{}) {
			return common.Address{}, "Not staked (farm transaction failed)"
		}
		return common.Address{}, "Not staked (pool not eligible for farming)"
	}
	return d.Farm, "Staked in MasterChef V3 farm"
}

// Pending checks MasterChef itself, so positions staked without a record
// are found too.
func (masterChef) Pending(ctx context.Context, c ethereum.ContractCaller, d *dex.Deployment, _, owner common.Address, tokenID *big.Int) (*big.Int, bool) {
	var info, pending []any
	var infoErr, pendingErr error
	done := make(chan struct{})
	go func() {
		defer close(done)
		pending, pendingErr = wallets.Call(ctx, c, d.Farm, masterChefABI, "pendingCake", tokenID)
	}()
	info, infoErr = wallets.Call(ctx, c, d.Farm, masterChefABI, "userPositionInfos", tokenID)
	<-done
	if infoErr != nil || info[6].(common.Address) != owner {
		return nil, false
	}
	if pendingErr != nil {
		return new(big.Int), true
	}
	return pending[0].(*big.Int), true
}

// Withdraw returns the position to the wallet; MasterChef pays the pending
// CAKE with it.
func (masterChef) Withdraw(ctx context.Context, w wallets.Wallet, d *dex.Deployment, _ common.Address, tokenID *big.Int) error {
	_, _, err := dex.Transact(ctx, w, d.Farm, nil, dex.Pack(masterChefABI, "withdraw", tokenID, w.Address()), "unstake")
	return err
}
