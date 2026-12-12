package erc20

import (
	"context"
	"math/big"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/crestalnetwork/intentkit/server/internal/testdb"
	"github.com/crestalnetwork/intentkit/server/models"
	"github.com/crestalnetwork/intentkit/server/tool"
	"github.com/crestalnetwork/intentkit/server/tool/tooltest"
	"github.com/crestalnetwork/intentkit/server/toolsets/internal/chaintest"
	"github.com/crestalnetwork/intentkit/server/wallets"
)

var (
	tokenAddr = common.HexToAddress("0x00000000000000000000000000000000000a0001")
	otherAddr = common.HexToAddress("0x00000000000000000000000000000000000a0002")
	recipient = common.HexToAddress("0x000000000000000000000000000000000000bEEF")
)

func newChain(t *testing.T, env *tool.Env) *chaintest.Chain {
	c := chaintest.New(t, chaintest.Config{Env: env, Alloc: types.GenesisAlloc{
		tokenAddr: chaintest.Code(chaintest.TokenCode),
		otherAddr: chaintest.Code(chaintest.TokenCode),
	}})
	c.Transact(t, tokenAddr, chaintest.TokenABI, nil, "mint", c.Addr, big.NewInt(1_500_000)) // 1.5 TT
	return c
}

func call(t *testing.T, ctx context.Context, tl *tool.Tool, in map[string]any) (string, bool) {
	t.Helper()
	text, isErr, err := tooltest.Call(ctx, tl, in)
	require.NoError(t, err)
	return text, isErr
}

func TestRegistered(t *testing.T) {
	ts, ok := tool.Get("erc20")
	require.True(t, ok)
	assert.True(t, ts.Wallet)
	assert.True(t, ts.Web3)
	assert.NotEmpty(t, ts.IconData)
	assert.Equal(t, "erc20.svg", ts.Icon)
	assert.True(t, transfer.TeamOnly)
	assert.True(t, getBalance.Parallel)
	assert.False(t, getBalance.TeamOnly)
	for _, tl := range []*tool.Tool{transfer, getBalance} {
		prop := tl.Info().Parameters["wallet_address"].(map[string]any)
		assert.Equal(t, wallets.AddressArgDescription, prop["description"])
	}
	assert.NotContains(t, getBalance.Info().Required, "address")
	assert.NotContains(t, getTokenAddress.Info().Required, "network_id")
}

func TestGetBalance(t *testing.T) {
	c := newChain(t, nil)
	c.Install(t)
	ctx := c.Context()

	text, isErr := call(t, ctx, getBalance, map[string]any{"wallet_address": c.Addr.Hex(), "contract_address": tokenAddr.Hex()})
	require.False(t, isErr, text)
	assert.Equal(t, "Balance of Test Token (TT) at address "+c.Addr.Hex()+" is 1.5 (contract: "+tokenAddr.Hex()+")", text)

	text, isErr = call(t, ctx, getBalance, map[string]any{"wallet_address": c.Addr.Hex(), "contract_address": tokenAddr.Hex(),
		"address": recipient.Hex()})
	require.False(t, isErr, text)
	assert.Contains(t, text, recipient.Hex()+" is 0 ")

	// Guests may read.
	text, isErr = call(t, c.GuestContext(), getBalance, map[string]any{"wallet_address": c.Addr.Hex(), "contract_address": tokenAddr.Hex()})
	assert.False(t, isErr, text)

	text, isErr = call(t, ctx, getBalance, map[string]any{"wallet_address": c.Addr.Hex(), "contract_address": recipient.Hex()})
	assert.True(t, isErr)
	assert.Contains(t, text, "could not fetch token details")

	text, isErr = call(t, ctx, getBalance, map[string]any{"wallet_address": recipient.Hex(), "contract_address": tokenAddr.Hex()})
	assert.True(t, isErr)
	assert.Contains(t, text, "not one of this team's wallets")

	text, isErr = call(t, ctx, getBalance, map[string]any{"wallet_address": c.Addr.Hex(), "contract_address": "0x123"})
	assert.True(t, isErr)
	assert.Contains(t, text, "Invalid address")
}

