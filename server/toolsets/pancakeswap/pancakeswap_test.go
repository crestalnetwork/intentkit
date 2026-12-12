package pancakeswap

import (
	"context"
	"encoding/json"
	"math/big"
	"strings"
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

// fixture is a simulated chain with the mock DEX and a MasterChef paying
// 1.5 CAKE per position registered as a PancakeSwap deployment, and a
// funded USDC (6 decimals) with a WETH/USDC pool at the 0.25% tier.
type fixture struct {
	chain      *dextest.Chain
	d          *dex.Deployment
	usdc       common.Address
	sym0, sym1 string
}

func setup(t *testing.T, env *tool.Env) *fixture {
	c := dextest.New(t, env)
	d := c.Dex(protocol)
	d.Farm = c.Deploy("MockMasterChef", d.PositionManager, big.NewInt(15e17))
	f := &fixture{chain: c, d: d, usdc: c.Token("USDC", 6, false)}
	f.sym0, f.sym1 = dextest.Ordered(d.Wrapped, f.usdc, "WETH", "USDC")
	c.SetPool(d, d.Wrapped, f.usdc, 2500, common.HexToAddress("0xAA"))
	c.Mint(f.usdc, big.NewInt(10_000e6))
	return f
}

func (f *fixture) add(t *testing.T, w wallets.Wallet, st dex.Store) string {
	t.Helper()
	text, err := protocol.AddLiquidity(context.Background(), w, st, dex.AddRequest{TokenA: f.usdc.Hex(), TokenB: "native",
		AmountA: "2000", AmountB: "1", Key: 2500, Slippage: 0.5})
	require.NoError(t, err)
	return text
}

func TestRegistered(t *testing.T) {
	ts, ok := tool.Get("pancakeswap")
	require.True(t, ok)
	assert.Equal(t, "PancakeSwap", ts.Title)
	assert.Equal(t, "Swap tokens and manage V3 liquidity positions on PancakeSwap DEX", ts.Description)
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
	assert.Equal(t, []string{"pancakeswap_quote", "pancakeswap_swap", "pancakeswap_get_positions",
		"pancakeswap_add_liquidity", "pancakeswap_remove_liquidity"}, names)
	assert.False(t, quote.TeamOnly)
	assert.False(t, getPositions.TeamOnly)
	assert.Contains(t, removeLiquidity.Info().Parameters, "slippage")
}

func TestQuoteAndSwap(t *testing.T) {
	f := setup(t, nil)
	f.chain.SetRate(f.d, 100, big.NewInt(1000e6)) // a worse pool
	f.chain.SetRate(f.d, 2500, big.NewInt(2000e6))
	text, isErr, err := tooltest.Call(f.chain.Context(), quote, map[string]any{"token_in": "NATIVE", "token_out": f.usdc.Hex(), "amount": "2", "network_id": f.chain.Net.ID})
	require.NoError(t, err)
	require.False(t, isErr, text)
	assert.Equal(t, "**PancakeSwap V3 Quote**\nInput: 2 (decimals: 18)\nOutput: 4000.00000000 (decimals: 6)\nFee tier: 0.25%\n"+
		"Gas estimate: 82500\nUse pancakeswap_swap to execute this trade.", text)

	text, isErr, err = tooltest.Call(f.chain.Context(), quote, map[string]any{"token_in": "native", "token_out": f.usdc.Hex(), "amount": "1", "network_id": "polygon-mainnet"})
	require.NoError(t, err)
	assert.True(t, isErr)
	assert.Equal(t, "tool error: PancakeSwap not supported on wallet network polygon-mainnet. "+
		"Supported: bnb-mainnet, ethereum-mainnet, base-mainnet, arbitrum-mainnet, linea-mainnet", text)

	text, err = protocol.Swap(context.Background(), f.chain.Wallet(t), dex.SwapRequest{TokenIn: "native", TokenOut: f.usdc.Hex(), Amount: "0.1", Slippage: 0.5})
	require.NoError(t, err)
	assert.Contains(t, text, "Expected: ~200.00000000 (token: "+f.usdc.Hex()+")")
	assert.Equal(t, big.NewInt(10_200e6), f.chain.TokenBalance(t, f.usdc, f.chain.Addr))
}

func TestFarmLifecycle(t *testing.T) {
	ctx := context.Background()
	f := setup(t, nil)
	w := f.chain.Wallet(t)
	st := &dextest.MemStore{}
	key := dex.StakedKey(f.chain.Addr)
	pm := dextest.ABI("MockPositionManager")

	// The 0.25% tier spaces ticks by 50: the full range must stay inside
	// MIN_TICK (the Python port floored it to -887300 and every mint reverted).
	text := f.add(t, w, st)
	assert.Contains(t, text, "Position ID: 1\nPool: "+f.sym0+"/"+f.sym1+" (0.25%)\n")
	assert.Contains(t, text, "Range: Full range [-887250, 887250]\nFarming: Staked in MasterChef V3 farm\nTx: ")
	assert.Equal(t, f.d.Farm, f.chain.Call(t, f.d.PositionManager, pm, "ownerOf", big.NewInt(1))[0])
	assert.JSONEq(t, `{"token_ids":[1],"gauges":{"1":"`+f.d.Farm.Hex()+`"}}`, st.Raw(protocol.StakedTool, key))

	// An unstaked position next to the staked one.
	f.chain.Exec("MockMasterChef", f.d.Farm, "setEligible", false)
	text = f.add(t, w, st)
	assert.Contains(t, text, "Position ID: 2\n")
	assert.Contains(t, text, "Farming: Not staked (pool not eligible for farming)\n")

	text, err := protocol.Positions(ctx, f.chain.Client, f.chain.Net, f.chain.Addr, st)
	require.NoError(t, err)
	entries := strings.Split(text, "\n---\n")
	require.Len(t, entries, 2, text)
	assert.True(t, strings.HasPrefix(entries[0], "**PancakeSwap V3 Positions** (2 found)\n\n**Position #2**\n"), entries[0])
	assert.True(t, strings.HasSuffix(entries[0], "\nFarming: Not staked"), entries[0])
	assert.True(t, strings.HasPrefix(entries[1], "**Position #1**\n"), entries[1])
	assert.True(t, strings.HasSuffix(entries[1], "\nFarming: Staked | Pending CAKE: 1.500000"), entries[1])

	// Removing a staked position unstakes it first and reports the CAKE
	// harvested (read before the withdrawal clears it).
	text, err = protocol.RemoveLiquidity(ctx, w, st, dex.RemoveRequest{TokenID: 1, Percentage: 100, Slippage: dextest.Ptr(0.5)})
	require.NoError(t, err)
	assert.Contains(t, text, "Removed: 100.0% of liquidity\nCAKE rewards harvested: 1.5\nNFT burned: Yes\nTx: ")
	assert.Empty(t, st.Raw(protocol.StakedTool, key))

	// Partial removal of an unstaked position, bounded by the simulation.
	text, err = protocol.RemoveLiquidity(ctx, w, st, dex.RemoveRequest{TokenID: 2, Percentage: 25, Slippage: dextest.Ptr(1.0)})
	require.NoError(t, err)
	assert.NotContains(t, text, "CAKE")
	assert.NotContains(t, text, "burned")
	assert.Equal(t, big.NewInt(10_000e6-2*2000e6+2000e6+500e6), f.chain.TokenBalance(t, f.usdc, f.chain.Addr))

	text, err = protocol.Positions(ctx, f.chain.Client, f.chain.Net, f.chain.Addr, st)
	require.NoError(t, err)
	assert.Contains(t, text, "(1 found)")
	assert.Contains(t, text, "**Position #2**")
}

// TestUnrecordedStake finds positions staked without a record, as the
// Python tools left them (their other tools never read the list).
func TestUnrecordedStake(t *testing.T) {
	ctx := context.Background()
	f := setup(t, nil)
	w := f.chain.Wallet(t)
	f.add(t, w, &dextest.MemStore{})

	text, err := protocol.RemoveLiquidity(ctx, w, &dextest.MemStore{}, dex.RemoveRequest{TokenID: 1, Percentage: 100, Slippage: dextest.Ptr(0.5)})
	require.NoError(t, err)
	assert.Contains(t, text, "CAKE rewards harvested: 1.5\nNFT burned: Yes")
}

// TestTools runs the tools end to end with team wallets and tool data in
// the database.
func TestTools(t *testing.T) {
	env := tooltest.Env(t)
	env.DB = testdb.New(t)
	f := setup(t, env)
	ctx := f.chain.Context()
	require.NoError(t, models.CreateTeamWallet(context.Background(), env.DB, f.chain.Row()))
	addr := f.chain.Addr.Hex()

	// Lists written by the Python tools are picked up.
	require.NoError(t, models.SaveAgentToolData(context.Background(), env.DB, "agent1", protocol.StakedTool,
		dex.StakedKey(f.chain.Addr), map[string]any{"token_ids": []int{9}}))

	text, isErr, err := tooltest.Call(ctx, addLiquidity, map[string]any{"wallet_address": addr,
		"token_a": "native", "token_b": f.usdc.Hex(), "amount_a": "0.5", "amount_b": "1000"})
	require.NoError(t, err)
	require.False(t, isErr, text)
	assert.Contains(t, text, "Farming: Staked in MasterChef V3 farm")
	var list map[string]any
	found, err := models.GetAgentToolData(context.Background(), env.DB, "agent1", protocol.StakedTool, dex.StakedKey(f.chain.Addr), &list)
	require.NoError(t, err)
	require.True(t, found)
	b, _ := json.Marshal(list)
	assert.JSONEq(t, `{"token_ids":[9,1],"gauges":{"1":"`+f.d.Farm.Hex()+`"}}`, string(b))

	text, isErr, err = tooltest.Call(ctx, getPositions, map[string]any{"wallet_address": addr})
	require.NoError(t, err)
	require.False(t, isErr, text)
	assert.Contains(t, text, "(1 found)")
	assert.Contains(t, text, "Farming: Staked | Pending CAKE: 1.500000")

	text, isErr, err = tooltest.Call(ctx, removeLiquidity, map[string]any{"wallet_address": addr, "token_id": 1, "percentage": 40})
	require.NoError(t, err)
	require.False(t, isErr, text)
	assert.Contains(t, text, "Removed: 40.0% of liquidity\nCAKE rewards harvested: 1.5\nTx: ")
	found, err = models.GetAgentToolData(context.Background(), env.DB, "agent1", protocol.StakedTool, dex.StakedKey(f.chain.Addr), &list)
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, []any{float64(9)}, list["token_ids"])

	// Guests of a published agent cannot sign.
	text, isErr, err = tooltest.Call(f.chain.GuestContext(), swap, map[string]any{"wallet_address": addr, "token_in": "native", "token_out": f.usdc.Hex(), "amount": "1"})
	require.NoError(t, err)
	assert.True(t, isErr)
	assert.Contains(t, text, "Signing is not allowed")
}
