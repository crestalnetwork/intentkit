package superfluid

import (
	"math/big"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/crestalnetwork/intentkit/server/tool"
	"github.com/crestalnetwork/intentkit/server/tool/tooltest"
	"github.com/crestalnetwork/intentkit/server/toolsets/internal/chaintest"
)

var (
	superToken = common.HexToAddress("0x00000000000000000000000000000000000d0001")
	recipient  = common.HexToAddress("0x000000000000000000000000000000000000bEEF")
)

func TestRegistered(t *testing.T) {
	ts, ok := tool.Get("superfluid")
	require.True(t, ok)
	assert.True(t, ts.Wallet)
	assert.Equal(t, []string{"DeFi"}, ts.Tags)
	for _, tl := range ts.Tools {
		assert.True(t, tl.TeamOnly, tl.Name)
	}
}

func TestFlows(t *testing.T) {
	c := chaintest.New(t, chaintest.Config{Alloc: types.GenesisAlloc{forwarder: chaintest.Code(chaintest.FlowForwarderCode)}})
	c.Install(t)
	ctx := c.Context()
	run := func(tl *tool.Tool, in map[string]any) (string, bool) {
		in["wallet_address"] = c.Addr.Hex()
		in["token_address"] = superToken.Hex()
		in["recipient"] = recipient.Hex()
		text, isErr, err := tooltest.Call(ctx, tl, in)
		require.NoError(t, err)
		return text, isErr
	}
	rate := func() *big.Int {
		return c.Call(t, forwarder, chaintest.FlowABI, "getFlowrate", superToken, c.Addr, recipient)[0].(*big.Int)
	}

	text, isErr := run(createFlow, map[string]any{"flow_rate": "385802469135802"})
	require.False(t, isErr, text)
	assert.Contains(t, text, "Flow created successfully.\nToken: "+superToken.Hex()+"\nRecipient: "+recipient.Hex()+
		"\nFlow rate: 385802469135802 wei/second\nTransaction hash: 0x")
	assert.Equal(t, big.NewInt(385802469135802), rate())

	text, isErr = run(createFlow, map[string]any{"flow_rate": "1"})
	assert.True(t, isErr)
	assert.Contains(t, text, "error creating flow")

	text, isErr = run(updateFlow, map[string]any{"new_flow_rate": "1000"})
	require.False(t, isErr, text)
	assert.Contains(t, text, "New flow rate: 1000 wei/second")
	assert.Equal(t, big.NewInt(1000), rate())

	text, isErr = run(deleteFlow, map[string]any{})
	require.False(t, isErr, text)
	assert.Contains(t, text, "Flow deleted successfully.")
	assert.Zero(t, rate().Sign())

	text, isErr = run(deleteFlow, map[string]any{})
	assert.True(t, isErr)
	assert.Contains(t, text, "error deleting flow")

	for _, bad := range []string{"1.5", "-1", "0", "abc", "39614081257132168796771975168"} {
		text, isErr = run(createFlow, map[string]any{"flow_rate": bad})
		assert.True(t, isErr, bad)
		assert.Contains(t, text, "invalid flow rate", bad)
	}
}
