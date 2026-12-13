package wallets

import (
	"context"
	"encoding/json"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/hack-fan/x/xerr"
	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/crestalnetwork/intentkit/server/models"
)

func TestNetworks(t *testing.T) {
	assert.Equal(t, []string{"base-mainnet", "ethereum-mainnet", "polygon-mainnet", "arbitrum-mainnet",
		"optimism-mainnet", "bnb-mainnet", "base-sepolia"}, NetworkIDs())
	for alias, id := range map[string]string{"bsc-mainnet": "bnb-mainnet", " Polygon ": "polygon-mainnet", "ethereum": "ethereum-mainnet"} {
		n, err := LookupNetwork(alias)
		require.NoError(t, err)
		assert.Equal(t, id, n.ID)
	}
	_, err := LookupNetwork("solana")
	assert.True(t, xerr.Is(err, "BadNetworkID"))
	assert.False(t, IsNetworkID("bsc-mainnet"), "aliases are not stored ids")

	n := network(t, "base-mainnet")
	assert.Equal(t, int64(8453), n.ChainID)
	assert.Equal(t, "base", n.CDPName)
	assert.Equal(t, "https://basescan.org/address/"+vecUSDC.Hex(), n.AddressURL(vecUSDC))
	assert.Equal(t, "https://sepolia.basescan.org/tx/0xab", ExplorerTxURL(84532, "0xab"))
	assert.Equal(t, "https://snowtrace.io/tx/0xab", ExplorerTxURL(43114, "0xab"))
	assert.Equal(t, "https://etherscan.io/tx/0xab", ExplorerTxURL(999999, "0xab"))
}

func TestRPCResolver(t *testing.T) {
	ctx := context.Background()
	n := network(t, "bnb-mainnet")
	_, err := (&rpcResolver{}).url(ctx, n)
	assert.True(t, xerr.Is(err, "RPCNotConfigured"))
	u, err := (&rpcResolver{infuraKey: "k"}).url(ctx, n)
	require.NoError(t, err)
	assert.Equal(t, "https://bsc-mainnet.infura.io/v3/k", u)

	assert.Equal(t, "ethereum-mainnet", quickNodeNetwork("eth", "mainnet"))
	assert.Equal(t, "", quickNodeNetwork("avax", "mainnet"), "the bare mainnet slug needs a known chain")
	assert.Equal(t, "optimism-mainnet", quickNodeNetwork("optimism", "optimism"))
	assert.Equal(t, "polygon-mainnet", quickNodeNetwork("matic", "matic"))
}

func TestRPCTransportRetries(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if calls.Add(1) == 1 {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		var req struct {
			ID json.RawMessage `json:"id"`
		}
		_ = json.Unmarshal(body, &req)
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":` + string(req.ID) + `,"result":"0x2105"}`))
	}))
	defer srv.Close()
	hc := &http.Client{Transport: &rpcTransport{base: srv.Client().Transport}}
	resp, err := hc.Post(srv.URL, "application/json", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"eth_chainId"}`))
	require.NoError(t, err)
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, resp.Body.Close())
	require.NoError(t, err)
	assert.Contains(t, string(body), "0x2105")
	assert.Equal(t, int32(2), calls.Load(), "a gateway error is retried with the same body")

	// Broadcasts are not retried after a gateway error.
	calls.Store(0)
	resp, err = hc.Post(srv.URL, "application/json",
		strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"eth_sendRawTransaction","params":["0x"]}`))
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	assert.Equal(t, http.StatusBadGateway, resp.StatusCode)
	assert.Equal(t, int32(1), calls.Load())
}

// failingTransport fails every request, like an unreachable node.
type failingTransport struct{ urls []string }

func (f *failingTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	f.urls = append(f.urls, r.URL.String())
	return nil, io.ErrUnexpectedEOF
}

func TestRPCErrorsHideEndpointKeys(t *testing.T) {
	ft := &failingTransport{}
	pool := newRPCPool(&rpcResolver{infuraKey: "SECRETKEY"}, ft)
	c, err := pool.client(context.Background(), network(t, "base-mainnet"))
	require.NoError(t, err)
	_, err = c.ChainID(context.Background())
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "SECRETKEY")
	assert.Contains(t, ft.urls[0], "base-mainnet.infura.io/v3/SECRETKEY", "requests reach the real endpoint")
}

