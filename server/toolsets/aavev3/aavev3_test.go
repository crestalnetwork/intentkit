package aavev3

import (
	"context"
	"math/big"
	"testing"

	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/crestalnetwork/intentkit/server/tool"
	"github.com/crestalnetwork/intentkit/server/tool/tooltest"
	"github.com/crestalnetwork/intentkit/server/toolsets/internal/chaintest"
	"github.com/crestalnetwork/intentkit/server/toolsets/internal/lending/lendingtest"
	"github.com/crestalnetwork/intentkit/server/wallets"
)

var (
	usdc = common.HexToAddress("0x833589fCD6eDb6E08f4c7C32D4f71b54bdA02913")
	base = deployments["base-mainnet"]
)

func TestRegistered(t *testing.T) {
	ts, ok := tool.Get("aave_v3")
	require.True(t, ok)
	assert.Equal(t, "Aave V3", ts.Title)
	assert.True(t, ts.Wallet)
	assert.True(t, ts.Web3)
	assert.Equal(t, []string{"DeFi"}, ts.Tags)
	assert.NotEmpty(t, ts.IconData)
	assert.True(t, ts.IsAvailable(tooltest.Env(t)))
	var names []string
	for _, tl := range ts.Tools {
		names = append(names, tl.Name)
		read := tl.Name == "aave_v3_get_user_account_data" || tl.Name == "aave_v3_get_reserve_data"
		assert.Equal(t, !read, tl.TeamOnly, tl.Name)
		assert.Equal(t, read, tl.Parallel, tl.Name)
		if p, ok := tl.Info().Parameters["wallet_address"].(map[string]any); ok {
			assert.Equal(t, wallets.AddressArgDescription, p["description"], tl.Name)
		}
	}
	assert.Equal(t, []string{
		"aave_v3_get_user_account_data", "aave_v3_get_reserve_data", "aave_v3_supply", "aave_v3_withdraw",
		"aave_v3_borrow", "aave_v3_repay", "aave_v3_set_collateral",
	}, names)
}

// TestABIGoldens checks the encoder against calldata made by Foundry's cast
// (independent of go-ethereum's ABI package).
func TestABIGoldens(t *testing.T) {
	wallet := common.HexToAddress("0xFE3B557E8Fb62b89F4916B721be55cEb828dBd73")
	pack := func(method string, args ...any) string {
		data, err := poolABI.Pack(method, args...)
		require.NoError(t, err)
		return hexutil.Encode(data)
	}
	// supply(USDC, 1.5e6, wallet, 0)
	assert.Equal(t, "0x617ba037000000000000000000000000833589fcd6edb6e08f4c7c32d4f71b54bda02913000000000000000000000000000000000000000000000000000000000016e360000000000000000000000000fe3b557e8fb62b89f4916b721be55ceb828dbd730000000000000000000000000000000000000000000000000000000000000000",
		pack("supply", usdc, big.NewInt(1_500_000), wallet, noReferral))
	// withdraw(USDC, max, wallet)
	assert.Equal(t, "0x69328dec000000000000000000000000833589fcd6edb6e08f4c7c32d4f71b54bda02913ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff000000000000000000000000fe3b557e8fb62b89f4916b721be55ceb828dbd73",
		pack("withdraw", usdc, abi.MaxUint256, wallet))
	// borrow(USDC, 1000e6, 2, 0, wallet)
	assert.Equal(t, "0xa415bcad000000000000000000000000833589fcd6edb6e08f4c7c32d4f71b54bda02913000000000000000000000000000000000000000000000000000000003b9aca0000000000000000000000000000000000000000000000000000000000000000020000000000000000000000000000000000000000000000000000000000000000000000000000000000000000fe3b557e8fb62b89f4916b721be55ceb828dbd73",
		pack("borrow", usdc, big.NewInt(1e9), big.NewInt(2), noReferral, wallet))
	// repay(USDC, max, 2, wallet)
	assert.Equal(t, "0x573ade81000000000000000000000000833589fcd6edb6e08f4c7c32d4f71b54bda02913ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff0000000000000000000000000000000000000000000000000000000000000002000000000000000000000000fe3b557e8fb62b89f4916b721be55ceb828dbd73",
		pack("repay", usdc, abi.MaxUint256, big.NewInt(2), wallet))
	// setUserUseReserveAsCollateral(USDC, true)
	assert.Equal(t, "0x5a3b74b9000000000000000000000000833589fcd6edb6e08f4c7c32d4f71b54bda029130000000000000000000000000000000000000000000000000000000000000001",
		pack("setUserUseReserveAsCollateral", usdc, true))
	assert.Equal(t, "0xbf92857c", hexutil.Encode(poolABI.Methods["getUserAccountData"].ID))
	assert.Equal(t, "0x35ea6a75", hexutil.Encode(dataProviderABI.Methods["getReserveData"].ID))
	assert.Equal(t, "0x3e150141", hexutil.Encode(dataProviderABI.Methods["getReserveConfigurationData"].ID))
}

