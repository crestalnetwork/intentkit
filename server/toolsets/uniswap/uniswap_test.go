package uniswap

import (
	"context"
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

// fixture is a simulated chain with the mock DEX registered as a Uniswap
// deployment, USDC (6 decimals) and a WETH/USDC pool at the 0.3% tier.
type fixture struct {
	chain      *dextest.Chain
	d          *dex.Deployment
	usdc       common.Address
	sym0, sym1 string
}

func setup(t *testing.T, env *tool.Env) *fixture {
	c := dextest.New(t, env)
	d := c.Dex(protocol)
	f := &fixture{chain: c, d: d, usdc: c.Token("USDC", 6, false)}
	f.sym0, f.sym1 = dextest.Ordered(d.Wrapped, f.usdc, "WETH", "USDC")
	c.SetPool(d, d.Wrapped, f.usdc, 3000, common.HexToAddress("0xAA"))
	return f
}

func (f *fixture) balance(t *testing.T, token common.Address) *big.Int {
	return f.chain.TokenBalance(t, token, f.chain.Addr)
}

func TestRegistered(t *testing.T) {
	ts, ok := tool.Get("uniswap")
	require.True(t, ok)
	assert.Equal(t, "Uniswap", ts.Title)
	assert.True(t, ts.Wallet)
	assert.True(t, ts.Web3)
	assert.Equal(t, []string{"DeFi"}, ts.Tags)
	assert.NotEmpty(t, ts.IconData)
	assert.True(t, ts.IsAvailable(tooltest.Env(t)))
	var names []string
	for _, tl := range ts.Tools {
		names = append(names, tl.Name)
		assert.Equal(t, tl.Name != "uniswap_quote" && tl.Name != "uniswap_get_positions", tl.TeamOnly, tl.Name)
		assert.Equal(t, !tl.TeamOnly, tl.Parallel, tl.Name)
		if p, ok := tl.Info().Parameters["wallet_address"]; ok {
			assert.Equal(t, wallets.AddressArgDescription, p.(map[string]any)["description"], tl.Name)
		}
	}
	assert.Equal(t, []string{"uniswap_quote", "uniswap_swap", "uniswap_get_positions", "uniswap_add_liquidity", "uniswap_remove_liquidity"}, names)
	assert.ElementsMatch(t, []string{"token_in", "token_out", "amount", tool.DisplayMessageArg}, quote.Info().Required)
	assert.ElementsMatch(t, []string{"wallet_address", "token_id", tool.DisplayMessageArg}, removeLiquidity.Info().Required)
}

func TestQuote(t *testing.T) {
	f := setup(t, nil)
	f.chain.SetRate(f.d, 500, big.NewInt(2000e6))
	f.chain.SetRate(f.d, 3000, big.NewInt(1990e6))
	ctx := f.chain.Context()

	text, isErr, err := tooltest.Call(ctx, quote, map[string]any{"token_in": "native", "token_out": f.usdc.Hex(), "amount": "1.5", "network_id": f.chain.Net.ID})
	require.NoError(t, err)
	require.False(t, isErr, text)
	assert.Equal(t, "**Uniswap V3 Quote**\n"+
		"Input: 1.5 (decimals: 18)\n"+
		"Output: 3000.00000000 (decimals: 6)\n"+
		"Fee tier: 0.05%\n"+
		"Gas estimate: 80500\n"+
		"Use uniswap_swap to execute this trade.", text)

	// No pool on any tier.
	other := f.chain.Token("DAI", 18, false)
	f.chain.SetRate(f.d, 500, new(big.Int))
	f.chain.SetRate(f.d, 3000, new(big.Int))
	text, isErr, err = tooltest.Call(ctx, quote, map[string]any{"token_in": other.Hex(), "token_out": f.usdc.Hex(), "amount": "1", "network_id": f.chain.Net.ID})
	require.NoError(t, err)
	assert.True(t, isErr)
	assert.Equal(t, "tool error: no liquidity found for this pair on Uniswap V3", text)

	for _, tc := range []struct {
		in   map[string]any
		want string
	}{
		{map[string]any{"token_in": "native", "token_out": f.usdc.Hex(), "amount": "1", "network_id": "bnb-mainnet"},
			"Uniswap not supported on wallet network bnb-mainnet. Supported: ethereum-mainnet, arbitrum-mainnet, optimism-mainnet, polygon-mainnet, base-mainnet"},
		{map[string]any{"token_in": "native", "token_out": f.usdc.Hex(), "amount": "1", "network_id": "bsc-mainnet"},
			"Uniswap not supported on wallet network bnb-mainnet."}, // aliases resolve first
		{map[string]any{"token_in": "native", "token_out": f.usdc.Hex(), "amount": "0", "network_id": f.chain.Net.ID}, "amount must be positive"},
		{map[string]any{"token_in": "native", "token_out": f.usdc.Hex(), "amount": "abc", "network_id": f.chain.Net.ID}, `invalid amount "abc"`},
		{map[string]any{"token_in": "0x123", "token_out": f.usdc.Hex(), "amount": "1", "network_id": f.chain.Net.ID}, `Invalid address "0x123"`},
		{map[string]any{"token_in": common.HexToAddress("0xdead").Hex(), "token_out": f.usdc.Hex(), "amount": "1", "network_id": f.chain.Net.ID}, "token 0x000000000000000000000000000000000000dEaD: decode decimals"},
	} {
		text, isErr, err := tooltest.Call(ctx, quote, tc.in)
		require.NoError(t, err)
		assert.True(t, isErr, text)
		assert.Contains(t, text, tc.want)
	}
}

func TestSwap(t *testing.T) {
	ctx := context.Background()
	f := setup(t, nil)
	f.chain.SetRate(f.d, 3000, big.NewInt(2000e6)) // 1 WETH = 2000 USDC
	w := f.chain.Wallet(t)

	// Native in: sent as value, the router takes WETH's place.
	before := f.chain.Balance(t, f.chain.Addr)
	text, err := protocol.Swap(ctx, w, dex.SwapRequest{TokenIn: "native", TokenOut: f.usdc.Hex(), Amount: "0.5", Slippage: 0.5})
	require.NoError(t, err)
	assert.Equal(t, big.NewInt(1000e6), f.balance(t, f.usdc))
	assert.GreaterOrEqual(t, new(big.Int).Sub(before, f.chain.Balance(t, f.chain.Addr)).Cmp(big.NewInt(5e17)), 0)
	lines := strings.Split(text, "\n")
	require.Len(t, lines, 5)
	assert.Equal(t, []string{"**Swap Executed**", "Sent: 0.5 (token: native)", "Expected: ~1000.00000000 (token: " + f.usdc.Hex() + ")",
		"Minimum: 995.00000000 (slippage: 0.5%)"}, lines[:4])
	assert.Regexp(t, `^Tx: https://sim\.example/tx/0x[0-9a-f]{64}$`, lines[4])

	// ERC-20 in: approved exactly, then pulled by the router. The mock
	// rates ignore direction, so USDC->WETH uses the 0.05% tier
	// (1 USDC = 0.0005 WETH) while the 0.3% tier rounds to nothing.
	f.chain.SetRate(f.d, 500, dextest.Units(5, 26))
	text, err = protocol.Swap(ctx, w, dex.SwapRequest{TokenIn: f.usdc.Hex(), TokenOut: "native", Amount: "400", Slippage: 1})
	require.NoError(t, err, text)
	assert.Contains(t, text, "Expected: ~0.20000000 (token: native)\nMinimum: 0.19800000 (slippage: 1.0%)")
	assert.Equal(t, big.NewInt(600e6), f.balance(t, f.usdc))
	// Native output arrives wrapped.
	assert.Equal(t, big.NewInt(2e17), f.balance(t, f.d.Wrapped))
	assert.Zero(t, f.chain.Call(t, f.usdc, dextest.ABI("MockToken"), "allowance", f.chain.Addr, f.d.Router)[0].(*big.Int).Sign())

	// Slippage outside 0-100 is refused before anything is sent.
	_, err = protocol.Swap(ctx, w, dex.SwapRequest{TokenIn: "native", TokenOut: f.usdc.Hex(), Amount: "1", Slippage: -1})
	assert.ErrorContains(t, err, "slippage must be between 0 and 100, got -1.0")
}

func TestSwapResetsStrictAllowance(t *testing.T) {
	ctx := context.Background()
	f := setup(t, nil)
	usdt := f.chain.Token("USDT", 6, true)
	f.chain.SetRate(f.d, 500, big.NewInt(1e18)) // 1:1
	f.chain.Mint(usdt, big.NewInt(500e6))
	w := f.chain.Wallet(t)
	// A stale non-zero allowance: USDT refuses to change it directly.
	f.chain.Transact(t, usdt, wallets.ERC20ABI, nil, "approve", f.d.Router, big.NewInt(1))

	_, err := protocol.Swap(ctx, w, dex.SwapRequest{TokenIn: usdt.Hex(), TokenOut: f.usdc.Hex(), Amount: "100", Slippage: 0})
	require.NoError(t, err)
	assert.Equal(t, big.NewInt(400e6), f.balance(t, usdt))
	assert.Equal(t, big.NewInt(100e6), f.balance(t, f.usdc))
}

func TestLiquidityLifecycle(t *testing.T) {
	ctx := context.Background()
	f := setup(t, nil)
	w := f.chain.Wallet(t)
	st := &dextest.MemStore{}
	f.chain.Mint(f.usdc, big.NewInt(5000e6))

	text, err := protocol.AddLiquidity(ctx, w, st, dex.AddRequest{TokenA: "native", TokenB: f.usdc.Hex(), AmountA: "1", AmountB: "2000", Key: 3000, Slippage: 0.5})
	require.NoError(t, err)
	dep := "1.00000000 WETH, 2000.00000000 USDC"
	if f.sym0 == "USDC" {
		dep = "2000.00000000 USDC, 1.00000000 WETH"
	}
	pool := "Pool: " + f.sym0 + "/" + f.sym1 + " (0.3%)"
	lines := strings.Split(text, "\n")
	require.Len(t, lines, 6, text)
	assert.Equal(t, []string{"**Liquidity Added**", "Position ID: 1", pool, "Deposited: " + dep, "Range: Full range [-887220, 887220]"}, lines[:5])
	assert.Equal(t, big.NewInt(3000e6), f.balance(t, f.usdc))
	// The native side was wrapped and deposited.
	assert.Zero(t, f.balance(t, f.d.Wrapped).Sign())

	liquidity := new(big.Int).Add(dextest.Ether(1), big.NewInt(2000e6))
	text, err = protocol.Positions(ctx, f.chain.Client, f.chain.Net, f.chain.Addr, st)
	require.NoError(t, err)
	assert.Equal(t, "**Uniswap V3 Positions** (1 found)\n\n"+
		"**Position #1**\n"+
		pool+"\n"+
		"Tick range: [-887220, 887220]\n"+
		"Liquidity: "+liquidity.String()+"\n"+
		"Uncollected fees: 0.00000000 "+f.sym0+", 0.00000000 "+f.sym1, text)

	text, err = protocol.RemoveLiquidity(ctx, w, st, dex.RemoveRequest{TokenID: 1, Percentage: 50})
	require.NoError(t, err)
	lines = strings.Split(text, "\n")
	require.Len(t, lines, 5, text)
	assert.Equal(t, []string{"**Liquidity Removed**", "Position ID: 1", pool, "Removed: 50.0% of liquidity"}, lines[:4])
	assert.Equal(t, big.NewInt(4000e6), f.balance(t, f.usdc))

	text, err = protocol.RemoveLiquidity(ctx, w, st, dex.RemoveRequest{TokenID: 1, Percentage: 100})
	require.NoError(t, err)
	assert.Contains(t, text, "Removed: 100.0% of liquidity\nNFT burned: Yes\nTx: https://sim.example/tx/0x")
	assert.Equal(t, big.NewInt(5000e6), f.balance(t, f.usdc))
	assert.Equal(t, dextest.Ether(1), f.balance(t, f.d.Wrapped))

	text, err = protocol.Positions(ctx, f.chain.Client, f.chain.Net, f.chain.Addr, st)
	require.NoError(t, err)
	assert.Equal(t, "No active Uniswap V3 liquidity positions found.", text)
}

func TestLiquidityErrors(t *testing.T) {
	ctx := context.Background()
	f := setup(t, nil)
	w := f.chain.Wallet(t)
	st := &dextest.MemStore{}
	dai := f.chain.Token("DAI", 18, false)

	_, err := protocol.AddLiquidity(ctx, w, st, dex.AddRequest{TokenA: "native", TokenB: f.usdc.Hex(), AmountA: "1", AmountB: "1", Key: 2500, Slippage: 0.5})
	assert.EqualError(t, err, "invalid fee tier 2500. Valid: 100, 500, 3000, 10000")
	_, err = protocol.AddLiquidity(ctx, w, st, dex.AddRequest{TokenA: dai.Hex(), TokenB: f.usdc.Hex(), AmountA: "1", AmountB: "1", Key: 500, Slippage: 0.5})
	assert.EqualError(t, err, "no pool exists for this pair with fee tier 500")
	_, err = protocol.RemoveLiquidity(ctx, w, st, dex.RemoveRequest{TokenID: 1, Percentage: 0.5})
	assert.EqualError(t, err, "percentage must be between 1 and 100")
	_, err = protocol.RemoveLiquidity(ctx, w, st, dex.RemoveRequest{TokenID: 7, Percentage: 100})
	assert.EqualError(t, err, "position 7 has no liquidity to remove")
}

// TestTools runs the tools through their schemas and wallet resolution.
func TestTools(t *testing.T) {
	f := setup(t, nil)
	f.chain.SetRate(f.d, 3000, big.NewInt(2000e6))
	f.chain.Install(t)
	ctx := f.chain.Context()
	addr := f.chain.Addr.Hex()

	text, isErr, err := tooltest.Call(ctx, swap, map[string]any{"wallet_address": strings.ToLower(addr),
		"token_in": "native", "token_out": f.usdc.Hex(), "amount": "0.25"})
	require.NoError(t, err)
	require.False(t, isErr, text)
	assert.Contains(t, text, "Minimum: 497.50000000 (slippage: 0.5%)")
	assert.Equal(t, big.NewInt(500e6), f.balance(t, f.usdc))

	text, isErr, err = tooltest.Call(ctx, addLiquidity, map[string]any{"wallet_address": addr,
		"token_a": "native", "token_b": f.usdc.Hex(), "amount_a": "0.1", "amount_b": "200"})
	require.NoError(t, err)
	require.False(t, isErr, text)
	text, isErr, err = tooltest.Call(ctx, getPositions, map[string]any{"wallet_address": addr})
	require.NoError(t, err)
	require.False(t, isErr, text)
	assert.Contains(t, text, "**Uniswap V3 Positions** (1 found)")
	text, isErr, err = tooltest.Call(ctx, removeLiquidity, map[string]any{"wallet_address": addr, "token_id": 1})
	require.NoError(t, err)
	require.False(t, isErr, text)
	assert.Contains(t, text, "NFT burned: Yes")

	// Another wallet is not usable, and guests cannot sign.
	text, isErr, err = tooltest.Call(ctx, getPositions, map[string]any{"wallet_address": common.HexToAddress("0xbeef").Hex()})
	require.NoError(t, err)
	assert.True(t, isErr)
	assert.Contains(t, text, "is not one of this team's wallets")
	text, isErr, err = tooltest.Call(f.chain.GuestContext(), swap, map[string]any{"wallet_address": addr, "token_in": "native", "token_out": f.usdc.Hex(), "amount": "1"})
	require.NoError(t, err)
	assert.True(t, isErr)
	assert.Contains(t, text, "Signing is not allowed")
}

// TestToolsDatabase resolves the team wallet through the database.
func TestToolsDatabase(t *testing.T) {
	env := tooltest.Env(t)
	env.DB = testdb.New(t)
	f := setup(t, env)
	f.chain.SetRate(f.d, 3000, big.NewInt(2000e6))
	require.NoError(t, models.CreateTeamWallet(context.Background(), env.DB, f.chain.Row()))

	text, isErr, err := tooltest.Call(f.chain.Context(), swap, map[string]any{"wallet_address": strings.ToLower(f.chain.Addr.Hex()),
		"token_in": "native", "token_out": f.usdc.Hex(), "amount": "0.25"})
	require.NoError(t, err)
	require.False(t, isErr, text)
	text, isErr, err = tooltest.Call(f.chain.Context(), getPositions, map[string]any{"wallet_address": f.chain.Addr.Hex()})
	require.NoError(t, err)
	require.False(t, isErr, text)
	assert.Equal(t, "No active Uniswap V3 liquidity positions found.", text)
}
