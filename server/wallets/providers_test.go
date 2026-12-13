package wallets

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/signer/core/apitypes"
	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/crestalnetwork/intentkit/server/models"
)

func TestCanonicalJSONReferenceEncoding(t *testing.T) {
	v := loadVectors(t)
	dec := json.NewDecoder(bytes.NewReader(v.CanonicalInput))
	dec.UseNumber()
	var in any
	require.NoError(t, dec.Decode(&in))
	out, err := canonicalJSON(in)
	require.NoError(t, err)
	assert.Equal(t, v.Canonical, string(out))
}

func TestTypedDataHashReferenceVector(t *testing.T) {
	v := loadVectors(t)
	var td apitypes.TypedData
	require.NoError(t, json.Unmarshal(v.TypedData, &td))
	h, err := TypedDataHash(td)
	require.NoError(t, err)
	assert.Equal(t, "0x"+v.TypedDataHash, h.Hex())

	// Without an explicit EIP712Domain type it is derived from the domain.
	delete(td.Types, "EIP712Domain")
	h2, err := TypedDataHash(td)
	require.NoError(t, err)
	assert.Equal(t, h, h2)
	_, ok := td.Types["EIP712Domain"]
	assert.False(t, ok, "the caller's types are not modified")
}

func TestCDPUnsignedTxReferenceEncoding(t *testing.T) {
	raw, err := unsignedCDPTx(8453, TxRequest{To: vecUSDC, Value: big.NewInt(12345), Data: common.FromHex("0xa9059cbb")})
	require.NoError(t, err)
	assert.Equal(t, loadVectors(t).CDPUnsignedTx, hexutil.Encode(raw))
}

func walletAuthKey(t *testing.T) (string, *ecdsa.PrivateKey) {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	der, err := x509.MarshalPKCS8PrivateKey(k)
	require.NoError(t, err)
	return "wallet-auth:" + base64.StdEncoding.EncodeToString(der), k
}

// privyStub records requests and answers RPC calls by signing with key.
type privyStub struct {
	t    *testing.T
	key  *ecdsa.PrivateKey // the wallet's secp256k1 key
	mu   sync.Mutex
	reqs []recorded
}

type recorded struct {
	path   string
	header http.Header
	body   map[string]any
}

func (s *privyStub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	var body map[string]any
	_ = json.Unmarshal(raw, &body)
	s.mu.Lock()
	s.reqs = append(s.reqs, recorded{path: r.URL.Path, header: r.Header.Clone(), body: body})
	s.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	switch {
	case r.URL.Path == "/v1/key_quorums":
		_, _ = w.Write([]byte(`{"id":"kq_1"}`))
	case r.URL.Path == "/v1/wallets":
		_, _ = w.Write([]byte(`{"id":"w_1","address":"` + strings.ToLower(crypto.PubkeyToAddress(s.key.PublicKey).Hex()) + `","chain_type":"ethereum"}`))
	case strings.HasSuffix(r.URL.Path, "/rpc"):
		params, _ := body["params"].(map[string]any)
		var h common.Hash
		switch body["method"] {
		case "secp256k1_sign":
			h = common.HexToHash(params["hash"].(string))
		case "personal_sign":
			h = MessageHash([]byte(params["message"].(string)))
		case "eth_sendTransaction":
			_, _ = w.Write([]byte(`{"data":{"hash":"0x` + strings.Repeat("ab", 32) + `"}}`))
			return
		default:
			http.Error(w, `{"error":"unsupported"}`, http.StatusBadRequest)
			return
		}
		sig, err := crypto.Sign(h[:], s.key)
		require.NoError(s.t, err) // v = 0/1, as Privy may return
		_, _ = w.Write([]byte(`{"data":{"signature":"` + hexutil.Encode(sig) + `"}}`))
	default:
		http.NotFound(w, r)
	}
}

func newPrivyTest(t *testing.T) (*privyClient, *privyStub, *ecdsa.PrivateKey) {
	t.Helper()
	authKey, authPriv := walletAuthKey(t)
	walletKey, err := crypto.GenerateKey()
	require.NoError(t, err)
	stub := &privyStub{t: t, key: walletKey}
	srv := httptest.NewServer(stub)
	t.Cleanup(srv.Close)
	c := newPrivyClient("app", "secret", srv.URL+"/v1", `"`+authKey+`, wallet-auth:not-base64!"`, srv.Client(), zap.NewNop())
	require.Len(t, c.keys, 1, "the invalid key is skipped")
	return c, stub, authPriv
}

