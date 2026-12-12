package morpho

import (
	"context"
	"math/big"
	"strings"
	"testing"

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
	usdc     = common.HexToAddress("0x833589fCD6eDb6E08f4c7C32D4f71b54bdA02913")
	weth     = common.HexToAddress("0x4200000000000000000000000000000000000006")
	vault    = common.HexToAddress("0x000000000000000000000000000000000000Fa01")
	receiver = common.HexToAddress("0x000000000000000000000000000000000000bEEF")
	marketID = "0x" + strings.Repeat("ab", 32)
	params   = marketParams{
		LoanToken: usdc, CollateralToken: weth,
		Oracle: common.HexToAddress("0x01"), Irm: common.HexToAddress("0x02"),
		Lltv: big.NewInt(860_000_000_000_000_000),
	}
)

func TestRegistered(t *testing.T) {
	ts, ok := tool.Get("morpho")
	require.True(t, ok)
	assert.Equal(t, "Morpho", ts.Title)
	assert.True(t, ts.Wallet)
	assert.Equal(t, []string{"DeFi"}, ts.Tags)
	assert.NotEmpty(t, ts.IconData)
	reads := map[string]bool{"morpho_get_vault_data": true, "morpho_get_position": true}
	var names []string
	for _, tl := range ts.Tools {
		names = append(names, tl.Name)
		assert.Equal(t, !reads[tl.Name], tl.TeamOnly, tl.Name)
		assert.Equal(t, reads[tl.Name], tl.Parallel, tl.Name)
		if p, ok := tl.Info().Parameters["wallet_address"].(map[string]any); ok {
			assert.Equal(t, wallets.AddressArgDescription, p["description"], tl.Name)
		}
	}
	assert.Equal(t, []string{
		"morpho_deposit", "morpho_withdraw", "morpho_get_vault_data", "morpho_supply_collateral",
		"morpho_withdraw_collateral", "morpho_borrow", "morpho_repay", "morpho_get_position",
	}, names)
}

// TestABIGoldens checks the encoder, MarketParams tuple included, against
// calldata made by Foundry's cast for the params above.
func TestABIGoldens(t *testing.T) {
	wallet := common.HexToAddress("0xFE3B557E8Fb62b89F4916B721be55cEb828dBd73")
	pack := func(a interface {
		Pack(string, ...any) ([]byte, error)
	}, method string, args ...any) string {
		data, err := a.Pack(method, args...)
		require.NoError(t, err)
		return hexutil.Encode(data)
	}
	n := big.NewInt(1000)
	const tuple = "000000000000000000000000833589fcd6edb6e08f4c7c32d4f71b54bda02913" +
		"0000000000000000000000004200000000000000000000000000000000000006" +
		"0000000000000000000000000000000000000000000000000000000000000001" +
		"0000000000000000000000000000000000000000000000000000000000000002" +
		"0000000000000000000000000000000000000000000000000bef55718ad60000"
	const w = "000000000000000000000000fe3b557e8fb62b89f4916b721be55ceb828dbd73"
	const thousand = "00000000000000000000000000000000000000000000000000000000000003e8"
	const zero = "0000000000000000000000000000000000000000000000000000000000000000"
	// supplyCollateral(params, 1000, wallet, 0x)
	assert.Equal(t, "0x238d6579"+tuple+thousand+w+
		"0000000000000000000000000000000000000000000000000000000000000100"+zero,
		pack(blueABI, "supplyCollateral", params, n, wallet, []byte{}))
	// withdrawCollateral(params, 1000, wallet, wallet)
	assert.Equal(t, "0x8720316d"+tuple+thousand+w+w, pack(blueABI, "withdrawCollateral", params, n, wallet, wallet))
	// borrow(params, 1000, 0, wallet, wallet)
	assert.Equal(t, "0x50d8cd4b"+tuple+thousand+zero+w+w, pack(blueABI, "borrow", params, n, new(big.Int), wallet, wallet))
	// repay(params, 0, 777, wallet, 0x)
	assert.Equal(t, "0x20b76e81"+tuple+zero+
		"0000000000000000000000000000000000000000000000000000000000000309"+w+
		"0000000000000000000000000000000000000000000000000000000000000120"+zero,
		pack(blueABI, "repay", params, new(big.Int), big.NewInt(777), wallet, []byte{}))
	// deposit(1e6, receiver) and withdraw(1e6, receiver, wallet)
	assert.Equal(t, "0x6e553f6500000000000000000000000000000000000000000000000000000000000f4240000000000000000000000000000000000000000000000000000000000000beef",
		pack(vaultABI, "deposit", big.NewInt(1e6), receiver))
	assert.Equal(t, "0xb460af9400000000000000000000000000000000000000000000000000000000000f4240000000000000000000000000000000000000000000000000000000000000beef"+w,
		pack(vaultABI, "withdraw", big.NewInt(1e6), receiver, wallet))
	for method, sel := range map[string]string{"idToMarketParams": "0x2c3c9157", "position": "0x93c52062", "market": "0x5c60e39a"} {
		assert.Equal(t, sel, hexutil.Encode(blueABI.Methods[method].ID), method)
	}
	for method, sel := range map[string]string{"totalAssets": "0x01e1d114", "asset": "0x38d52e0f", "totalSupply": "0x18160ddd", "convertToAssets": "0x07a2d13a"} {
		assert.Equal(t, sel, hexutil.Encode(vaultABI.Methods[method].ID), method)
	}
}

