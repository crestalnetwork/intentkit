package onchain

import (
	"context"
	"errors"
	"math/big"
	"sync/atomic"
	"testing"

	"github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/crestalnetwork/intentkit/server/wallets"
)

func TestTokens(t *testing.T) {
	addr, ok := TokenAddress("base-mainnet", " usdc ")
	require.True(t, ok)
	assert.Equal(t, "0x833589fCD6eDb6E08f4c7C32D4f71b54bdA02913", addr.Hex())
	addr, ok = TokenAddress("matic", "USDC")
	require.True(t, ok, "aliases resolve")
	assert.Equal(t, "0x3c499c542cEF5E3811e1192ce70d8cC03d5c3359", addr.Hex())
	_, ok = TokenAddress("base-mainnet", "DOGE")
	assert.False(t, ok)
	assert.Empty(t, Tokens("bnb-mainnet"))
	assert.Equal(t, "USDC", Tokens("base-sepolia")[0].Symbol)

	weth, ok := TokenAddress("optimism-mainnet", "WETH")
	require.True(t, ok)
	assert.Equal(t, "0x4200000000000000000000000000000000000006", weth.Hex())
	for id, list := range tokens {
		n, err := wallets.LookupNetwork(id)
		require.NoError(t, err)
		assert.Equal(t, Token{Symbol: "USDC", Address: n.USDC}, list[0], id)
	}
}

func TestParseAmount(t *testing.T) {
	v, err := ParseAmount("1.5", 6)
	require.NoError(t, err)
	assert.Equal(t, big.NewInt(1_500_000), v)
	_, err = ParseAmount("0", 6)
	assert.ErrorContains(t, err, "greater than zero")
	_, err = ParseAmount("1.0000001", 6)
	assert.ErrorContains(t, err, "decimal places")
}

// fakeCaller answers eth_calls from a function and counts them.
type fakeCaller struct {
	calls atomic.Int32
	fn    func(msg ethereum.CallMsg) ([]byte, error)
}

func (f *fakeCaller) CallContract(_ context.Context, msg ethereum.CallMsg, _ *big.Int) ([]byte, error) {
	f.calls.Add(1)
	return f.fn(msg)
}

func pack(t *testing.T, method string, v any) []byte {
	t.Helper()
	b, err := wallets.ERC20ABI.Methods[method].Outputs.Pack(v)
	require.NoError(t, err)
	return b
}

// aggregate answers an aggregate3 call with results.
func aggregate(t *testing.T, results []result3) func(ethereum.CallMsg) ([]byte, error) {
	return func(msg ethereum.CallMsg) ([]byte, error) {
		require.Equal(t, multicall3, *msg.To)
		args, err := multicallABI.Methods["aggregate3"].Inputs.Unpack(msg.Data[4:])
		require.NoError(t, err)
		calls := *abi.ConvertType(args[0], new([]call3)).(*[]call3)
		require.Len(t, calls, len(results))
		return multicallABI.Methods["aggregate3"].Outputs.Pack(results)
	}
}

func TestGetTokenDetailsMulticall(t *testing.T) {
	token, owner := common.HexToAddress("0x1"), common.HexToAddress("0x2")
	symbol := make([]byte, 32)
	copy(symbol, "MKR") // a bytes32 symbol
	f := &fakeCaller{fn: aggregate(t, []result3{
		{Success: true, ReturnData: pack(t, "name", "Maker")},
		{Success: true, ReturnData: symbol},
		{Success: true, ReturnData: pack(t, "decimals", uint8(18))},
		{Success: true, ReturnData: pack(t, "balanceOf", big.NewInt(1_500_000_000_000_000_000))},
	})}
	d, err := GetTokenDetails(context.Background(), f, token, owner)
	require.NoError(t, err)
	require.NotNil(t, d)
	assert.EqualValues(t, 1, f.calls.Load(), "one request")
	assert.Equal(t, "Maker", d.Name)
	assert.Equal(t, "MKR", d.Symbol)
	assert.Equal(t, uint8(18), d.Decimals)
	assert.Equal(t, "1.5", d.FormattedBalance())

	// A contract that is not an ERC-20 fails some calls.
	f = &fakeCaller{fn: aggregate(t, []result3{
		{Success: false}, {Success: true, ReturnData: pack(t, "symbol", "X")},
		{Success: true, ReturnData: pack(t, "decimals", uint8(6))}, {Success: true, ReturnData: pack(t, "balanceOf", big.NewInt(1))},
	})}
	d, err = GetTokenDetails(context.Background(), f, token, owner)
	require.NoError(t, err)
	assert.Nil(t, d)

	// Several tokens share one request.
	f = &fakeCaller{fn: aggregate(t, []result3{
		{Success: true, ReturnData: pack(t, "name", "A")}, {Success: true, ReturnData: pack(t, "symbol", "A")},
		{Success: true, ReturnData: pack(t, "decimals", uint8(6))}, {Success: true, ReturnData: pack(t, "balanceOf", big.NewInt(1))},
		{}, {}, {}, {},
	})}
	ds, err := GetTokensDetails(context.Background(), f, owner, token, common.HexToAddress("0x3"))
	require.NoError(t, err)
	assert.EqualValues(t, 1, f.calls.Load())
	require.Len(t, ds, 2)
	assert.Equal(t, "A", ds[0].Symbol)
	assert.Nil(t, ds[1])
}

func TestGetTokenDetailsFallback(t *testing.T) {
	token, owner := common.HexToAddress("0x1"), common.HexToAddress("0x2")
	// No Multicall3: the call returns no data and single calls follow.
	f := &fakeCaller{fn: func(msg ethereum.CallMsg) ([]byte, error) {
		if *msg.To == multicall3 {
			return nil, nil
		}
		m, err := wallets.ERC20ABI.MethodById(msg.Data[:4])
		require.NoError(t, err)
		switch m.Name {
		case "name":
			return m.Outputs.Pack("Token")
		case "symbol":
			return m.Outputs.Pack("TK")
		case "decimals":
			return m.Outputs.Pack(uint8(6))
		}
		return m.Outputs.Pack(big.NewInt(42))
	}}
	d, err := GetTokenDetails(context.Background(), f, token, owner)
	require.NoError(t, err)
	require.NotNil(t, d)
	assert.EqualValues(t, 5, f.calls.Load())
	assert.Equal(t, "0.000042", d.FormattedBalance())

	// Transport failures are errors, not "not a token".
	boom := errors.New("connection refused")
	f = &fakeCaller{fn: func(ethereum.CallMsg) ([]byte, error) { return nil, boom }}
	_, err = GetTokenDetails(context.Background(), f, token, owner)
	assert.ErrorIs(t, err, boom)

	// Reverts mean "not a token".
	f = &fakeCaller{fn: func(msg ethereum.CallMsg) ([]byte, error) {
		if *msg.To == multicall3 {
			return nil, nil
		}
		return nil, errors.New("execution reverted")
	}}
	d, err = GetTokenDetails(context.Background(), f, token, owner)
	require.NoError(t, err)
	assert.Nil(t, d)
}
