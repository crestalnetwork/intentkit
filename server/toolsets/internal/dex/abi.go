package dex

import (
	"math/big"
	"strconv"

	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"

	"github.com/crestalnetwork/intentkit/server/wallets"
)

// Uniswap V3 style contracts (Uniswap, PancakeSwap): pools keyed by fee
// tier (uint24). QuoterV2, SwapRouter02 / SmartRouter, the
// NonfungiblePositionManager and the factory.
var (
	v3QuoterABI = wallets.MustABI(`[{"type":"function","name":"quoteExactInputSingle","stateMutability":"nonpayable",
"inputs":[{"name":"params","type":"tuple","components":[{"name":"tokenIn","type":"address"},{"name":"tokenOut","type":"address"},
{"name":"amountIn","type":"uint256"},{"name":"fee","type":"uint24"},{"name":"sqrtPriceLimitX96","type":"uint160"}]}],
"outputs":[{"name":"amountOut","type":"uint256"},{"name":"sqrtPriceX96After","type":"uint160"},
{"name":"initializedTicksCrossed","type":"uint32"},{"name":"gasEstimate","type":"uint256"}]}]`)

	v3RouterABI = wallets.MustABI(`[{"type":"function","name":"exactInputSingle","stateMutability":"payable",
"inputs":[{"name":"params","type":"tuple","components":[{"name":"tokenIn","type":"address"},{"name":"tokenOut","type":"address"},
{"name":"fee","type":"uint24"},{"name":"recipient","type":"address"},{"name":"amountIn","type":"uint256"},
{"name":"amountOutMinimum","type":"uint256"},{"name":"sqrtPriceLimitX96","type":"uint160"}]}],
"outputs":[{"name":"amountOut","type":"uint256"}]}]`)

	v3FactoryABI = wallets.MustABI(`[{"type":"function","name":"getPool","stateMutability":"view",
"inputs":[{"name":"tokenA","type":"address"},{"name":"tokenB","type":"address"},{"name":"fee","type":"uint24"}],
"outputs":[{"name":"pool","type":"address"}]}]`)

	v3PositionManagerABI = wallets.MustABI(`[
{"type":"function","name":"mint","stateMutability":"payable","inputs":[{"name":"params","type":"tuple","components":[
{"name":"token0","type":"address"},{"name":"token1","type":"address"},{"name":"fee","type":"uint24"},
{"name":"tickLower","type":"int24"},{"name":"tickUpper","type":"int24"},{"name":"amount0Desired","type":"uint256"},
{"name":"amount1Desired","type":"uint256"},{"name":"amount0Min","type":"uint256"},{"name":"amount1Min","type":"uint256"},
{"name":"recipient","type":"address"},{"name":"deadline","type":"uint256"}]}],
"outputs":[{"name":"tokenId","type":"uint256"},{"name":"liquidity","type":"uint128"},{"name":"amount0","type":"uint256"},{"name":"amount1","type":"uint256"}]},
` + positionManagerCommon + `,
{"type":"function","name":"positions","stateMutability":"view","inputs":[{"name":"tokenId","type":"uint256"}],
"outputs":[{"name":"nonce","type":"uint96"},{"name":"operator","type":"address"},{"name":"token0","type":"address"},
{"name":"token1","type":"address"},{"name":"fee","type":"uint24"},{"name":"tickLower","type":"int24"},{"name":"tickUpper","type":"int24"},
{"name":"liquidity","type":"uint128"},{"name":"feeGrowthInside0LastX128","type":"uint256"},{"name":"feeGrowthInside1LastX128","type":"uint256"},
{"name":"tokensOwed0","type":"uint128"},{"name":"tokensOwed1","type":"uint128"}]}]`)
)

