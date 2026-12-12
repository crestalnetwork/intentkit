package basename

import (
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/crestalnetwork/intentkit/server/tool"
	"github.com/crestalnetwork/intentkit/server/tool/tooltest"
	"github.com/crestalnetwork/intentkit/server/toolsets/internal/chaintest"
)

func TestRegistered(t *testing.T) {
	ts, ok := tool.Get("basename")
	require.True(t, ok)
	assert.True(t, ts.Wallet)
	assert.True(t, register.TeamOnly)
	assert.NotContains(t, register.Info().Required, "amount")
}

func TestNamehash(t *testing.T) {
	assert.Equal(t, common.Hash{}, namehash(""))
	assert.Equal(t, "0x93cdeb708b7545dc668eb9280176169d1c33cfd8ed6f04690a0bcc88a93fc4ae", namehash("eth").Hex())
	assert.Equal(t, "0xde9b09fd7c5f901e23a3f19fecc54828e9c848539801e86591bd9801b019f84f", namehash("foo.eth").Hex())
}

func TestNormalize(t *testing.T) {
	name, label, err := normalize(" MyName ", "base-sepolia")
	require.NoError(t, err)
	assert.Equal(t, "myname.basetest.eth", name)
	assert.Equal(t, "myname", label)
	name, _, err = normalize("myname.base.eth", "base-mainnet")
	require.NoError(t, err)
	assert.Equal(t, "myname.base.eth", name)

	_, _, err = normalize("myname.base.eth", "base-sepolia")
	assert.ErrorContains(t, err, "use the .basetest.eth suffix")
	_, _, err = normalize(".basetest.eth", "base-sepolia")
	assert.ErrorContains(t, err, "invalid basename")
	_, _, err = normalize("a.b", "base-sepolia")
	assert.ErrorContains(t, err, "invalid basename")
}

func TestRegister(t *testing.T) {
	dep := deployments["base-sepolia"]
	c := chaintest.New(t, chaintest.Config{NetworkID: "base-sepolia",
		Alloc: types.GenesisAlloc{dep.registrar: chaintest.Code(chaintest.RegistrarCode)}})
	c.Install(t)
	call := func(in map[string]any) (string, bool) {
		in["wallet_address"] = c.Addr.Hex()
		text, isErr, err := tooltest.Call(c.Context(), register, in)
		require.NoError(t, err)
		return text, isErr
	}

	text, isErr := call(map[string]any{"basename": "intentkit-test"})
	require.False(t, isErr, text)
	assert.Contains(t, text, "Successfully registered basename intentkit-test.basetest.eth for address "+c.Addr.Hex()+".\nTransaction hash: 0x")
	owner := c.Call(t, dep.registrar, chaintest.RegistrarABI, "owners", crypto.Keccak256Hash([]byte("intentkit-test")))
	assert.Equal(t, c.Addr, owner[0])

	text, isErr = call(map[string]any{"basename": "intentkit-test.basetest.eth"})
	assert.True(t, isErr)
	assert.Contains(t, text, "may already be taken")

	text, isErr = call(map[string]any{"basename": "other", "amount": "5000"})
	assert.True(t, isErr)
	assert.Contains(t, text, "Insufficient ETH balance. Registration requires 5000 ETH plus gas fees")
}

func TestRegisterUnsupportedNetwork(t *testing.T) {
	c := chaintest.New(t, chaintest.Config{})
	c.Install(t)
	text, isErr, err := tooltest.Call(c.Context(), register, map[string]any{"wallet_address": c.Addr.Hex(), "basename": "x"})
	require.NoError(t, err)
	assert.True(t, isErr)
	assert.Contains(t, text, "only supported on Base networks")
}
