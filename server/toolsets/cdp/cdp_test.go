package cdp

import (
	"math/big"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/params"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/crestalnetwork/intentkit/server/models"
	"github.com/crestalnetwork/intentkit/server/tool"
	"github.com/crestalnetwork/intentkit/server/tool/tooltest"
	"github.com/crestalnetwork/intentkit/server/toolsets/internal/chaintest"
)

var recipient = common.HexToAddress("0x000000000000000000000000000000000000bEEF")

func setup(t *testing.T, provider string) *chaintest.Chain {
	c := chaintest.New(t, chaintest.Config{Provider: provider})
	c.Install(t)
	return c
}

func call(t *testing.T, c *chaintest.Chain, tl *tool.Tool, in map[string]any) (string, bool) {
	t.Helper()
	in["wallet_address"] = c.Addr.Hex()
	text, isErr, err := tooltest.Call(c.Context(), tl, in)
	require.NoError(t, err)
	return text, isErr
}

func TestRegistered(t *testing.T) {
	ts, ok := tool.Get("cdp")
	require.True(t, ok)
	assert.Equal(t, "Wallet Operations", ts.Title)
	assert.True(t, ts.Wallet)
	assert.Equal(t, "cdp.png", ts.Icon)
	assert.NotEmpty(t, ts.IconData)
	assert.True(t, nativeTransfer.TeamOnly)
	assert.True(t, getBalance.Parallel)
	assert.True(t, getWalletDetails.Parallel)
}

func TestReads(t *testing.T) {
	c := setup(t, models.WalletProviderCDP)
	text, isErr := call(t, c, getBalance, map[string]any{})
	require.False(t, isErr, text)
	assert.Equal(t, "Native balance at address "+c.Addr.Hex()+":\n- 1000000000000000000000 wei\n- 1000 ETH", text)

	text, isErr = call(t, c, getWalletDetails, map[string]any{})
	require.False(t, isErr, text)
	assert.Equal(t, `Wallet Details:
- Provider: CDP (Coinbase Developer Platform)
- Address: `+c.Addr.Hex()+`
- Network:
  * Name: Sim
  * Network ID: `+c.Net.ID+`
  * Chain ID: 1337
- Native Balance: 1000000000000000000000 wei
- Native Balance: 1000 ETH`, text)
}

func TestTransfer(t *testing.T) {
	c := setup(t, models.WalletProviderCDP)
	text, isErr := call(t, c, nativeTransfer, map[string]any{"to": recipient.Hex(), "value": "1.25"})
	require.False(t, isErr, text)
	assert.Contains(t, text, "Transferred 1.25 ETH to "+recipient.Hex()+"\nTransaction hash: 0x")
	assert.Equal(t, new(big.Int).Mul(big.NewInt(125), big.NewInt(params.Ether/100)), c.Balance(t, recipient))

	text, isErr = call(t, c, nativeTransfer, map[string]any{"to": recipient.Hex(), "value": "100000"})
	assert.True(t, isErr)
	assert.Contains(t, text, "insufficient balance. Requested to send 100000")

	text, isErr = call(t, c, nativeTransfer, map[string]any{"to": "nope", "value": "1"})
	assert.True(t, isErr)
	assert.Contains(t, text, "Invalid address")
}

func TestOnlyCDPWallets(t *testing.T) {
	c := setup(t, models.WalletProviderNative)
	for _, tl := range []*tool.Tool{getBalance, getWalletDetails, nativeTransfer} {
		text, isErr := call(t, c, tl, map[string]any{"to": recipient.Hex(), "value": "1"})
		assert.True(t, isErr, tl.Name)
		assert.Contains(t, text, "only available when the wallet provider is 'cdp'", tl.Name)
	}
	assert.Zero(t, c.Balance(t, recipient).Sign())
}
