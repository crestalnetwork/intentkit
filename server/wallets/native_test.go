package wallets

import (
	"context"
	"crypto/ecdsa"
	"encoding/json"
	"math/big"
	"sort"
	"sync"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/math"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/ethclient/simulated"
	"github.com/ethereum/go-ethereum/params"
	"github.com/ethereum/go-ethereum/signer/core/apitypes"
	"github.com/hack-fan/x/xerr"
	"github.com/redis/go-redis/v9"
	"github.com/rs/xid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/crestalnetwork/intentkit/server/internal/testdb"
	"github.com/crestalnetwork/intentkit/server/models"
	"github.com/crestalnetwork/intentkit/server/tool"
)

// revertingAddr holds a contract that always reverts.
var revertingAddr = common.HexToAddress("0x000000000000000000000000000000000000dEaD")

// simChain is a simulated chain (chain id 1337) with one funded key.
type simChain struct {
	backend *simulated.Backend
	key     *ecdsa.PrivateKey
	addr    common.Address
	net     *Network
}

func newSimChain(t *testing.T) *simChain {
	t.Helper()
	key, err := crypto.GenerateKey()
	require.NoError(t, err)
	addr := crypto.PubkeyToAddress(key.PublicKey)
	funds := new(big.Int).Mul(big.NewInt(1000), big.NewInt(params.Ether))
	b := simulated.NewBackend(types.GenesisAlloc{
		addr:          {Balance: funds},
		revertingAddr: {Code: []byte{0x60, 0x00, 0x80, 0xfd}, Balance: new(big.Int)}, // revert(0, 0)
	})
	t.Cleanup(func() { _ = b.Close() })
	return &simChain{backend: b, key: key, addr: addr,
		net: &Network{ID: "sim-" + xid.New().String(), Name: "Sim", ChainID: 1337, NativeSymbol: "ETH", Explorer: "https://sim.example"}}
}

// manager returns a manager bound to the chain; rdb may be nil.
func (s *simChain) manager(rdb *redis.Client) *Manager {
	m := New(&tool.Env{Redis: rdb})
	m.UseChain(s.net, s.backend.Client())
	return m
}

// row is the team wallet row of the funded key.
func (s *simChain) row(t *testing.T) *models.TeamWallet {
	t.Helper()
	data, err := json.Marshal(nativePayload{Address: s.addr.Hex(), PrivateKey: common.Bytes2Hex(crypto.FromECDSA(s.key)), NetworkID: s.net.ID})
	require.NoError(t, err)
	return &models.TeamWallet{ID: "w1", TeamID: "t", Name: "n", WalletProvider: models.WalletProviderNative,
		DefaultNetworkID: &s.net.ID, EVMWalletAddress: ptr(s.addr.Hex()), WalletData: models.Secret(data)}
}

func (s *simChain) open(t *testing.T, m *Manager) Wallet {
	t.Helper()
	w, err := m.Open(context.Background(), s.row(t))
	require.NoError(t, err)
	return w
}

func TestNativeWalletTransfer(t *testing.T) {
	ctx := context.Background()
	s := newSimChain(t)
	w := s.open(t, s.manager(nil))
	assert.Equal(t, s.addr, w.Address())
	assert.Equal(t, s.addr, w.SignerAddress())
	assert.Equal(t, "native", w.Provider())

	to := common.HexToAddress("0x000000000000000000000000000000000000bEEF")
	h, err := w.SendTransaction(ctx, TxRequest{To: to, Value: big.NewInt(params.Ether)})
	require.NoError(t, err)
	s.backend.Commit()
	r, err := w.WaitForReceipt(ctx, h)
	require.NoError(t, err)
	assert.Equal(t, types.ReceiptStatusSuccessful, r.Status)
	assert.Equal(t, uint64(21000), r.GasUsed)

	bal, err := w.Client().BalanceAt(ctx, to, nil)
	require.NoError(t, err)
	assert.Equal(t, big.NewInt(params.Ether), bal)

	tx, _, err := w.Client().TransactionByHash(ctx, h)
	require.NoError(t, err)
	assert.Equal(t, uint8(types.DynamicFeeTxType), tx.Type())
	assert.Equal(t, int64(1337), tx.ChainId().Int64())
	assert.Equal(t, "https://sim.example/tx/"+h.Hex(), w.Network().TxURL(h))
}

func TestNativeWalletSigning(t *testing.T) {
	ctx := context.Background()
	s := newSimChain(t)
	w := s.open(t, s.manager(nil))

	msg := []byte("hello intentkit")
	sig, err := w.SignMessage(ctx, msg)
	require.NoError(t, err)
	assert.Contains(t, []byte{27, 28}, sig[64])
	assert.Equal(t, s.addr, recoverAddr(t, MessageHash(msg), sig))

	td := apitypes.TypedData{
		Types: apitypes.Types{"Permit": {{Name: "owner", Type: "address"}, {Name: "value", Type: "uint256"}}},
		Domain: apitypes.TypedDataDomain{Name: "Token", Version: "1", ChainId: math.NewHexOrDecimal256(1337),
			VerifyingContract: vecUSDC.Hex()},
		PrimaryType: "Permit",
		Message:     apitypes.TypedDataMessage{"owner": s.addr.Hex(), "value": "100"},
	}
	sig, err = w.SignTypedData(ctx, td)
	require.NoError(t, err)
	h, err := TypedDataHash(td)
	require.NoError(t, err)
	assert.Equal(t, s.addr, recoverAddr(t, h, sig))
}