// Aerodrome Slipstream contracts: pools keyed by tick spacing (int24); the
// router takes a deadline and mint can create the pool (sqrtPriceX96).
var (
	clQuoterABI = wallets.MustABI(`[{"type":"function","name":"quoteExactInputSingle","stateMutability":"nonpayable",
"inputs":[{"name":"params","type":"tuple","components":[{"name":"tokenIn","type":"address"},{"name":"tokenOut","type":"address"},
{"name":"amountIn","type":"uint256"},{"name":"tickSpacing","type":"int24"},{"name":"sqrtPriceLimitX96","type":"uint160"}]}],
"outputs":[{"name":"amountOut","type":"uint256"},{"name":"sqrtPriceX96After","type":"uint160"},
{"name":"initializedTicksCrossed","type":"uint32"},{"name":"gasEstimate","type":"uint256"}]}]`)

	clRouterABI = wallets.MustABI(`[{"type":"function","name":"exactInputSingle","stateMutability":"payable",
"inputs":[{"name":"params","type":"tuple","components":[{"name":"tokenIn","type":"address"},{"name":"tokenOut","type":"address"},
{"name":"tickSpacing","type":"int24"},{"name":"recipient","type":"address"},{"name":"deadline","type":"uint256"},
{"name":"amountIn","type":"uint256"},{"name":"amountOutMinimum","type":"uint256"},{"name":"sqrtPriceLimitX96","type":"uint160"}]}],
"outputs":[{"name":"amountOut","type":"uint256"}]}]`)

	clFactoryABI = wallets.MustABI(`[{"type":"function","name":"getPool","stateMutability":"view",
"inputs":[{"name":"tokenA","type":"address"},{"name":"tokenB","type":"address"},{"name":"tickSpacing","type":"int24"}],
"outputs":[{"name":"pool","type":"address"}]}]`)

	clPositionManagerABI = wallets.MustABI(`[
{"type":"function","name":"mint","stateMutability":"payable","inputs":[{"name":"params","type":"tuple","components":[
{"name":"token0","type":"address"},{"name":"token1","type":"address"},{"name":"tickSpacing","type":"int24"},
{"name":"tickLower","type":"int24"},{"name":"tickUpper","type":"int24"},{"name":"amount0Desired","type":"uint256"},
{"name":"amount1Desired","type":"uint256"},{"name":"amount0Min","type":"uint256"},{"name":"amount1Min","type":"uint256"},
{"name":"recipient","type":"address"},{"name":"deadline","type":"uint256"},{"name":"sqrtPriceX96","type":"uint160"}]}],
"outputs":[{"name":"tokenId","type":"uint256"},{"name":"liquidity","type":"uint128"},{"name":"amount0","type":"uint256"},{"name":"amount1","type":"uint256"}]},
` + positionManagerCommon + `,
{"type":"function","name":"positions","stateMutability":"view","inputs":[{"name":"tokenId","type":"uint256"}],
"outputs":[{"name":"nonce","type":"uint96"},{"name":"operator","type":"address"},{"name":"token0","type":"address"},
{"name":"token1","type":"address"},{"name":"tickSpacing","type":"int24"},{"name":"tickLower","type":"int24"},{"name":"tickUpper","type":"int24"},
{"name":"liquidity","type":"uint128"},{"name":"feeGrowthInside0LastX128","type":"uint256"},{"name":"feeGrowthInside1LastX128","type":"uint256"},
{"name":"tokensOwed0","type":"uint128"},{"name":"tokensOwed1","type":"uint128"}]}]`)
)

// positionManagerCommon are the position manager methods both flavors
// share (same signatures).
const positionManagerCommon = `
{"type":"function","name":"decreaseLiquidity","stateMutability":"payable","inputs":[{"name":"params","type":"tuple","components":[
{"name":"tokenId","type":"uint256"},{"name":"liquidity","type":"uint128"},{"name":"amount0Min","type":"uint256"},
{"name":"amount1Min","type":"uint256"},{"name":"deadline","type":"uint256"}]}],
"outputs":[{"name":"amount0","type":"uint256"},{"name":"amount1","type":"uint256"}]},
{"type":"function","name":"collect","stateMutability":"payable","inputs":[{"name":"params","type":"tuple","components":[
{"name":"tokenId","type":"uint256"},{"name":"recipient","type":"address"},{"name":"amount0Max","type":"uint128"},
{"name":"amount1Max","type":"uint128"}]}],
"outputs":[{"name":"amount0","type":"uint256"},{"name":"amount1","type":"uint256"}]},
{"type":"function","name":"burn","stateMutability":"payable","inputs":[{"name":"tokenId","type":"uint256"}],"outputs":[]},
{"type":"function","name":"balanceOf","stateMutability":"view","inputs":[{"name":"owner","type":"address"}],"outputs":[{"name":"","type":"uint256"}]},
{"type":"function","name":"tokenOfOwnerByIndex","stateMutability":"view","inputs":[{"name":"owner","type":"address"},
{"name":"index","type":"uint256"}],"outputs":[{"name":"","type":"uint256"}]},
{"type":"function","name":"approve","stateMutability":"nonpayable","inputs":[{"name":"spender","type":"address"},
{"name":"tokenId","type":"uint256"}],"outputs":[]},
{"type":"function","name":"safeTransferFrom","stateMutability":"nonpayable","inputs":[{"name":"from","type":"address"},
{"name":"to","type":"address"},{"name":"tokenId","type":"uint256"}],"outputs":[]}`

// PositionManagerABI holds the position manager methods both pool kinds
// share, such as approve and safeTransferFrom of the position NFTs.
var PositionManagerABI = wallets.MustABI("[" + positionManagerCommon + "]")

// wethABI wraps native gas tokens.
var wethABI = wallets.MustABI(`[{"type":"function","name":"deposit","stateMutability":"payable","inputs":[],"outputs":[]}]`)

