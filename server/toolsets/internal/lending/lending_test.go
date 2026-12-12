package lending_test

import (
	"context"
	"math/big"
	"sync/atomic"
	"testing"

	"github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/hack-fan/x/xerr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/crestalnetwork/intentkit/server/toolsets/internal/chaintest"
	"github.com/crestalnetwork/intentkit/server/toolsets/internal/lending"
	"github.com/crestalnetwork/intentkit/server/toolsets/internal/lending/lendingtest"
	"github.com/crestalnetwork/intentkit/server/wallets"
)

var (
	spender  = common.HexToAddress("0x000000000000000000000000000000000000500d")
	reverter = common.HexToAddress("0x000000000000000000000000000000000000dEaD")
)

func chain(t *testing.T, alloc types.GenesisAlloc) (*chaintest.Chain, wallets.Wallet) {
	c := chaintest.New(t, chaintest.Config{Alloc: alloc})
	return c, c.Wallet(t)
}

// countingCaller counts contract calls.
type countingCaller struct {
	ethereum.ContractCaller
	n atomic.Int32
}

func (c *countingCaller) CallContract(ctx context.Context, msg ethereum.CallMsg, block *big.Int) ([]byte, error) {
	c.n.Add(1)
	return c.ContractCaller.CallContract(ctx, msg, block)
}

func TestTokenInfoCached(t *testing.T) {
	addr := common.HexToAddress("0x0000000000000000000000000000000000000a01")
	c, _ := chain(t, types.GenesisAlloc{addr: lendingtest.ERC20(6, "USDC", 0, 0)})
	cc := &countingCaller{ContractCaller: c.Client}
	ctx := context.Background()
	for range 2 {
		info, err := lending.TokenInfo(ctx, cc, 1337, addr)
		require.NoError(t, err)
		assert.Equal(t, lending.Token{Decimals: 6, Symbol: "USDC"}, info)
	}
	assert.Equal(t, int32(2), cc.n.Load(), "decimals and symbol are read once")
}

func TestTokenInfoFallbacks(t *testing.T) {
	noSymbol := common.HexToAddress("0x0000000000000000000000000000000000000a02")
	c, _ := chain(t, types.GenesisAlloc{
		noSymbol: lendingtest.Mock(lendingtest.Returns(wallets.ERC20ABI, "decimals", uint8(18))),
	})
	ctx := context.Background()
	info, err := lending.TokenInfo(ctx, c.Client, 1337, noSymbol)
	require.NoError(t, err)
	assert.Equal(t, lending.Token{Decimals: 18, Symbol: "0x00000000..."}, info)

	// No contract at all: decimals are required.
	_, err = lending.TokenInfo(ctx, c.Client, 1337, common.HexToAddress("0x0000000000000000000000000000000000000a03"))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "decimals")
}

func TestIsMax(t *testing.T) {
	assert.True(t, lending.IsMax(" MAX "))
	assert.False(t, lending.IsMax("100"))
}

func TestEnsureAllowance(t *testing.T) {
	ctx := context.Background()
	token := common.HexToAddress("0x0000000000000000000000000000000000000b01")
	approve := func(amount int64) string {
		return lendingtest.Packed(token, wallets.ERC20ABI, "approve", spender, big.NewInt(amount))
	}
	for _, tc := range []struct {
		name    string
		current int64
		want    []string
	}{
		{"none", 0, []string{approve(10)}},
		{"reset first", 5, []string{approve(0), approve(10)}},
		{"enough", 10, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, w := chain(t, types.GenesisAlloc{token: lendingtest.ERC20(6, "USDC", tc.current, 0)})
			require.NoError(t, lending.EnsureAllowance(ctx, w, token, spender, big.NewInt(10)))
			assert.Equal(t, tc.want, lendingtest.Calls(t, c))
		})
	}
}

func TestExecReverts(t *testing.T) {
	_, w := chain(t, types.GenesisAlloc{reverter: lendingtest.Mock(lendingtest.Reverts(wallets.ERC20ABI, "approve"))})
	_, err := lending.Exec(context.Background(), w, reverter, wallets.ERC20ABI, "approve", spender, big.NewInt(1))
	require.Error(t, err)
	assert.True(t, xerr.Is(err, "TransactionFailed"), err)
	assert.Contains(t, err.Error(), "approve: ")
}

func TestMockAnswersEachSelector(t *testing.T) {
	addr := common.HexToAddress("0x0000000000000000000000000000000000000c01")
	c, _ := chain(t, types.GenesisAlloc{addr: lendingtest.Mock(
		lendingtest.Returns(wallets.ERC20ABI, "name", "A long token name that spans more than one word"),
		lendingtest.Returns(wallets.ERC20ABI, "balanceOf", big.NewInt(42)),
		lendingtest.Returns(wallets.ERC20ABI, "decimals", uint8(9)),
	)})
	ctx := context.Background()
	out, err := wallets.Call(ctx, c.Client, addr, wallets.ERC20ABI, "name")
	require.NoError(t, err)
	assert.Equal(t, "A long token name that spans more than one word", out[0])
	bal, err := wallets.ERC20Balance(ctx, c.Client, addr, spender)
	require.NoError(t, err)
	assert.Equal(t, big.NewInt(42), bal)
	dec, err := wallets.ERC20Decimals(ctx, c.Client, addr)
	require.NoError(t, err)
	assert.Equal(t, uint8(9), dec)
	// Unknown selectors succeed with no data.
	_, err = wallets.Call(ctx, c.Client, addr, wallets.ERC20ABI, "totalSupply")
	assert.ErrorContains(t, err, "decode totalSupply")
}