// market deploys the Base market mocks on a simulated chain served as
// base-mainnet, with the onchain seams pointed at its wallet; the wallet
// holds 250 USDC and has approved nothing.
func market(t *testing.T) *chaintest.Chain {
	t.Helper()
	b := big.NewInt
	pow10 := func(n int64) *big.Int { return new(big.Int).Exp(b(10), b(n), nil) }
	rate := func(pct int64) *big.Int { return new(big.Int).Mul(b(pct), pow10(23)) } // a RAY of pct/100 %
	c := chaintest.New(t, chaintest.Config{NetworkID: "base-mainnet", Alloc: types.GenesisAlloc{
		usdc: lendingtest.ERC20(6, "USDC", 0, 250_000_000),
		base.pool: lendingtest.Mock(lendingtest.Returns(poolABI, "getUserAccountData",
			b(123_456_789_012), b(0), b(50_000_000_000), b(8250), b(8000), abi.MaxUint256)),
		base.dataProvider: lendingtest.Mock(
			lendingtest.Returns(dataProviderABI, "getReserveData",
				b(0), b(0), b(5_000_000_000_000), b(0), b(1_234_500_000), rate(350), rate(520), b(0), b(0),
				pow10(27), pow10(27), b(1_700_000_000)),
			lendingtest.Returns(dataProviderABI, "getReserveConfigurationData",
				b(6), b(7500), b(7800), b(10500), b(1000), true, true, false, true, false),
		),
	}})
	c.Install(t)
	return c
}

func approveCall(spender common.Address, amount *big.Int) string {
	return lendingtest.Packed(usdc, wallets.ERC20ABI, "approve", spender, amount)
}

func poolCall(method string, args ...any) string {
	return lendingtest.Packed(base.pool, poolABI, method, args...)
}

func TestSupply(t *testing.T) {
	c := market(t)
	text, err := doSupply(context.Background(), c.Wallet(t), supplyInput{TokenAddress: usdc.Hex(), Amount: "1.5"})
	require.NoError(t, err)
	assert.Equal(t, []string{
		approveCall(base.pool, big.NewInt(1_500_000)),
		poolCall("supply", usdc, big.NewInt(1_500_000), c.Addr, noReferral),
	}, lendingtest.Calls(t, c))
	assert.Equal(t, "**Aave V3 Supply**\nSupplied: 1.5 USDC\nNetwork: base-mainnet\nTx: "+lendingtest.LastTx(t, c).Hex(), text)

	_, err = doSupply(context.Background(), c.Wallet(t), supplyInput{TokenAddress: usdc.Hex(), Amount: "0"})
	assert.ErrorContains(t, err, "greater than zero")
	_, err = doSupply(context.Background(), c.Wallet(t), supplyInput{TokenAddress: "0x833589fcd6edb6e08f4c7c32d4f71b54bda0291X", Amount: "1"})
	assert.ErrorContains(t, err, "Invalid address")
}

func TestWithdrawMax(t *testing.T) {
	c := market(t)
	text, err := doWithdraw(context.Background(), c.Wallet(t), withdrawInput{TokenAddress: usdc.Hex(), Amount: "max"})
	require.NoError(t, err)
	assert.Equal(t, []string{poolCall("withdraw", usdc, abi.MaxUint256, c.Addr)}, lendingtest.Calls(t, c))
	assert.Contains(t, text, "Withdrawn: all (max) USDC\n")
}

func TestBorrow(t *testing.T) {
	c := market(t)
	_, err := doBorrow(context.Background(), c.Wallet(t), borrowInput{TokenAddress: usdc.Hex(), Amount: "1", InterestRateMode: 3})
	assert.EqualError(t, err, "interest_rate_mode must be 1 (stable) or 2 (variable)")

	text, err := doBorrow(context.Background(), c.Wallet(t), borrowInput{TokenAddress: usdc.Hex(), Amount: "1000"})
	require.NoError(t, err)
	assert.Equal(t, []string{poolCall("borrow", usdc, big.NewInt(1e9), big.NewInt(2), noReferral, c.Addr)},
		lendingtest.Calls(t, c), "no approval")
	assert.Contains(t, text, "Borrowed: 1000 USDC\nRate Mode: variable\n")
}

func TestRepayMaxApprovesBalance(t *testing.T) {
	c := market(t)
	text, err := doRepay(context.Background(), c.Wallet(t), repayInput{TokenAddress: usdc.Hex(), Amount: "MAX", InterestRateMode: 2})
	require.NoError(t, err)
	assert.Equal(t, []string{
		approveCall(base.pool, big.NewInt(250_000_000)),
		poolCall("repay", usdc, abi.MaxUint256, big.NewInt(2), c.Addr),
	}, lendingtest.Calls(t, c))
	assert.Contains(t, text, "Repaid: max USDC\nRate Mode: variable\n")
}