// PoolKind is how a DEX keys the pools of a token pair. It carries the
// ABIs, call encoders and labels whose shape depends on that key.
type PoolKind struct {
	// name names the key in messages.
	name string
	// label describes a key inside parentheses: "0.3%", "tick spacing: 100".
	label func(key int64) string
	// line is the key line of a quote.
	line                func(key int64) string
	quoter, factory, pm abi.ABI
	quote               func(in, out common.Address, amount, key *big.Int) []byte
	swap                func(in, out common.Address, key *big.Int, to common.Address, amount, minOut *big.Int) []byte
	mint                func(m mintArgs) []byte
}

// mintArgs are the fields of a position mint.
type mintArgs struct {
	token0, token1               common.Address
	key, tickLower, tickUpper    *big.Int
	amount0, amount1, min0, min1 *big.Int
	recipient                    common.Address
	deadline                     *big.Int
}

// zero is a shared zero value for sqrtPriceLimitX96 / sqrtPriceX96; never
// modified.
var zero = new(big.Int)

// Pack encodes a call with a constant ABI and well-typed arguments, so a
// failure is a programming error.
func Pack(a abi.ABI, method string, args ...any) []byte {
	data, err := a.Pack(method, args...)
	if err != nil {
		panic("dex: encode " + method + ": " + err.Error())
	}
	return data
}

// FeeTier pools are keyed by fee in hundredths of a bip (Uniswap V3 and
// its forks).
var FeeTier = &PoolKind{
	name:   "fee tier",
	label:  func(key int64) string { return feePct(key) + "%" },
	line:   func(key int64) string { return "Fee tier: " + feePct(key) + "%" },
	quoter: v3QuoterABI, factory: v3FactoryABI, pm: v3PositionManagerABI,
	quote: func(in, out common.Address, amount, key *big.Int) []byte {
		return Pack(v3QuoterABI, "quoteExactInputSingle", struct {
			TokenIn, TokenOut                common.Address
			AmountIn, Fee, SqrtPriceLimitX96 *big.Int
		}{in, out, amount, key, zero})
	},
	swap: func(in, out common.Address, key *big.Int, to common.Address, amount, minOut *big.Int) []byte {
		return Pack(v3RouterABI, "exactInputSingle", struct {
			TokenIn, TokenOut                             common.Address
			Fee                                           *big.Int
			Recipient                                     common.Address
			AmountIn, AmountOutMinimum, SqrtPriceLimitX96 *big.Int
		}{in, out, key, to, amount, minOut, zero})
	},
	mint: func(m mintArgs) []byte {
		return Pack(v3PositionManagerABI, "mint", struct {
			Token0, Token1                                                                    common.Address
			Fee, TickLower, TickUpper, Amount0Desired, Amount1Desired, Amount0Min, Amount1Min *big.Int
			Recipient                                                                         common.Address
			Deadline                                                                          *big.Int
		}{m.token0, m.token1, m.key, m.tickLower, m.tickUpper, m.amount0, m.amount1, m.min0, m.min1, m.recipient, m.deadline})
	},
}

// TickSpacing pools are keyed by tick spacing (Aerodrome Slipstream); the
// router takes a deadline and mint can create the pool.
var TickSpacing = &PoolKind{
	name:   "tick spacing",
	label:  func(key int64) string { return "tick spacing: " + strconv.FormatInt(key, 10) },
	line:   func(key int64) string { return "Tick spacing: " + strconv.FormatInt(key, 10) },
	quoter: clQuoterABI, factory: clFactoryABI, pm: clPositionManagerABI,
	quote: func(in, out common.Address, amount, key *big.Int) []byte {
		return Pack(clQuoterABI, "quoteExactInputSingle", struct {
			TokenIn, TokenOut                        common.Address
			AmountIn, TickSpacing, SqrtPriceLimitX96 *big.Int
		}{in, out, amount, key, zero})
	},
	swap: func(in, out common.Address, key *big.Int, to common.Address, amount, minOut *big.Int) []byte {
		return Pack(clRouterABI, "exactInputSingle", struct {
			TokenIn, TokenOut                                       common.Address
			TickSpacing                                             *big.Int
			Recipient                                               common.Address
			Deadline, AmountIn, AmountOutMinimum, SqrtPriceLimitX96 *big.Int
		}{in, out, key, to, deadline(), amount, minOut, zero})
	},
	mint: func(m mintArgs) []byte {
		return Pack(clPositionManagerABI, "mint", struct {
			Token0, Token1                                                                            common.Address
			TickSpacing, TickLower, TickUpper, Amount0Desired, Amount1Desired, Amount0Min, Amount1Min *big.Int
			Recipient                                                                                 common.Address
			Deadline, SqrtPriceX96                                                                    *big.Int
		}{m.token0, m.token1, m.key, m.tickLower, m.tickUpper, m.amount0, m.amount1, m.min0, m.min1, m.recipient, m.deadline, zero})
	},
}
