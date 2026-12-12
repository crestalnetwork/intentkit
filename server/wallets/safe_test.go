package wallets

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"math/big"
	"os"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/math"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/signer/core/apitypes"
	"github.com/hack-fan/x/xerr"
	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Fixed inputs for the Safe compatibility vectors.
var (
	vecOwner = common.HexToAddress("0x1234567890AbcdEF1234567890aBcdef12345678")
	vecSafe  = common.HexToAddress("0x00000000000000000000000000000000000000Aa")
	vecUSDC  = common.HexToAddress("0x833589fCD6eDb6E08f4c7C32D4f71b54bdA02913")
	vecData  = common.FromHex("a9059cbb000000000000000000000000111111111111111111111111111111111111111100000000000000000000000000000000000000000000000000000000000f4240")
)

func network(t *testing.T, id string) *Network {
	t.Helper()
	n, err := LookupNetwork(id)
	require.NoError(t, err)
	return n
}

// safeVectors are fixed encodings from the previous wallet implementation.
type safeVectors struct {
	Initializer      string          `json:"initializer"`
	MultiSend        string          `json:"multisend"`
	ExecPrevalidated string          `json:"exec_prevalidated"`
	ExecSig          string          `json:"exec_sig"`
	AllowanceExec    string          `json:"allowance_exec"`
	CanonicalInput   json.RawMessage `json:"canonical_input"`
	Canonical        string          `json:"canonical"`
	CDPUnsignedTx    string          `json:"cdp_unsigned_tx"`
	TypedData        json.RawMessage `json:"typed_data"`
	TypedDataHash    string          `json:"typed_data_hash"`
}

func loadVectors(t *testing.T) safeVectors {
	t.Helper()
	raw, err := os.ReadFile("testdata/safe_vectors.json")
	require.NoError(t, err)
	var v safeVectors
	require.NoError(t, json.Unmarshal(raw, &v))
	return v
}

func TestSafeAddressPrediction(t *testing.T) {
	salt := safeSaltNonce("cm4abcdefghijklmnop")
	assert.Equal(t, uint64(17014722092141349661), salt)
	assert.Equal(t, "0x901DE46Bc0dc1B984aFc43a18961A3eE51170080", predictSafeAddress(network(t, "base-mainnet"), vecOwner, salt).Hex())
	assert.Equal(t, "0x901DE46Bc0dc1B984aFc43a18961A3eE51170080", predictSafeAddress(network(t, "base-sepolia"), vecOwner, salt).Hex())
	// BNB uses the canonical singleton, so its address differs.
	assert.Equal(t, "0xEC0f1d74b36f323fD6b570746fa5b49886d5F705", predictSafeAddress(network(t, "bnb-mainnet"), vecOwner, salt).Hex())
	assert.Equal(t, loadVectors(t).Initializer, hex.EncodeToString(safeInitializer(vecOwner)))
}

func TestSafeTxHash(t *testing.T) {
	assert.Equal(t, "0xc8565f30c500a16aca0bec5d650abe4aaa1770383fdb1e96d155559efd979de1",
		SafeTxHash(8453, vecSafe, vecUSDC, nil, vecData, opCall, big.NewInt(7)).Hex())
	assert.Equal(t, "0xc4bf31b2c960fc1d571f90fad934b810e41563d0e980ce09a93c94face6736f8",
		SafeTxHash(84532, vecSafe, multiSendCallOnly, big.NewInt(5), nil, opDelegateCall, big.NewInt(0)).Hex())

	// Cross-check against go-ethereum's independent EIP-712 encoder.
	addr := func(a common.Address) string { return a.Hex() }
	td := apitypes.TypedData{
		Types: apitypes.Types{
			"EIP712Domain": {{Name: "chainId", Type: "uint256"}, {Name: "verifyingContract", Type: "address"}},
			"SafeTx": {{Name: "to", Type: "address"}, {Name: "value", Type: "uint256"}, {Name: "data", Type: "bytes"},
				{Name: "operation", Type: "uint8"}, {Name: "safeTxGas", Type: "uint256"}, {Name: "baseGas", Type: "uint256"},
				{Name: "gasPrice", Type: "uint256"}, {Name: "gasToken", Type: "address"}, {Name: "refundReceiver", Type: "address"},
				{Name: "nonce", Type: "uint256"}},
		},
		PrimaryType: "SafeTx",
		Domain:      apitypes.TypedDataDomain{ChainId: math.NewHexOrDecimal256(8453), VerifyingContract: addr(vecSafe)},
		Message: apitypes.TypedDataMessage{
			"to": addr(vecUSDC), "value": "0", "data": "0x" + hex.EncodeToString(vecData), "operation": "0",
			"safeTxGas": "0", "baseGas": "0", "gasPrice": "0", "gasToken": addr(common.Address{}),
			"refundReceiver": addr(common.Address{}), "nonce": "7",
		},
	}
	h, err := TypedDataHash(td)
	require.NoError(t, err)
	assert.Equal(t, SafeTxHash(8453, vecSafe, vecUSDC, nil, vecData, opCall, big.NewInt(7)), h)
}

