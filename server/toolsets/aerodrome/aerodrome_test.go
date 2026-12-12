package aerodrome

import (
	"context"
	"math/big"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/crestalnetwork/intentkit/server/internal/testdb"
	"github.com/crestalnetwork/intentkit/server/models"
	"github.com/crestalnetwork/intentkit/server/tool"
	"github.com/crestalnetwork/intentkit/server/tool/tooltest"
	"github.com/crestalnetwork/intentkit/server/toolsets/internal/dex"
	"github.com/crestalnetwork/intentkit/server/toolsets/internal/dex/dextest"
	"github.com/crestalnetwork/intentkit/server/wallets"
)

// fixture is a simulated chain with the mock DEX registered as the
// Aerodrome deployment (MockDex doubles as the Voter), a funded USDC and a
// WETH/USDC pool at tick spacing 100 whose gauge pays 2.5 AERO.
type fixture struct {
	chain       *dextest.Chain
	d           *dex.Deployment
	usdc        common.Address
	pool, gauge common.Address
	sym0, sym1  string
}

func setup(t *testing.T, env *tool.Env) *fixture {
	c := dextest.New(t, env)
	d := c.Dex(protocol)
	d.Farm = d.Quoter
	f := &fixture{chain: c, d: d, usdc: c.Token("USDC", 6, false), pool: common.HexToAddress("0xAA"),
		gauge: c.Deploy("MockGauge", d.PositionManager, big.NewInt(25e17))}
	f.sym0, f.sym1 = dextest.Ordered(d.Wrapped, f.usdc, "WETH", "USDC")
	c.SetPool(d, d.Wrapped, f.usdc, 100, f.pool)
	c.Exec("MockDex", d.Farm, "setGauge", f.pool, f.gauge)
	c.Mint(f.usdc, big.NewInt(10_000e6))
	return f
}

func TestRegistered(t *testing.T) {
	ts, ok := tool.Get("aerodrome")
	require.True(t, ok)
	assert.Equal(t, "Aerodrome", ts.Title)
	assert.Equal(t, "Swap tokens and manage Slipstream CL liquidity positions on Aerodrome DEX (Base)", ts.Description)
	assert.True(t, ts.Wallet)
	assert.NotEmpty(t, ts.IconData)
	var names []string
	for _, tl := range ts.Tools {
		names = append(names, tl.Name)
		assert.Equal(t, !tl.TeamOnly, tl.Parallel, tl.Name)
		if p, ok := tl.Info().Parameters["wallet_address"]; ok {
			assert.Equal(t, wallets.AddressArgDescription, p.(map[string]any)["description"], tl.Name)
		}
	}
	assert.Equal(t, []string{"aerodrome_quote", "aerodrome_swap", "aerodrome_get_positions",
		"aerodrome_add_liquidity", "aerodrome_remove_liquidity"}, names)
	assert.NotContains(t, quote.Info().Parameters, "network_id")
	assert.Contains(t, addLiquidity.Info().Parameters, "tick_spacing")
}

func TestQuoteAndSwap(t *testing.T) {
	f := setup(t, nil)
	f.chain.SetRate(f.d, 1, big.NewInt(1000e6))
	f.chain.SetRate(f.d, 100, big.NewInt(2000e6))
	old := baseNetwork
	baseNetwork = f.chain.Net.ID
	t.Cleanup(func() { baseNetwork = old })

	text, isErr, err := tooltest.Call(f.chain.Context(), quote, map[string]any{"token_in": "native", "token_out": f.usdc.Hex(), "amount": "0.001"})
	require.NoError(t, err)
	require.False(t, isErr, text)
	assert.Equal(t, "**Aerodrome Slipstream Quote**\nInput: 0.001 (decimals: 18)\nOutput: 2.00000000 (decimals: 6)\n"+
		"Tick spacing: 100\nGas estimate: 80100\nUse aerodrome_swap to execute this trade.", text)

	// The Slipstream router takes a deadline.
	w := f.chain.Wallet(t)
	text, err = protocol.Swap(context.Background(), w, dex.SwapRequest{TokenIn: "native", TokenOut: f.usdc.Hex(), Amount: "1", Slippage: 0.5})
	require.NoError(t, err)
	assert.Contains(t, text, "Minimum: 1990.00000000 (slippage: 0.5%)")
	assert.Equal(t, big.NewInt(12_000e6), f.chain.TokenBalance(t, f.usdc, f.chain.Addr))

	// Base only.
	_, err = protocol.Positions(context.Background(), f.chain.Client, &wallets.Network{ID: "ethereum-mainnet"}, f.chain.Addr, nil)
	assert.EqualError(t, err, "Aerodrome is only supported on Base. Wallet network: ethereum-mainnet")
}