func TestTransfer(t *testing.T) {
	c := newChain(t, nil)
	c.Install(t)
	ctx := c.Context()
	in := func(dest, amount string) map[string]any {
		return map[string]any{"wallet_address": c.Addr.Hex(), "contract_address": tokenAddr.Hex(),
			"destination_address": dest, "amount": amount}
	}

	text, isErr := call(t, ctx, transfer, in(recipient.Hex(), "0.5"))
	require.False(t, isErr, text)
	assert.Contains(t, text, "Transferred 0.5 of Test Token ("+tokenAddr.Hex()+") to "+recipient.Hex()+".\nTransaction hash: 0x")
	assert.Contains(t, text, "Explorer: https://sim.example/tx/0x")
	assert.Equal(t, big.NewInt(500_000), c.TokenBalance(t, tokenAddr, recipient))
	assert.Equal(t, big.NewInt(1_000_000), c.TokenBalance(t, tokenAddr, c.Addr))

	for _, tc := range []struct{ dest, amount, want string }{
		{recipient.Hex(), "2", "insufficient Test Token"},
		{recipient.Hex(), "0.0000001", "more than 6 decimal places"},
		{recipient.Hex(), "0", "greater than zero"},
		{recipient.Hex(), "-1", "must not be negative"},
		{tokenAddr.Hex(), "0.1", "destination is the token contract"},
		{otherAddr.Hex(), "0.1", "destination is an ERC20 token contract"},
	} {
		text, isErr := call(t, ctx, transfer, in(tc.dest, tc.amount))
		assert.True(t, isErr, tc.want)
		assert.Contains(t, text, tc.want)
	}
	assert.Equal(t, big.NewInt(1_000_000), c.TokenBalance(t, tokenAddr, c.Addr), "failed transfers move nothing")

	text, isErr = call(t, c.GuestContext(), transfer, in(recipient.Hex(), "0.1"))
	assert.True(t, isErr)
	assert.Contains(t, text, "Signing is not allowed")
}

func TestGetTokenAddress(t *testing.T) {
	ctx := tooltest.Context(tooltest.Env(t))
	text, isErr := call(t, ctx, getTokenAddress, map[string]any{"symbol": "usdc"})
	require.False(t, isErr, text)
	assert.Equal(t, "Token address for USDC on base-mainnet: 0x833589fCD6eDb6E08f4c7C32D4f71b54bdA02913", text)

	text, isErr = call(t, ctx, getTokenAddress, map[string]any{"symbol": "USDC", "network_id": "polygon"})
	require.False(t, isErr, text)
	assert.Equal(t, "Token address for USDC on polygon: 0x3c499c542cEF5E3811e1192ce70d8cC03d5c3359", text)

	text, isErr = call(t, ctx, getTokenAddress, map[string]any{"symbol": "DOGE", "network_id": "base-sepolia"})
	assert.True(t, isErr)
	assert.Contains(t, text, `"DOGE" not found on base-sepolia. Available token symbols: USDC, EURC, CBBTC, WETH`)

	text, isErr = call(t, ctx, getTokenAddress, map[string]any{"symbol": "USDC", "network_id": "bnb-mainnet"})
	assert.True(t, isErr)
	assert.Contains(t, text, "No token symbols are configured for network bnb-mainnet")
}

// TestTransferThroughDatabase runs the real wallet resolution: the wallet
// row is looked up in the team's wallets and opened for signing.
func TestTransferThroughDatabase(t *testing.T) {
	db := testdb.New(t)
	env := tooltest.Env(t)
	env.DB = db
	c := newChain(t, env)
	require.NoError(t, models.CreateTeamWallet(context.Background(), db, c.Row()))
	ctx := c.Context()

	text, isErr := call(t, ctx, transfer, map[string]any{"wallet_address": c.Addr.Hex(), "contract_address": tokenAddr.Hex(),
		"destination_address": recipient.Hex(), "amount": "1"})
	require.False(t, isErr, text)
	assert.Equal(t, big.NewInt(1_000_000), c.TokenBalance(t, tokenAddr, recipient))

	text, isErr = call(t, ctx, getBalance, map[string]any{"wallet_address": c.Addr.Hex(), "contract_address": tokenAddr.Hex()})
	require.False(t, isErr, text)
	assert.Contains(t, text, " is 0.5 ")

	text, isErr = call(t, ctx, getBalance, map[string]any{"wallet_address": recipient.Hex(), "contract_address": tokenAddr.Hex()})
	assert.True(t, isErr)
	assert.Contains(t, text, "is not one of this team's wallets")

	text, isErr = call(t, c.GuestContext(), transfer, map[string]any{"wallet_address": c.Addr.Hex(), "contract_address": tokenAddr.Hex(),
		"destination_address": recipient.Hex(), "amount": "0.1"})
	assert.True(t, isErr)
	assert.Contains(t, text, "Signing is not allowed")
}
