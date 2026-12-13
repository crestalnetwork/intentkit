package dex

import (
	"context"
	"encoding/json"
	"errors"
	"math/big"
	"testing"

	"github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFullRange(t *testing.T) {
	for spacing, want := range map[int64]int64{1: 887272, 10: 887270, 50: 887250, 60: 887220, 100: 887200, 200: 887200} {
		lower, upper := fullRange(spacing)
		assert.Equal(t, want, upper, spacing)
		assert.Equal(t, -want, lower, spacing)
		assert.GreaterOrEqual(t, lower, int64(-maxTick))
		assert.Zero(t, lower%spacing)
	}
}

func TestAmounts(t *testing.T) {
	for _, tc := range []struct {
		in   string
		dec  uint8
		want string
	}{
		{"1.5", 6, "1500000"}, {" 2 ", 18, "2000000000000000000"}, {"1.1234567", 6, "1123456"}, {"1e3", 0, "1000"},
	} {
		v, err := parseAmount(tc.in, tc.dec)
		require.NoError(t, err, tc.in)
		assert.Equal(t, tc.want, v.String(), tc.in)
	}
	for in, want := range map[string]string{"0": "amount must be positive", "0.0000001": "amount must be positive",
		"-1": "Amount must not be negative.", "one": `invalid amount "one"`} {
		_, err := parseAmount(in, 6)
		assert.EqualError(t, err, want, in)
	}

	assert.Equal(t, "995", minAmount(big.NewInt(1000), 0.5).String())
	assert.Equal(t, "994", minAmount(big.NewInt(999), 0.5).String())
	assert.Equal(t, "999", minAmount(big.NewInt(999), 0).String())
	assert.Equal(t, "0", minAmount(big.NewInt(999), 100).String())
	assert.Error(t, checkSlippage(-0.1))
	assert.Error(t, checkSlippage(100.5))
	assert.NoError(t, checkSlippage(0))

	assert.Equal(t, "0.12", fixed(big.NewInt(125), 3, 2), "halfway values round to even")
	assert.Equal(t, "0.14", fixed(big.NewInt(135), 3, 2))
	assert.Equal(t, "1.50000000", fixed(big.NewInt(15e17), 18, 8))
	for fee, want := range map[int64]string{100: "0.01", 500: "0.05", 2500: "0.25", 3000: "0.3", 10000: "1"} {
		assert.Equal(t, want, feePct(fee))
	}
	assert.Equal(t, "0.5", decimalPercent(0.5))
	assert.Equal(t, "100.0", decimalPercent(100))
	assert.Equal(t, "33.3", decimalPercent(33.3))
}

func TestResolveToken(t *testing.T) {
	d := &Deployment{Wrapped: common.HexToAddress("0x4200000000000000000000000000000000000006")}
	tk, err := resolveToken(" Native ", d)
	require.NoError(t, err)
	assert.Equal(t, token{addr: d.Wrapped, native: true}, tk)
	tk, err = resolveToken("0x833589fcd6edb6e08f4c7c32d4f71b54bda02913", d)
	require.NoError(t, err)
	assert.False(t, tk.native)
	_, err = resolveToken("0x833589fCD6eDb6E08f4c7C32D4f71b54bdA02914", d)
	assert.ErrorContains(t, err, "invalid checksum")
}

// TestABISignatures pins the ABIs to the real contracts' function
// signatures (selectors).
func TestABISignatures(t *testing.T) {
	for _, tc := range []struct {
		a      abi.ABI
		method string
		sig    string
	}{
		{v3QuoterABI, "quoteExactInputSingle", "quoteExactInputSingle((address,address,uint256,uint24,uint160))"},
		{v3RouterABI, "exactInputSingle", "exactInputSingle((address,address,uint24,address,uint256,uint256,uint160))"},
		{v3FactoryABI, "getPool", "getPool(address,address,uint24)"},
		{v3PositionManagerABI, "mint", "mint((address,address,uint24,int24,int24,uint256,uint256,uint256,uint256,address,uint256))"},
		{clQuoterABI, "quoteExactInputSingle", "quoteExactInputSingle((address,address,uint256,int24,uint160))"},
		{clRouterABI, "exactInputSingle", "exactInputSingle((address,address,int24,address,uint256,uint256,uint256,uint160))"},
		{clFactoryABI, "getPool", "getPool(address,address,int24)"},
		{clPositionManagerABI, "mint", "mint((address,address,int24,int24,int24,uint256,uint256,uint256,uint256,address,uint256,uint160))"},
		{clPositionManagerABI, "decreaseLiquidity", "decreaseLiquidity((uint256,uint128,uint256,uint256,uint256))"},
		{clPositionManagerABI, "collect", "collect((uint256,address,uint128,uint128))"},
		{clPositionManagerABI, "positions", "positions(uint256)"},
		{PositionManagerABI, "safeTransferFrom", "safeTransferFrom(address,address,uint256)"},
		{wethABI, "deposit", "deposit()"},
	} {
		assert.Equal(t, crypto.Keccak256([]byte(tc.sig))[:4], tc.a.Methods[tc.method].ID, tc.sig)
	}
	// Well-known selectors of the deployed Uniswap periphery.
	assert.Equal(t, "c6a5026a", common.Bytes2Hex(v3QuoterABI.Methods["quoteExactInputSingle"].ID))
	assert.Equal(t, "04e45aaf", common.Bytes2Hex(v3RouterABI.Methods["exactInputSingle"].ID))
	assert.Equal(t, "88316456", common.Bytes2Hex(v3PositionManagerABI.Methods["mint"].ID))
	assert.Equal(t, "0c49ccbe", common.Bytes2Hex(v3PositionManagerABI.Methods["decreaseLiquidity"].ID))
	assert.Equal(t, "fc6f7865", common.Bytes2Hex(v3PositionManagerABI.Methods["collect"].ID))
}