func TestSafeEncodings(t *testing.T) {
	v := loadVectors(t)
	ms := encodeMultiSend([]multiSendTx{{To: vecUSDC, Value: big.NewInt(1), Data: []byte{1, 2}}, {To: vecSafe}})
	assert.Equal(t, v.MultiSend, hex.EncodeToString(ms))

	pre := encodeExecTransaction(vecUSDC, nil, vecData, opCall, prevalidatedSignature(vecOwner))
	assert.Equal(t, v.ExecPrevalidated, hex.EncodeToString(pre))

	sig := append(bytes.Repeat([]byte{0x11}, 64), 0x1b)
	assert.Equal(t, v.ExecSig, hex.EncodeToString(encodeExecTransaction(vecUSDC, nil, vecData, opDelegateCall, sig)))

	allowance := mustPack(safeABI, "executeAllowanceTransfer", vecSafe, vecUSDC, common.HexToAddress("0x2222222222222222222222222222222222222222"),
		big.NewInt(1000000), common.Address{}, new(big.Int), vecOwner, bytes.Repeat([]byte{0x33}, 65))
	assert.Equal(t, v.AllowanceExec, hex.EncodeToString(allowance))
}

func TestSafeEventTopics(t *testing.T) {
	assert.Equal(t, "0x442e715f626346e8c54381002da614f62bee8d27386535b2521ec8540898556e", topicExecutionSuccess.Hex())
	assert.Equal(t, "0x23428b18acfb3ea64b08dc0c1d296ea9c09702c09083ca5272e64d115b687d23", topicExecutionFailure.Hex())
	assert.Equal(t, "0x4f51faf6c4561ff95f067657e43439f0f856d97c04d9ec9070a6199ad418e235", topicProxyCreation.Hex())

	ok := &types.Receipt{Logs: []*types.Log{{Address: vecSafe, Topics: []common.Hash{topicExecutionSuccess}}}}
	assert.NoError(t, safeExecResult(ok, vecSafe))
	failed := &types.Receipt{Logs: []*types.Log{{Address: vecSafe, Topics: []common.Hash{topicExecutionFailure}}}}
	assert.True(t, xerr.Is(safeExecResult(failed, vecSafe), "SafeExecutionFailed"))
	// Success emitted by another contract does not count.
	other := &types.Receipt{Logs: []*types.Log{{Address: vecUSDC, Topics: []common.Hash{topicExecutionSuccess}}}}
	assert.True(t, xerr.Is(safeExecResult(other, vecSafe), "SafeExecutionFailed"))
}

func TestPrevalidatedSignatureRecoversNothing(t *testing.T) {
	sig := prevalidatedSignature(vecOwner)
	assert.Equal(t, vecOwner.Bytes(), sig[12:32])
	assert.Equal(t, byte(1), sig[64])
	_, err := crypto.SigToPub(make([]byte, 32), sig)
	assert.Error(t, err, "v=1 marks an approved hash, not an ECDSA signature")
}

// fakeSafe records the orchestration of Safe management steps.
type fakeSafe struct {
	deployed    bool
	enabled     []bool // successive moduleEnabled answers
	chainNonce  uint64
	tokenDec    uint8
	deployAddr  common.Address
	nonceReads  int
	execs       []fakeExec
	deployCalls int
}

type fakeExec struct {
	to    common.Address
	data  []byte
	op    uint8
	nonce uint64
}

func (f *fakeSafe) code(context.Context, common.Address) ([]byte, error) {
	if f.deployed {
		return []byte{1}, nil
	}
	return nil, nil
}

func (f *fakeSafe) safeNonce(context.Context, common.Address) (uint64, error) {
	f.nonceReads++
	return f.chainNonce, nil
}