func blue(p marketParams, borrowShares int64) types.Account {
	b := big.NewInt
	return lendingtest.Mock(
		lendingtest.Returns(blueABI, "idToMarketParams", p.LoanToken, p.CollateralToken, p.Oracle, p.Irm, p.Lltv),
		lendingtest.Returns(blueABI, "position", b(500_000_000_000_000), b(borrowShares), b(1_500_000_000_000_000_000)),
		lendingtest.Returns(blueABI, "market", b(1_000_000_000), b(1_000_000_000_000_000), b(2_000_000), b(1000), b(0), b(0)),
	)
}

// protocol deploys the Morpho mocks on a simulated chain served as network,
// with the onchain seams pointed at its wallet (250 USDC/WETH base units).
func protocol(t *testing.T, network string, blueMock types.Account) *chaintest.Chain {
	t.Helper()
	c := chaintest.New(t, chaintest.Config{NetworkID: network, Alloc: types.GenesisAlloc{
		usdc:       lendingtest.ERC20(6, "USDC", 0, 250_000_000),
		weth:       lendingtest.ERC20(18, "WETH", 0, 250_000_000),
		morphoBlue: blueMock,
		vault: lendingtest.Mock(
			lendingtest.Returns(vaultABI, "asset", usdc),
			lendingtest.Returns(vaultABI, "totalAssets", big.NewInt(12_345_678_900)),
			lendingtest.Returns(vaultABI, "totalSupply", new(big.Int).Mul(big.NewInt(12_000), big.NewInt(1e18))),
			lendingtest.Returns(vaultABI, "convertToAssets", big.NewInt(1_028_806)),
		),
	}})
	c.Install(t)
	return c
}

func approveCall(token, spender common.Address, amount int64) string {
	return lendingtest.Packed(token, wallets.ERC20ABI, "approve", spender, big.NewInt(amount))
}

func blueCall(method string, args ...any) string {
	return lendingtest.Packed(morphoBlue, blueABI, method, args...)
}

func TestSupplyCollateral(t *testing.T) {
	c := protocol(t, "base-mainnet", blue(params, 777))
	text, err := doSupplyCollateral(context.Background(), c.Wallet(t),
		supplyCollateralInput{MarketID: marketID, Amount: "0.000000000000001"})
	require.NoError(t, err)
	assert.Equal(t, []string{
		approveCall(weth, morphoBlue, 1000),
		blueCall("supplyCollateral", params, big.NewInt(1000), c.Addr, []byte{}),
	}, lendingtest.Calls(t, c))
	assert.Equal(t, "**Morpho Blue Supply Collateral**\nSupplied: 0.000000000000001 WETH\nMarket: "+marketID+
		"\nTx: "+lendingtest.LastTx(t, c).Hex(), text)
}

func TestWithdrawCollateralAndBorrow(t *testing.T) {
	c := protocol(t, "base-mainnet", blue(params, 777))
	w := c.Wallet(t)
	text, err := doWithdrawCollateral(context.Background(), w, withdrawCollateralInput{MarketID: marketID, Amount: "0.000000000000001"})
	require.NoError(t, err)
	assert.Contains(t, text, "Withdrawn: 0.000000000000001 WETH\n")
	text, err = doBorrow(context.Background(), w, borrowInput{MarketID: marketID, Amount: "0.001"})
	require.NoError(t, err)
	assert.Contains(t, text, "Borrowed: 0.001 USDC\n")
	assert.Equal(t, []string{
		blueCall("withdrawCollateral", params, big.NewInt(1000), c.Addr, c.Addr),
		blueCall("borrow", params, big.NewInt(1000), new(big.Int), c.Addr, c.Addr),
	}, lendingtest.Calls(t, c), "no approvals")
}

func TestRepayMax(t *testing.T) {
	c := protocol(t, "base-mainnet", blue(params, 777))
	text, err := doRepay(context.Background(), c.Wallet(t), repayInput{MarketID: marketID, Amount: "max"})
	require.NoError(t, err)
	assert.Equal(t, []string{
		approveCall(usdc, morphoBlue, 250_000_000), // the balance, not unlimited
		blueCall("repay", params, new(big.Int), big.NewInt(777), c.Addr, []byte{}),
	}, lendingtest.Calls(t, c))
	assert.Contains(t, text, "Repaid: max USDC\n")

	c = protocol(t, "base-mainnet", blue(params, 0))
	text, err = doRepay(context.Background(), c.Wallet(t), repayInput{MarketID: marketID, Amount: "max"})
	require.NoError(t, err)
	assert.Equal(t, "No debt to repay in this market.", text)
	assert.Empty(t, lendingtest.Calls(t, c))
}

