package erc721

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
	"github.com/crestalnetwork/intentkit/server/wallets"
)

var (
	nftAddr   = common.HexToAddress("0x00000000000000000000000000000000000b0001")
	recipient = common.HexToAddress("0x000000000000000000000000000000000000bEEF")
)

func setup(t *testing.T) *chaintest.Chain {
	c := chaintest.New(t, chaintest.Config{Alloc: types.GenesisAlloc{nftAddr: chaintest.Code(chaintest.NFTCode)}})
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
	ts, ok := tool.Get("erc721")
	require.True(t, ok)
	assert.True(t, ts.Wallet)
	assert.NotEmpty(t, ts.IconData)
	assert.True(t, mint.TeamOnly)
	assert.True(t, transfer.TeamOnly)
	assert.True(t, getBalance.Parallel)
	for _, tl := range ts.Tools {
		prop := tl.Info().Parameters["wallet_address"].(map[string]any)
		assert.Equal(t, wallets.AddressArgDescription, prop["description"])
	}
	assert.NotContains(t, transfer.Info().Required, "from_address")
}

func TestMintBalanceTransfer(t *testing.T) {
	c := setup(t)
	w := c.Addr.Hex()

	text, isErr := call(t, c, mint, map[string]any{"wallet_address": w, "contract_address": nftAddr.Hex(), "destination": w})
	require.False(t, isErr, text)
	assert.Contains(t, text, "Successfully minted NFT from contract "+nftAddr.Hex()+" to "+w+"\nTransaction hash: 0x")

	text, isErr = call(t, c, getBalance, map[string]any{"wallet_address": w, "contract_address": nftAddr.Hex()})
	require.False(t, isErr, text)
	assert.Equal(t, "Balance of NFTs for contract "+nftAddr.Hex()+" at address "+w+" is 1", text)

	// The mock mints token id 1; minting it again reverts.
	text, isErr = call(t, c, mint, map[string]any{"wallet_address": w, "contract_address": nftAddr.Hex(), "destination": w})
	assert.True(t, isErr)
	assert.Contains(t, text, "may not support this mint function")

	text, isErr = call(t, c, mint, map[string]any{"wallet_address": w, "contract_address": nftAddr.Hex(), "destination": nftAddr.Hex()})
	assert.True(t, isErr)
	assert.Contains(t, text, "same as the contract address")

	text, isErr = call(t, c, transfer, map[string]any{"wallet_address": w, "contract_address": nftAddr.Hex(),
		"token_id": "1", "destination": recipient.Hex()})
	require.False(t, isErr, text)
	assert.Contains(t, text, "Successfully transferred NFT "+nftAddr.Hex()+" with tokenId 1 to "+recipient.Hex())
	owner := c.Call(t, nftAddr, chaintest.NFTABI, "ownerOf", big.NewInt(1))
	assert.Equal(t, recipient, owner[0])

	text, isErr = call(t, c, getBalance, map[string]any{"wallet_address": w, "contract_address": nftAddr.Hex(), "address": recipient.Hex()})
	require.False(t, isErr, text)
	assert.Contains(t, text, recipient.Hex()+" is 1")

	// No longer the owner.
	text, isErr = call(t, c, transfer, map[string]any{"wallet_address": w, "contract_address": nftAddr.Hex(),
		"token_id": "1", "destination": recipient.Hex()})
	assert.True(t, isErr)
	assert.Contains(t, text, "with tokenId 1")

	text, isErr = call(t, c, transfer, map[string]any{"wallet_address": w, "contract_address": nftAddr.Hex(),
		"token_id": "one", "destination": recipient.Hex()})
	assert.True(t, isErr)
	assert.Contains(t, text, "invalid token_id")

	ctx := c.GuestContext()
	text, isErr, err := tooltest.Call(ctx, mint, map[string]any{"wallet_address": w, "contract_address": nftAddr.Hex(), "destination": w})
	require.NoError(t, err)
	assert.True(t, isErr)
	assert.Contains(t, text, "Signing is not allowed")
}