func (f *fakeSafe) moduleEnabled(context.Context, common.Address, common.Address) (bool, error) {
	v := f.enabled[0]
	if len(f.enabled) > 1 {
		f.enabled = f.enabled[1:]
	}
	return v, nil
}

func (f *fakeSafe) decimals(context.Context, common.Address) (uint8, error) { return f.tokenDec, nil }

func (f *fakeSafe) deploy(context.Context, common.Address, uint64) (common.Hash, common.Address, error) {
	f.deployCalls++
	return common.HexToHash("0xd0"), f.deployAddr, nil
}

func (f *fakeSafe) waitDeployed(context.Context, common.Address) bool { return true }

func (f *fakeSafe) execOwner(_ context.Context, _, to common.Address, _ *big.Int, data []byte, op uint8, nonce uint64) (common.Hash, error) {
	f.execs = append(f.execs, fakeExec{to: to, data: data, op: op, nonce: nonce})
	return common.BigToHash(big.NewInt(int64(len(f.execs)))), nil
}

// allowanceAmount decodes setAllowance's amount from the MultiSend batch.
func allowanceAmount(t *testing.T, batch []byte) (*big.Int, common.Address) {
	t.Helper()
	args, err := safeABI.Methods["multiSend"].Inputs.Unpack(batch[4:])
	require.NoError(t, err)
	packed := args[0].([]byte)
	// Skip the first call (addDelegate): 1 + 20 + 32 + 32 + len.
	first := new(big.Int).SetBytes(packed[53:85]).Int64()
	second := packed[85+first:]
	call := second[85:]
	vals, err := safeABI.Methods["setAllowance"].Inputs.Unpack(call[4:])
	require.NoError(t, err)
	return vals[2].(*big.Int), vals[1].(common.Address)
}

func TestSetSpendingLimitThreadsNonce(t *testing.T) {
	ctx := context.Background()
	n := network(t, "base-mainnet")
	token := common.HexToAddress("0x1111111111111111111111111111111111111111")
	f := &fakeSafe{enabled: []bool{false, true}, tokenDec: 6}

	first, err := setSpendingLimit(ctx, f, n, spendingLimit{Safe: vecSafe, Owner: vecOwner, Token: token,
		Limit: decimal.NewFromInt(100), ResetMinutes: weekMinutes, Nonce: ptr[uint64](7)})
	require.NoError(t, err)
	second, err := setSpendingLimit(ctx, f, n, spendingLimit{Safe: vecSafe, Owner: vecOwner, Token: token,
		Limit: decimal.NewFromInt(250), ResetMinutes: weekMinutes, Nonce: ptr[uint64](9)})
	require.NoError(t, err)

	require.Len(t, f.execs, 3, "enable once, then one limit per call")
	assert.Equal(t, vecSafe, f.execs[0].to)
	assert.Equal(t, mustPack(safeABI, "enableModule", n.allowance), f.execs[0].data)
	assert.Equal(t, uint64(7), f.execs[0].nonce)
	assert.Equal(t, multiSendCallOnly, f.execs[1].to)
	assert.Equal(t, opDelegateCall, f.execs[1].op)
	assert.Equal(t, uint64(8), f.execs[1].nonce)
	assert.Equal(t, uint64(9), f.execs[2].nonce)

	amt, tok := allowanceAmount(t, f.execs[1].data)
	assert.Equal(t, int64(100_000_000), amt.Int64())
	assert.Equal(t, token, tok)
	amt, _ = allowanceAmount(t, f.execs[2].data)
	assert.Equal(t, int64(250_000_000), amt.Int64())

	assert.Equal(t, uint64(9), first.NextNonce)
	assert.Equal(t, uint64(10), second.NextNonce)
	assert.True(t, first.AllowanceModuleEnabled && first.SpendingLimitConfigured)
	assert.Equal(t, []string{"enable_module", "set_spending_limit"}, keys(first.TxHashes))
	assert.Equal(t, 0, f.nonceReads)
}

func keys(hs []map[string]string) []string {
	var out []string
	for _, h := range hs {
		for k := range h {
			out = append(out, k)
		}
	}
	return out
}