func TestNativeWalletRejectsMismatchedKey(t *testing.T) {
	s := newSimChain(t)
	row := s.row(t)
	row.EVMWalletAddress = ptr(vecOwner.Hex())
	_, err := s.manager(nil).Open(context.Background(), row)
	assert.True(t, xerr.Is(err, "NativeWalletInvalid"))

	row = s.row(t)
	row.WalletData = ""
	_, err = s.manager(nil).Open(context.Background(), row)
	assert.True(t, xerr.Is(err, "NativeWalletNotInitialized"))
}

// sendConcurrently sends n transfers at once through the given wallets
// (round robin) and checks every one mined with a distinct nonce.
func sendConcurrently(t *testing.T, s *simChain, ws []Wallet, n int) {
	t.Helper()
	ctx := context.Background()
	hashes := make([]common.Hash, n)
	var wg sync.WaitGroup
	errs := make([]error, n)
	for i := range n {
		wg.Go(func() {
			to := common.BigToAddress(big.NewInt(int64(0x1000 + i)))
			hashes[i], errs[i] = ws[i%len(ws)].SendTransaction(ctx, TxRequest{To: to, Value: big.NewInt(1)})
		})
	}
	wg.Wait()
	for _, err := range errs {
		require.NoError(t, err)
	}
	s.backend.Commit()
	var nonces []int
	for _, h := range hashes {
		r, err := ws[0].WaitForReceipt(ctx, h)
		require.NoError(t, err)
		require.Equal(t, types.ReceiptStatusSuccessful, r.Status)
		tx, _, err := ws[0].Client().TransactionByHash(ctx, h)
		require.NoError(t, err)
		nonces = append(nonces, int(tx.Nonce()))
	}
	sort.Ints(nonces)
	for i, nonce := range nonces {
		assert.Equal(t, i, nonce)
	}
}

func TestNonceAllocationConcurrentLocal(t *testing.T) {
	s := newSimChain(t)
	sendConcurrently(t, s, []Wallet{s.open(t, s.manager(nil))}, 24)
}

func TestNonceAllocationConcurrentRedis(t *testing.T) {
	rdb := testdb.Redis(t)
	s := newSimChain(t)
	// Two managers stand in for two server instances sharing Redis.
	sendConcurrently(t, s, []Wallet{s.open(t, s.manager(rdb)), s.open(t, s.manager(rdb))}, 24)
}

func TestNonceResync(t *testing.T) {
	ctx := context.Background()
	s := newSimChain(t)
	w := s.open(t, s.manager(nil))
	to := common.HexToAddress("0x000000000000000000000000000000000000bEEF")

	h0, err := w.SendTransaction(ctx, TxRequest{To: to, Value: big.NewInt(1)})
	require.NoError(t, err)

	// A transaction sent outside the allocator takes nonce 1.
	c := w.Client()
	f, err := suggestFees(ctx, c)
	require.NoError(t, err)
	ext, err := types.SignTx(f.tx(big.NewInt(1337), 1, to, big.NewInt(1), 21000, nil),
		types.LatestSignerForChainID(big.NewInt(1337)), s.key)
	require.NoError(t, err)
	require.NoError(t, c.SendTransaction(ctx, ext))

	// A failed broadcast (more value than the balance) releases its nonce.
	tooMuch := new(big.Int).Mul(big.NewInt(1_000_000), big.NewInt(params.Ether))
	_, err = w.SendTransaction(ctx, TxRequest{To: to, Value: tooMuch, Gas: 21000})
	require.Error(t, err)

	h2, err := w.SendTransaction(ctx, TxRequest{To: to, Value: big.NewInt(1)})
	require.NoError(t, err)
	s.backend.Commit()
	for i, h := range []common.Hash{h0, ext.Hash(), h2} {
		tx, _, err := c.TransactionByHash(ctx, h)
		require.NoError(t, err)
		assert.Equal(t, uint64(i), tx.Nonce())
		_, err = w.WaitForReceipt(ctx, h)
		require.NoError(t, err)
	}
}

func TestReceiptReverted(t *testing.T) {
	ctx := context.Background()
	s := newSimChain(t)
	w := s.open(t, s.manager(nil))
	// Estimation refuses a reverting call, so force the gas limit.
	_, err := w.SendTransaction(ctx, TxRequest{To: revertingAddr})
	assert.True(t, xerr.Is(err, "TransactionFailed"))
	h, err := w.SendTransaction(ctx, TxRequest{To: revertingAddr, Gas: 30000})
	require.NoError(t, err)
	s.backend.Commit()
	r, err := w.WaitForReceipt(ctx, h)
	require.ErrorIs(t, err, ErrReverted)
	require.NotNil(t, r)
	assert.Equal(t, types.ReceiptStatusFailed, r.Status)
}