func TestPrivyClientRequests(t *testing.T) {
	ctx := context.Background()
	c, stub, authPriv := newPrivyTest(t)

	pub := c.publicKeys()
	require.Len(t, pub, 1)
	der, _ := base64.StdEncoding.DecodeString(pub[0])
	assert.Len(t, der, 91)

	id, err := c.createKeyQuorum(ctx, []string{"did:privy:user"}, nil, 1, "intentkit:test")
	require.NoError(t, err)
	assert.Equal(t, "kq_1", id)
	q := stub.reqs[0]
	assert.Equal(t, map[string]any{"user_ids": []any{"did:privy:user"}, "authorization_threshold": float64(1),
		"display_name": "intentkit:test"}, q.body)
	assert.Empty(t, q.header.Get("privy-authorization-signature"), "key quorum creation is not signed")
	user, pass, ok := (&http.Request{Header: q.header}).BasicAuth()
	assert.True(t, ok)
	assert.Equal(t, "app", user)
	assert.Equal(t, "secret", pass)
	assert.Equal(t, "app", q.header.Get("privy-app-id"))

	w, err := c.createWallet(ctx, "kq_1")
	require.NoError(t, err)
	assert.Equal(t, crypto.PubkeyToAddress(stub.key.PublicKey).Hex(), w.Address, "address is checksummed")
	cw := stub.reqs[1]
	assert.Equal(t, map[string]any{"chain_type": "ethereum", "owner_id": "kq_1"}, cw.body)

	// The authorization signature verifies over the canonical payload.
	sigHeader := cw.header.Get("privy-authorization-signature")
	require.NotEmpty(t, sigHeader)
	sig, err := base64.StdEncoding.DecodeString(sigHeader)
	require.NoError(t, err)
	payload, err := canonicalJSON(map[string]any{"version": 1, "method": "POST", "url": c.baseURL + "/wallets",
		"body": cw.body, "headers": map[string]string{"privy-app-id": "app"}})
	require.NoError(t, err)
	digest := sha256.Sum256(payload)
	assert.True(t, ecdsa.VerifyASN1(&authPriv.PublicKey, digest[:], sig))

	// Signatures come back with v normalized to 27/28 and recover the wallet.
	h := crypto.Keccak256Hash([]byte("x"))
	got, err := c.signHash(ctx, "w_1", h)
	require.NoError(t, err)
	assert.Contains(t, []byte{27, 28}, got[64])
	assert.Equal(t, crypto.PubkeyToAddress(stub.key.PublicKey), recoverAddr(t, h, got))

	msg := []byte("hello")
	got, err = c.personalSign(ctx, "w_1", msg)
	require.NoError(t, err)
	assert.Equal(t, crypto.PubkeyToAddress(stub.key.PublicKey), recoverAddr(t, MessageHash(msg), got))
	assert.Equal(t, map[string]any{"message": "hello", "encoding": "utf-8"}, stub.reqs[len(stub.reqs)-1].body["params"])

	_, _ = c.personalSign(ctx, "w_1", []byte{0xff, 0x00})
	assert.Equal(t, map[string]any{"message": "0xff00", "encoding": "hex"}, stub.reqs[len(stub.reqs)-1].body["params"])

	txh, err := c.sendTransaction(ctx, "w_1", 8453, TxRequest{To: vecUSDC, Value: big.NewInt(10), Data: []byte{1}})
	require.NoError(t, err)
	assert.Equal(t, common.HexToHash("0x"+strings.Repeat("ab", 32)), txh)
	send := stub.reqs[len(stub.reqs)-1]
	assert.Equal(t, "/v1/wallets/w_1/rpc", send.path)
	assert.Equal(t, "eip155:8453", send.body["caip2"])
	assert.Equal(t, map[string]any{"transaction": map[string]any{"to": vecUSDC.Hex(), "value": "0xa", "data": "0x01"}},
		send.body["params"])
}

func TestPrivyTypedDataShape(t *testing.T) {
	var td apitypes.TypedData
	require.NoError(t, json.Unmarshal(loadVectors(t).TypedData, &td))
	out, err := json.Marshal(privyTypedData(td))
	require.NoError(t, err)
	var m map[string]any
	require.NoError(t, json.Unmarshal(out, &m))
	assert.Equal(t, "Mail", m["primary_type"])
	assert.NotContains(t, m, "primaryType")
	assert.Equal(t, float64(8453), m["domain"].(map[string]any)["chainId"])
}

func recoverAddr(t *testing.T, h common.Hash, sig []byte) common.Address {
	t.Helper()
	s := append([]byte{}, sig...)
	s[64] -= 27
	pub, err := crypto.SigToPub(h[:], s)
	require.NoError(t, err)
	return crypto.PubkeyToAddress(*pub)
}

// cdpStub checks CDP auth headers and signs hashes with key.
type cdpStub struct {
	t       *testing.T
	key     *ecdsa.PrivateKey
	apiPub  *ecdsa.PublicKey
	wallPub *ecdsa.PublicKey
	reqs    []recorded
}