func TestMintedTokenID(t *testing.T) {
	pm := common.HexToAddress("0x01")
	user := common.BytesToHash(common.HexToAddress("0xbeef").Bytes())
	id := common.BigToHash(big.NewInt(42))
	r := &types.Receipt{Logs: []*types.Log{
		{Address: common.HexToAddress("0x02"), Topics: []common.Hash{transferTopic, {}, user}},     // ERC-20 mint
		{Address: common.HexToAddress("0x03"), Topics: []common.Hash{transferTopic, {}, user, id}}, // another NFT
		{Address: pm, Topics: []common.Hash{transferTopic, user, user, common.BigToHash(big.NewInt(7))}},
		{Address: pm, Topics: []common.Hash{transferTopic, {}, user, id}},
	}}
	assert.Equal(t, big.NewInt(42), mintedTokenID(r, pm))
	assert.Nil(t, mintedTokenID(&types.Receipt{}, pm))
}

// callerFunc is an ethereum.ContractCaller stub.
type callerFunc func(ethereum.CallMsg) ([]byte, error)

func (f callerFunc) CallContract(_ context.Context, msg ethereum.CallMsg, _ *big.Int) ([]byte, error) {
	return f(msg)
}

func TestBestQuote(t *testing.T) {
	p := &Protocol{Name: "Test DEX", Kind: FeeTier, Pools: []Pool{{100, 1}, {500, 10}, {3000, 60}}}
	d := &Deployment{Quoter: common.HexToAddress("0x0c")}
	in, out := common.HexToAddress("0x0a"), common.HexToAddress("0x0b")
	amounts := map[int64]int64{100: 0, 500: 7, 3000: 7}
	q, err := p.bestQuote(context.Background(), callerFunc(func(msg ethereum.CallMsg) ([]byte, error) {
		// The static tuple is encoded inline: fee is its fourth word.
		fee := new(big.Int).SetBytes(msg.Data[4+3*32 : 4+4*32]).Int64()
		return v3QuoterABI.Methods["quoteExactInputSingle"].Outputs.Pack(big.NewInt(amounts[fee]), new(big.Int), uint32(1), big.NewInt(fee))
	}), d, in, out, big.NewInt(1))
	require.NoError(t, err)
	assert.Equal(t, quote{out: big.NewInt(7), gas: big.NewInt(500), key: 500}, q, "ties go to the first key, zero output is no pool")

	_, err = p.bestQuote(context.Background(), callerFunc(func(ethereum.CallMsg) ([]byte, error) {
		return nil, errors.New("execution reverted")
	}), d, in, out, big.NewInt(1))
	assert.EqualError(t, err, "no liquidity found for this pair on Test DEX")

	_, err = p.bestQuote(context.Background(), callerFunc(func(ethereum.CallMsg) ([]byte, error) {
		return nil, errors.New("dial tcp: connection refused")
	}), d, in, out, big.NewInt(1))
	assert.EqualError(t, err, "quote failed: dial tcp: connection refused")
}

// mapStore is an in-memory Store.
type mapStore map[string][]byte

func (m mapStore) Get(_ context.Context, toolName, key string, out any) (bool, error) {
	b, ok := m[toolName+"/"+key]
	if !ok {
		return false, nil
	}
	return true, json.Unmarshal(b, out)
}

func (m mapStore) Save(_ context.Context, toolName, key string, v any) error {
	b, err := json.Marshal(v)
	m[toolName+"/"+key] = b
	return err
}

func (m mapStore) Delete(_ context.Context, toolName, key string) error {
	delete(m, toolName+"/"+key)
	return nil
}

func TestStakedList(t *testing.T) {
	ctx := context.Background()
	st := mapStore{}
	p := &Protocol{StakedTool: "x"}
	w := common.HexToAddress("0x00000000000000000000000000000000000000Ab")
	key := "x/staked_token_ids:0x00000000000000000000000000000000000000ab"

	// Existing wallet position records must remain readable.
	st[key] = []byte(`{"token_ids": [3, 5], "gauges": {"3": "0x00000000000000000000000000000000000000C3"}}`)
	l, err := p.loadStaked(ctx, st, w)
	require.NoError(t, err)
	assert.Equal(t, common.HexToAddress("0xC3"), l.holder(3))
	assert.Equal(t, common.Address{}, l.holder(5))
	p.forget(ctx, st, w, l, 3)
	assert.JSONEq(t, `{"token_ids":[5]}`, string(st[key]))

	st[key] = []byte(`{"token_ids": [1]}`)
	l, err = p.loadStaked(ctx, st, w)
	require.NoError(t, err)
	p.forget(ctx, st, w, l, 7) // not listed: nothing written
	assert.JSONEq(t, `{"token_ids": [1]}`, string(st[key]))
	p.forget(ctx, st, w, l, 1)
	assert.NotContains(t, st, key)
}