func TestSetCollateral(t *testing.T) {
	c := market(t)
	_, err := doSetCollateral(context.Background(), c.Wallet(t), collateralInput{TokenAddress: usdc.Hex()})
	assert.EqualError(t, err, "use_as_collateral is required")
	on := true
	text, err := doSetCollateral(context.Background(), c.Wallet(t), collateralInput{TokenAddress: usdc.Hex(), UseAsCollateral: &on})
	require.NoError(t, err)
	assert.Equal(t, []string{poolCall("setUserUseReserveAsCollateral", usdc, true)}, lendingtest.Calls(t, c))
	assert.Contains(t, text, "Enabled USDC as collateral\n")
}

func TestUnsupportedNetwork(t *testing.T) {
	c := chaintest.New(t, chaintest.Config{NetworkID: "base-sepolia"})
	_, err := doSupply(context.Background(), c.Wallet(t), supplyInput{TokenAddress: usdc.Hex(), Amount: "1"})
	assert.EqualError(t, err, "network base-sepolia is not supported by Aave V3. Supported networks: "+
		"ethereum-mainnet, polygon-mainnet, arbitrum-mainnet, optimism-mainnet, base-mainnet, bnb-mainnet")
}

func TestAccountDataTool(t *testing.T) {
	c := market(t)
	text, isErr, err := tooltest.Call(c.Context(), getUserAccountData, map[string]any{"wallet_address": c.Addr.Hex()})
	require.NoError(t, err)
	require.False(t, isErr, text)
	assert.Equal(t, "**Aave V3 Account Data** (base-mainnet)\n"+
		"Address: "+c.Addr.Hex()+"\n"+
		"Total Collateral: $1,234.57\n"+
		"Total Debt: $0.00\n"+
		"Available to Borrow: $500.00\n"+
		"Liquidation Threshold: 82.50%\n"+
		"LTV: 80.00%\n"+
		"Health Factor: ∞ (no borrows)", text)

	text, isErr, err = tooltest.Call(c.Context(), getUserAccountData, map[string]any{"wallet_address": "0x000000000000000000000000000000000000bEEF"})
	require.NoError(t, err)
	assert.True(t, isErr)
	assert.Contains(t, text, "failed to get account data: wallet is not one of this team's wallets")
}

func TestReserveDataTool(t *testing.T) {
	c := market(t)
	text, isErr, err := tooltest.Call(c.Context(), getReserveData, map[string]any{"token_address": usdc.Hex()})
	require.NoError(t, err)
	require.False(t, isErr, text)
	assert.Equal(t, "**Aave V3 Reserve Data — USDC** (base-mainnet)\n"+
		"Status: Active\n"+
		"Supply APY: 3.50%\n"+
		"Variable Borrow APY: 5.20%\n"+
		"Stable Borrow APY: 0.00%\n"+
		"Total Supplied: 5000000 USDC\n"+
		"Total Borrowed: 1234.5 USDC\n"+
		"LTV: 75.00%\n"+
		"Liquidation Threshold: 78.00%\n"+
		"Liquidation Bonus: 105.00%\n"+
		"Reserve Factor: 10.00%\n"+
		"Collateral Enabled: true\n"+
		"Borrowing Enabled: true\n"+
		"Stable Borrow Enabled: false", text)

	text, isErr, err = tooltest.Call(c.Context(), getReserveData, map[string]any{"token_address": usdc.Hex(), "network_id": "solana"})
	require.NoError(t, err)
	assert.True(t, isErr)
	assert.Contains(t, text, "failed to get reserve data: network solana is not supported by Aave V3")
}

func TestSupplyTool(t *testing.T) {
	c := market(t)
	in := map[string]any{"wallet_address": c.Addr.Hex(), "token_address": usdc.Hex(), "amount": "2"}
	text, isErr, err := tooltest.Call(c.Context(), supply, in)
	require.NoError(t, err)
	require.False(t, isErr, text)
	assert.Contains(t, text, "Supplied: 2 USDC")

	text, isErr, err = tooltest.Call(c.GuestContext(), supply, in)
	require.NoError(t, err)
	assert.True(t, isErr)
	assert.Contains(t, text, "supply failed: Signing is not allowed")
}

func TestFormatting(t *testing.T) {
	assert.Equal(t, "$1,234,567.00", usd(big.NewInt(123_456_700_000_000)))
	assert.Equal(t, "$0.01", usd(big.NewInt(1_000_000)))
	assert.Equal(t, "1.2346", healthFactor(big.NewInt(1_234_567_890_000_000_000)))
}
