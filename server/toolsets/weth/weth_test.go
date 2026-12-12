package weth

import (
	"math/big"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/params"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/crestalnetwork/intentkit/server/tool"
	"github.com/crestalnetwork/intentkit/server/tool/tooltest"
	"github.com/crestalnetwork/intentkit/server/toolsets/internal/chaintest"
	"github.com/crestalnetwork/intentkit/server/toolsets/internal/onchain"
)

// wethAddr is WETH on Base; the simulated chain stands in for base-sepolia.
var wethAddr = common.HexToAddress("0x4200000000000000000000000000000000000006")

func setup(t *testing.T) *chaintest.Chain {
	c := chaintest.New(t, chaintest.Config{NetworkID: "base-sepolia",
		Alloc: types.GenesisAlloc{wethAddr: chaintest.Code(chaintest.WETHCode)}})
	c.Install(t)
	return c
}

func call(t *testing.T, c *chaintest.Chain, tl *tool.Tool, in map[string]any) (string, bool) {
	t.Helper()
	text, isErr, err := tooltest.Call(c.Context(), tl, in)
	require.NoError(t, err)
	return text, isErr
}

func TestRegistered(t *testing.T) {
	ts, ok := tool.Get("weth")
	require.True(t, ok)
	assert.True(t, ts.Wallet)
	assert.NotEmpty(t, ts.IconData)
	assert.True(t, wrapEth.TeamOnly)
	assert.True(t, unwrapEth.TeamOnly)
}

func TestWrapUnwrap(t *testing.T) {
	c := setup(t)
	w := c.Addr.Hex()
	ether := big.NewInt(params.Ether)

	text, isErr := call(t, c, wrapEth, map[string]any{"wallet_address": w, "amount_to_wrap": "2"})
	require.False(t, isErr, text)
	assert.Contains(t, text, "Wrapped 2 ETH to WETH.\nTransaction hash: 0x")
	assert.Equal(t, new(big.Int).Mul(big.NewInt(2), ether), c.TokenBalance(t, wethAddr, c.Addr))

	text, isErr = call(t, c, unwrapEth, map[string]any{"wallet_address": w, "amount_to_unwrap": "0.5"})
	require.False(t, isErr, text)
	assert.Contains(t, text, "Unwrapped 0.5 WETH to ETH.")
	assert.Equal(t, new(big.Int).Mul(big.NewInt(15), big.NewInt(params.Ether/10)), c.TokenBalance(t, wethAddr, c.Addr))

	text, isErr = call(t, c, unwrapEth, map[string]any{"wallet_address": w, "amount_to_unwrap": "5"})
	assert.True(t, isErr)
	assert.Contains(t, text, "insufficient WETH balance. Requested to unwrap 5 WETH, but only 1.5 WETH is available")

	text, isErr = call(t, c, wrapEth, map[string]any{"wallet_address": w, "amount_to_wrap": "5000"})
	assert.True(t, isErr)
	assert.Contains(t, text, "insufficient ETH balance. Requested to wrap 5000 ETH")

	text, isErr = call(t, c, wrapEth, map[string]any{"wallet_address": w, "amount_to_wrap": "abc"})
	assert.True(t, isErr)
	assert.Contains(t, text, "Invalid amount")
}

func TestUnsupportedNetwork(t *testing.T) {
	c := chaintest.New(t, chaintest.Config{})
	c.Install(t)
	text, isErr := call(t, c, wrapEth, map[string]any{"wallet_address": c.Addr.Hex(), "amount_to_wrap": "1"})
	assert.True(t, isErr)
	assert.Contains(t, text, "WETH not supported on network "+c.Net.ID)
}

func TestWETHTable(t *testing.T) {
	for id, want := range map[string]string{
		"base-mainnet":     "0x4200000000000000000000000000000000000006",
		"ethereum-mainnet": "0xC02aaA39b223FE8D0A0e5C4F27eAD9083C756Cc2",
		"arbitrum-mainnet": "0x82aF49447D8a07e3bd95BD0d56f35241523fBab1",
	} {
		addr, ok := onchain.TokenAddress(id, "WETH")
		require.True(t, ok, id)
		assert.Equal(t, want, addr.Hex())
	}
	_, ok := onchain.TokenAddress("polygon-mainnet", "WETH")
	assert.False(t, ok)
}