func (s *cdpStub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	var body map[string]any
	_ = json.Unmarshal(raw, &body)
	s.reqs = append(s.reqs, recorded{path: r.URL.Path, header: r.Header.Clone(), body: body})

	// API key JWT: ES256, bound to method + host + path.
	bearer := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	claims := jwt.MapClaims{}
	_, err := jwt.ParseWithClaims(bearer, claims, func(*jwt.Token) (any, error) { return s.apiPub, nil })
	if err != nil || claims["sub"] != "key-id" {
		http.Error(w, `{"errorType":"unauthorized","errorMessage":"bad jwt"}`, http.StatusUnauthorized)
		return
	}
	uris, _ := claims["uris"].([]any)
	if len(uris) != 1 || uris[0] != r.Method+" "+r.Host+r.URL.Path {
		http.Error(w, `{"errorType":"unauthorized","errorMessage":"bad uri"}`, http.StatusUnauthorized)
		return
	}
	if r.Method == http.MethodPost {
		wc := jwt.MapClaims{}
		if _, err := jwt.ParseWithClaims(r.Header.Get("X-Wallet-Auth"), wc, func(*jwt.Token) (any, error) { return s.wallPub, nil }); err != nil {
			http.Error(w, `{"errorType":"unauthorized","errorMessage":"bad wallet jwt"}`, http.StatusUnauthorized)
			return
		}
		sum := sha256.Sum256(raw)
		if wc["reqHash"] != hexutil.Encode(sum[:])[2:] {
			http.Error(w, `{"errorType":"unauthorized","errorMessage":"bad body hash"}`, http.StatusUnauthorized)
			return
		}
	}
	w.Header().Set("Content-Type", "application/json")
	switch {
	case r.URL.Path == "/platform/v2/evm/accounts":
		_, _ = w.Write([]byte(`{"address":"` + crypto.PubkeyToAddress(s.key.PublicKey).Hex() + `"}`))
	case strings.HasSuffix(r.URL.Path, "/sign"):
		h := common.HexToHash(body["hash"].(string))
		sig, _ := crypto.Sign(h[:], s.key)
		sig[64] += 27
		_, _ = w.Write([]byte(`{"signature":"` + hexutil.Encode(sig) + `"}`))
	case strings.HasSuffix(r.URL.Path, "/send/transaction"):
		_, _ = w.Write([]byte(`{"transactionHash":"0x` + strings.Repeat("cd", 32) + `"}`))
	default:
		http.Error(w, `{"errorType":"not_found","errorMessage":"no route"}`, http.StatusNotFound)
	}
}

func TestCDPWallet(t *testing.T) {
	ctx := context.Background()
	apiKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	apiDER, err := x509.MarshalECPrivateKey(apiKey)
	require.NoError(t, err)
	walletKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	walletDER, err := x509.MarshalPKCS8PrivateKey(walletKey)
	require.NoError(t, err)
	acct, err := crypto.GenerateKey()
	require.NoError(t, err)

	stub := &cdpStub{t: t, key: acct, apiPub: &apiKey.PublicKey, wallPub: &walletKey.PublicKey}
	srv := httptest.NewServer(stub)
	t.Cleanup(srv.Close)
	api := &cdpClient{
		keyID:        "key-id",
		keySecret:    string(pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: apiDER})),
		walletSecret: base64.StdEncoding.EncodeToString(walletDER),
		baseURL:      srv.URL + "/platform", http: srv.Client(),
	}

	addr, err := api.createAccount(ctx, "wallet-1")
	require.NoError(t, err)
	assert.Equal(t, crypto.PubkeyToAddress(acct.PublicKey), addr)
	assert.Equal(t, map[string]any{"name": "wallet-1"}, stub.reqs[0].body)

	m := &Manager{cdp: api}
	n := network(t, "base-mainnet")
	row := &models.TeamWallet{ID: "w", WalletProvider: models.WalletProviderCDP, EVMWalletAddress: ptr(addr.Hex())}
	w, err := m.openCDP(base{m: m, net: n, provider: "cdp"}, row)
	require.NoError(t, err)

	msg := []byte("hello")
	sig, err := w.SignMessage(ctx, msg)
	require.NoError(t, err)
	assert.Equal(t, addr, recoverAddr(t, MessageHash(msg), sig))

	h, err := w.SendTransaction(ctx, TxRequest{To: vecUSDC, Data: []byte{0xa9}})
	require.NoError(t, err)
	assert.Equal(t, common.HexToHash("0x"+strings.Repeat("cd", 32)), h)
	send := stub.reqs[len(stub.reqs)-1]
	assert.Equal(t, "/platform/v2/evm/accounts/"+addr.Hex()+"/send/transaction", send.path)
	assert.Equal(t, "base", send.body["network"])
	want, _ := unsignedCDPTx(8453, TxRequest{To: vecUSDC, Data: []byte{0xa9}})
	assert.Equal(t, hexutil.Encode(want), send.body["transaction"])

	// API errors surface the CDP message.
	bad := &cdpClient{keyID: "other", keySecret: api.keySecret, walletSecret: api.walletSecret, baseURL: api.baseURL, http: api.http}
	_, err = bad.createAccount(ctx, "x")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "bad jwt")
}

func ptr[T any](v T) *T { return &v }