func TestSetSpendingLimitReadsDecimalsAndNonce(t *testing.T) {
	f := &fakeSafe{enabled: []bool{true}, tokenDec: 18, chainNonce: 3}
	res, err := setSpendingLimit(context.Background(), f, network(t, "bnb-mainnet"), spendingLimit{
		Safe: vecSafe, Owner: vecOwner, Token: vecUSDC, Limit: decimal.RequireFromString("1.5"), ResetMinutes: 60})
	require.NoError(t, err)
	require.Len(t, f.execs, 1)
	assert.Equal(t, 1, f.nonceReads)
	assert.Equal(t, uint64(3), f.execs[0].nonce)
	assert.Equal(t, uint64(4), res.NextNonce)
	amt, _ := allowanceAmount(t, f.execs[0].data)
	assert.Equal(t, "1500000000000000000", amt.String())
}

func TestSetSpendingLimitValidation(t *testing.T) {
	ctx := context.Background()
	n := network(t, "base-mainnet")
	base := spendingLimit{Safe: vecSafe, Owner: vecOwner, Token: vecUSDC, ResetMinutes: 60}
	cases := map[string]func(p *spendingLimit){
		"InvalidSpendingLimit":          func(p *spendingLimit) { p.Limit = decimal.NewFromInt(-1) },
		"InvalidResetTimeMinutes":       func(p *spendingLimit) { p.Limit = decimal.NewFromInt(1); p.ResetMinutes = 70000 },
		"InvalidSpendingLimitPrecision": func(p *spendingLimit) { p.Limit = decimal.RequireFromString("0.0000001") },
		"SpendingLimitTooLarge":         func(p *spendingLimit) { p.Limit = decimal.New(1, 30) },
	}
	for key, mod := range cases {
		p := base
		mod(&p)
		_, err := setSpendingLimit(ctx, &fakeSafe{enabled: []bool{true}, tokenDec: 6}, n, p)
		assert.True(t, xerr.Is(err, key), "%s: %v", key, err)
	}

	// A zero limit on a Safe without the module changes nothing.
	f := &fakeSafe{enabled: []bool{false}, tokenDec: 6}
	p := base
	res, err := setSpendingLimit(ctx, f, n, p)
	require.NoError(t, err)
	assert.Empty(t, f.execs)
	assert.False(t, res.SpendingLimitConfigured)
}

func TestDeploySafe(t *testing.T) {
	ctx := context.Background()
	n := network(t, "base-mainnet")
	predicted := predictSafeAddress(n, vecOwner, safeSaltNonce("wallet-id"))
	limit := decimal.NewFromInt(100)

	// Fresh deployment: the limit starts at Safe nonce 0 without asking
	// the node.
	f := &fakeSafe{enabled: []bool{false, true}, chainNonce: 999, tokenDec: 6, deployAddr: predicted}
	d, err := deploySafe(ctx, f, n, "wallet-id", vecOwner, &limit)
	require.NoError(t, err)
	assert.Equal(t, 1, f.deployCalls)
	assert.Equal(t, 0, f.nonceReads)
	require.Len(t, f.execs, 2)
	assert.Equal(t, uint64(0), f.execs[0].nonce)
	assert.Equal(t, uint64(1), f.execs[1].nonce)
	assert.Equal(t, predicted.Hex(), d.SafeAddress)
	assert.False(t, d.AlreadyDeployed)
	assert.Equal(t, []string{"deploy_safe", "enable_module", "set_spending_limit"}, keys(d.TxHashes))
	amt, tok := allowanceAmount(t, f.execs[1].data)
	assert.Equal(t, int64(100_000_000), amt.Int64(), "USDC on Base has 6 decimals")
	assert.Equal(t, n.USDC, tok)

	// Already deployed: the nonce comes from the chain.
	f = &fakeSafe{deployed: true, enabled: []bool{true}, chainNonce: 5, tokenDec: 6}
	d, err = deploySafe(ctx, f, n, "wallet-id", vecOwner, &limit)
	require.NoError(t, err)
	assert.Equal(t, 0, f.deployCalls)
	assert.Equal(t, 1, f.nonceReads)
	assert.Equal(t, uint64(5), f.execs[0].nonce)
	assert.True(t, d.AlreadyDeployed)

	// No limit: deployment only.
	f = &fakeSafe{deployAddr: predicted, enabled: []bool{false}}
	_, err = deploySafe(ctx, f, n, "wallet-id", vecOwner, nil)
	require.NoError(t, err)
	assert.Empty(t, f.execs)

	// A deployment landing elsewhere is a hard error.
	f = &fakeSafe{deployAddr: vecSafe, enabled: []bool{false}}
	_, err = deploySafe(ctx, f, n, "wallet-id", vecOwner, nil)
	assert.True(t, xerr.Is(err, "AddressMismatch"))
}