func TestGaugeLifecycle(t *testing.T) {
	ctx := context.Background()
	f := setup(t, nil)
	w := f.chain.Wallet(t)
	st := &dextest.MemStore{}

	_, err := protocol.AddLiquidity(ctx, w, st, dex.AddRequest{TokenA: "native", TokenB: f.usdc.Hex(), AmountA: "1", AmountB: "2000", Key: 60, Slippage: 0.5})
	assert.EqualError(t, err, "invalid tick spacing 60. Valid: 1, 50, 100, 200")
	_, err = protocol.AddLiquidity(ctx, w, st, dex.AddRequest{TokenA: "native", TokenB: f.usdc.Hex(), AmountA: "1", AmountB: "2000", Key: 200, Slippage: 0.5})
	assert.EqualError(t, err, "no pool exists for this pair with tick spacing 200")

	text, err := protocol.AddLiquidity(ctx, w, st, dex.AddRequest{TokenA: "native", TokenB: f.usdc.Hex(), AmountA: "1", AmountB: "2000", Key: 100, Slippage: 0.5})
	require.NoError(t, err)
	assert.Contains(t, text, "Position ID: 1\nPool: "+f.sym0+"/"+f.sym1+" (tick spacing: 100)\n")
	assert.Contains(t, text, "Range: Full range [-887200, 887200]\nFarming: Staked in gauge for AERO rewards\nTx: ")
	assert.Equal(t, f.gauge, f.chain.Call(t, f.d.PositionManager, dextest.ABI("MockPositionManager"), "ownerOf", big.NewInt(1))[0])
	assert.JSONEq(t, `{"token_ids":[1],"gauges":{"1":"`+f.gauge.Hex()+`"}}`, st.Raw(protocol.StakedTool, dex.StakedKey(f.chain.Addr)))

	// A pool without a gauge leaves the position in the wallet.
	f.chain.SetPool(f.d, f.d.Wrapped, f.usdc, 50, common.HexToAddress("0x00000000000000000000000000000000000000BB"))
	text, err = protocol.AddLiquidity(ctx, w, st, dex.AddRequest{TokenA: f.usdc.Hex(), TokenB: "native", AmountA: "100", AmountB: "0.05", Key: 50, Slippage: 0.5})
	require.NoError(t, err)
	assert.Contains(t, text, "Position ID: 2\n")
	assert.Contains(t, text, "Farming: Not staked (no gauge found)\n")

	text, err = protocol.Positions(ctx, f.chain.Client, f.chain.Net, f.chain.Addr, st)
	require.NoError(t, err)
	assert.Equal(t, "**Aerodrome Slipstream Positions** (2 found)\n\n"+
		"**Position #2**\nPool: "+f.sym0+"/"+f.sym1+" (tick spacing: 50)\nTick range: [-887250, 887250]\n"+
		"Liquidity: 50000000100000000\nUncollected fees: 0.00000000 "+f.sym0+", 0.00000000 "+f.sym1+"\nFarming: Not staked\n---\n"+
		"**Position #1**\nPool: "+f.sym0+"/"+f.sym1+" (tick spacing: 100)\nTick range: [-887200, 887200]\n"+
		"Liquidity: 1000000002000000000\nUncollected fees: 0.00000000 "+f.sym0+", 0.00000000 "+f.sym1+"\nFarming: Staked | Pending AERO: 2.500000", text)

	// A stale record (position 2 was never in the gauge) is dropped instead
	// of failing the removal.
	require.NoError(t, st.Save(ctx, protocol.StakedTool, dex.StakedKey(f.chain.Addr),
		map[string]any{"token_ids": []int{1, 2}, "gauges": map[string]string{"1": f.gauge.Hex(), "2": f.gauge.Hex()}}))
	text, err = protocol.RemoveLiquidity(ctx, w, st, dex.RemoveRequest{TokenID: 2, Percentage: 50, Slippage: dextest.Ptr(0.5)})
	require.NoError(t, err)
	assert.NotContains(t, text, "AERO")
	assert.JSONEq(t, `{"token_ids":[1],"gauges":{"1":"`+f.gauge.Hex()+`"}}`, st.Raw(protocol.StakedTool, dex.StakedKey(f.chain.Addr)))

	text, err = protocol.RemoveLiquidity(ctx, w, st, dex.RemoveRequest{TokenID: 1, Percentage: 100, Slippage: dextest.Ptr(0.5)})
	require.NoError(t, err)
	assert.Contains(t, text, "Pool: "+f.sym0+"/"+f.sym1+" (tick spacing: 100)\nRemoved: 100.0% of liquidity\nAERO rewards harvested: 2.5\nNFT burned: Yes\nTx: ")
	assert.Empty(t, st.Raw(protocol.StakedTool, dex.StakedKey(f.chain.Addr)))
	assert.Equal(t, big.NewInt(10_000e6-100e6+50e6), f.chain.TokenBalance(t, f.usdc, f.chain.Addr))

	// Fees accrued on a position show up and are collected.
	f.chain.Exec("MockPositionManager", f.d.PositionManager, "setOwed", big.NewInt(2), big.NewInt(1234567), big.NewInt(7654321))
	text, err = protocol.Positions(ctx, f.chain.Client, f.chain.Net, f.chain.Addr, st)
	require.NoError(t, err)
	assert.Contains(t, text, "(1 found)")
	assert.Contains(t, text, "Uncollected fees: ")
	assert.NotContains(t, text, "Uncollected fees: 0.00000000 "+f.sym0+", 0.00000000 "+f.sym1)
}