func TestUnits(t *testing.T) {
	v, err := ParseUnits("1.5", 6)
	require.NoError(t, err)
	assert.Equal(t, int64(1_500_000), v.Int64())
	v, err = ParseUnits("1e-6", 6)
	require.NoError(t, err)
	assert.Equal(t, int64(1), v.Int64())
	_, err = ParseUnits("0.0000001", 6)
	assert.True(t, xerr.Is(err, "InvalidAmount"))
	_, err = ParseUnits("-1", 6)
	assert.True(t, xerr.Is(err, "InvalidAmount"))
	_, err = ParseUnits("abc", 6)
	assert.True(t, xerr.Is(err, "InvalidAmount"))
	v, err = DecimalToUnits(decimal.RequireFromString("123.45"), 18)
	require.NoError(t, err)
	assert.Equal(t, "123450000000000000000", v.String())

	assert.Equal(t, "1.5", FormatUnits(big.NewInt(1_500_000), 6))
	assert.Equal(t, "0", FormatUnits(nil, 6))
	assert.Equal(t, "1000", FormatUnits(big.NewInt(1000), 0))
	assert.Equal(t, "0.000001", FormatUnits(big.NewInt(1), 6))

	a, err := ParseAddress(" 0x833589fcd6edb6e08f4c7c32d4f71b54bda02913 ")
	require.NoError(t, err)
	assert.Equal(t, vecUSDC, a)
	_, err = ParseAddress(vecUSDC.Hex())
	assert.NoError(t, err)
	_, err = ParseAddress(strings.Replace(vecUSDC.Hex(), "fC", "Fc", 1))
	assert.True(t, xerr.Is(err, "InvalidAddress"), "bad checksum")
	_, err = ParseAddress("0x1234")
	assert.True(t, xerr.Is(err, "InvalidAddress"))
}

// TestSafeWalletWithoutMaster: the Privy owner executes the Safe call
// itself with a pre-validated signature.
func TestSafeWalletWithoutMaster(t *testing.T) {
	ctx := context.Background()
	s := newSimChain(t)
	m := s.manager(nil)
	c, stub, _ := newPrivyTest(t)
	m.privy = c
	owner := common.HexToAddress("0x1234567890AbcdEF1234567890aBcdef12345678")
	data, _ := json.Marshal(privyPayload{PrivyWalletID: "w_1", PrivyWalletAddress: owner.Hex(), SmartWalletAddress: vecSafe.Hex()})
	row := &models.TeamWallet{ID: "s", WalletProvider: models.WalletProviderSafe, DefaultNetworkID: &s.net.ID,
		EVMWalletAddress: ptr(vecSafe.Hex()), WalletData: models.Secret(data)}
	w, err := m.Open(ctx, row)
	require.NoError(t, err)
	assert.Equal(t, vecSafe, w.Address())
	assert.Equal(t, owner, w.SignerAddress())

	// The Safe has no code on the simulated chain: the Allowance Module is
	// off, so the transfer is a plain owner execution.
	_, err = ERC20Transfer(ctx, w, vecUSDC, owner, big.NewInt(7))
	require.NoError(t, err)
	send := stub.reqs[len(stub.reqs)-1]
	assert.Equal(t, "eth_sendTransaction", send.body["method"])
	assert.Equal(t, "eip155:1337", send.body["caip2"])
	tx := send.body["params"].(map[string]any)["transaction"].(map[string]any)
	assert.Equal(t, vecSafe.Hex(), tx["to"])
	assert.Equal(t, "0x0", tx["value"])
	want := encodeExecTransaction(vecUSDC, nil, erc20TransferData(owner, big.NewInt(7)), opCall, prevalidatedSignature(owner))
	assert.Equal(t, hexutil.Encode(want), tx["data"])

	_, err = s.manager(nil).Open(ctx, row)
	assert.True(t, xerr.Is(err, "PrivyConfigError"), "%v", err)
}