func TestMarketErrors(t *testing.T) {
	c := protocol(t, "base-mainnet", blue(marketParams{Lltv: new(big.Int)}, 0))
	w := c.Wallet(t)
	_, err := doBorrow(context.Background(), w, borrowInput{MarketID: "0x1234", Amount: "1"})
	assert.EqualError(t, err, "market_id must be a 32-byte hex string (bytes32)")
	_, err = doBorrow(context.Background(), w, borrowInput{MarketID: marketID, Amount: "1"})
	assert.EqualError(t, err, "market "+marketID+" does not exist on Morpho Blue")

	c = protocol(t, "ethereum-mainnet", blue(params, 0))
	_, err = doBorrow(context.Background(), c.Wallet(t), borrowInput{MarketID: marketID, Amount: "1"})
	assert.EqualError(t, err, "network ethereum-mainnet is not supported by Morpho. Supported networks: base-mainnet, base-sepolia")
}

func TestVaultDepositAndWithdraw(t *testing.T) {
	c := protocol(t, "base-sepolia", blue(params, 0))
	w := c.Wallet(t)
	text, err := doDeposit(context.Background(), w, depositInput{
		VaultAddress: vault.Hex(), TokenAddress: usdc.Hex(), Assets: "1", Receiver: receiver.Hex()})
	require.NoError(t, err)
	assert.Equal(t, "Deposited 1 to Morpho Vault "+vault.Hex()+"\nReceiver: "+receiver.Hex()+
		"\nTransaction hash: "+lendingtest.LastTx(t, c).Hex(), text)
	text, err = doWithdraw(context.Background(), w, withdrawInput{VaultAddress: vault.Hex(), Assets: "1", Receiver: receiver.Hex()})
	require.NoError(t, err)
	assert.Contains(t, text, "Withdrawn 1 from Morpho Vault ")
	assert.Equal(t, []string{
		approveCall(usdc, vault, 1_000_000),
		lendingtest.Packed(vault, vaultABI, "deposit", big.NewInt(1e6), receiver),
		lendingtest.Packed(vault, vaultABI, "withdraw", big.NewInt(1e6), receiver, c.Addr), // the wallet owns the shares
	}, lendingtest.Calls(t, c))

	_, err = doDeposit(context.Background(), w, depositInput{
		VaultAddress: vault.Hex(), TokenAddress: weth.Hex(), Assets: "1", Receiver: receiver.Hex()})
	assert.ErrorContains(t, err, "is not the asset of vault")
}

func TestPositionTool(t *testing.T) {
	c := protocol(t, "base-mainnet", blue(params, 777))
	text, isErr, err := tooltest.Call(c.Context(), getPosition, map[string]any{"wallet_address": c.Addr.Hex(), "market_id": marketID})
	require.NoError(t, err)
	require.False(t, isErr, text)
	assert.Equal(t, "**Morpho Blue Position**\n"+
		"Market: "+marketID+"\n"+
		"User: "+c.Addr.Hex()+"\n"+
		"Supply: 500 USDC\n"+
		"Borrow: 1.554 USDC\n"+
		"Collateral: 1.5 WETH\n"+
		"LLTV: 86.00%\n"+
		"Network: base-mainnet", text)
}

func TestVaultDataTool(t *testing.T) {
	c := protocol(t, "base-mainnet", blue(params, 0))
	text, isErr, err := tooltest.Call(c.Context(), getVaultData, map[string]any{"vault_address": vault.Hex()})
	require.NoError(t, err)
	require.False(t, isErr, text)
	assert.Equal(t, "**MetaMorpho Vault Data**\n"+
		"Vault: "+vault.Hex()+"\n"+
		"Underlying Asset: USDC ("+usdc.Hex()+")\n"+
		"Total Assets: 12345.6789 USDC\n"+
		"Total Shares: 12000\n"+
		"Share Price: 1 share = 1.028806 USDC\n"+
		"Network: base-mainnet", text)
}

func TestBorrowTool(t *testing.T) {
	c := protocol(t, "base-mainnet", blue(params, 777))
	in := map[string]any{"wallet_address": c.Addr.Hex(), "market_id": marketID, "amount": "0.001"}
	text, isErr, err := tooltest.Call(c.Context(), borrow, in)
	require.NoError(t, err)
	require.False(t, isErr, text)

	text, isErr, err = tooltest.Call(c.GuestContext(), borrow, in)
	require.NoError(t, err)
	assert.True(t, isErr)
	assert.Contains(t, text, "borrow failed: Signing is not allowed")
}