// TestTools runs the tools end to end with team wallets and tool data in
// the database.
func TestTools(t *testing.T) {
	env := tooltest.Env(t)
	env.DB = testdb.New(t)
	db := env.DB
	f := setup(t, env)
	ctx := f.chain.Context()
	require.NoError(t, models.CreateTeamWallet(context.Background(), db, f.chain.Row()))
	addr := f.chain.Addr.Hex()

	text, isErr, err := tooltest.Call(ctx, addLiquidity, map[string]any{"wallet_address": addr,
		"token_a": "native", "token_b": f.usdc.Hex(), "amount_a": "0.5", "amount_b": "1000"})
	require.NoError(t, err)
	require.False(t, isErr, text)
	assert.Contains(t, text, "Farming: Staked in gauge for AERO rewards")

	text, isErr, err = tooltest.Call(ctx, getPositions, map[string]any{"wallet_address": addr})
	require.NoError(t, err)
	require.False(t, isErr, text)
	assert.Contains(t, text, "Farming: Staked | Pending AERO: 2.500000")

	text, isErr, err = tooltest.Call(ctx, removeLiquidity, map[string]any{"wallet_address": addr, "token_id": 1, "percentage": 60, "slippage": 1})
	require.NoError(t, err)
	require.False(t, isErr, text)
	assert.Contains(t, text, "Removed: 60.0% of liquidity\nAERO rewards harvested: 2.5\nTx: ")
	found, err := models.GetAgentToolData(context.Background(), db, "agent1", protocol.StakedTool, dex.StakedKey(f.chain.Addr), nil)
	require.NoError(t, err)
	assert.False(t, found)
}
