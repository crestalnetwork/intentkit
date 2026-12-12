package x402

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/common/math"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/signer/core/apitypes"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/crestalnetwork/intentkit/server/internal/testdb"
	"github.com/crestalnetwork/intentkit/server/models"
	"github.com/crestalnetwork/intentkit/server/tool"
	"github.com/crestalnetwork/intentkit/server/tool/tooltest"
	"github.com/crestalnetwork/intentkit/server/toolsets/internal/chaintest"
	"github.com/crestalnetwork/intentkit/server/toolsets/internal/onchain"
	"github.com/crestalnetwork/intentkit/server/wallets"
)

var (
	usdcSepolia = common.HexToAddress("0x036CbD53842c5426634e7929541eC2318f3dCF7e")
	payTo       = common.HexToAddress("0x000000000000000000000000000000000000bEEF")
	tokenAddr   = common.HexToAddress("0x00000000000000000000000000000000000e0001")
)

func b64(v any) string {
	b, _ := json.Marshal(v)
	return base64.StdEncoding.EncodeToString(b)
}

// offer is a v2 payment requirement.
func offer(amount string, network string, asset common.Address) map[string]any {
	return map[string]any{"scheme": "exact", "network": network, "amount": amount, "asset": asset.Hex(),
		"payTo": payTo.Hex(), "maxTimeoutSeconds": 60, "extra": map[string]any{"name": "USDC", "version": "2"}}
}

func v2Required(offers ...map[string]any) string {
	return b64(map[string]any{"x402Version": 2, "error": "payment required",
		"resource": map[string]any{"url": "https://seller.example/weather", "description": "Weather data"}, "accepts": offers})
}

// seller is a fake x402 resource server.
type seller struct {
	t *testing.T
	// challenge answers unpaid requests.
	challenge func(w http.ResponseWriter)
	// paid answers requests carrying a payment; default success.
	paid func(w http.ResponseWriter, payload map[string]any)

	mu       sync.Mutex
	requests int
	payloads []map[string]any
	headers  []http.Header
	bodies   []string
}

func (s *seller) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	s.mu.Lock()
	s.requests++
	s.headers = append(s.headers, r.Header.Clone())
	s.bodies = append(s.bodies, string(body))
	s.mu.Unlock()
	sig := r.Header.Get("Payment-Signature")
	if sig == "" {
		sig = r.Header.Get("X-Payment")
	}
	if sig == "" {
		s.challenge(w)
		return
	}
	raw, err := base64.StdEncoding.DecodeString(sig)
	require.NoError(s.t, err)
	var payload map[string]any
	require.NoError(s.t, json.Unmarshal(raw, &payload))
	s.mu.Lock()
	s.payloads = append(s.payloads, payload)
	s.mu.Unlock()
	if s.paid != nil {
		s.paid(w, payload)
		return
	}
	header := "Payment-Response"
	if payload["x402Version"] == float64(1) {
		header = "X-Payment-Response"
	}
	w.Header().Set(header, b64(map[string]any{"success": true, "transaction": "0xabc", "network": "eip155:84532",
		"payer": "0x1"}))
	_, _ = w.Write([]byte("paid content"))
}

func (s *seller) start() string {
	srv := httptest.NewServer(s)
	s.t.Cleanup(srv.Close)
	return srv.URL
}

// verifyAuthorization checks an EIP-3009 payload is signed by signer.
func verifyAuthorization(t *testing.T, payload map[string]any, chainID int64, asset, signer common.Address) {
	t.Helper()
	inner := payload["payload"].(map[string]any)
	auth := inner["authorization"].(map[string]any)
	assert.Equal(t, signer.Hex(), common.HexToAddress(auth["from"].(string)).Hex())
	assert.Equal(t, payTo.Hex(), common.HexToAddress(auth["to"].(string)).Hex())
	td := apitypes.TypedData{
		Types: apitypes.Types{"TransferWithAuthorization": {
			{Name: "from", Type: "address"}, {Name: "to", Type: "address"}, {Name: "value", Type: "uint256"},
			{Name: "validAfter", Type: "uint256"}, {Name: "validBefore", Type: "uint256"}, {Name: "nonce", Type: "bytes32"},
		}},
		PrimaryType: "TransferWithAuthorization",
		Domain: apitypes.TypedDataDomain{Name: "USDC", Version: "2", ChainId: math.NewHexOrDecimal256(chainID),
			VerifyingContract: asset.Hex()},
		Message: apitypes.TypedDataMessage(auth),
	}
	h, err := wallets.TypedDataHash(td)
	require.NoError(t, err)
	sig, err := hexutil.Decode(inner["signature"].(string))
	require.NoError(t, err)
	require.Len(t, sig, 65)
	sig[64] -= 27
	pub, err := crypto.SigToPub(h[:], sig)
	require.NoError(t, err)
	assert.Equal(t, signer, crypto.PubkeyToAddress(*pub))
}

func run(t *testing.T, ctx context.Context, tl *tool.Tool, in map[string]any) (string, bool) {
	t.Helper()
	text, isErr, err := tooltest.Call(ctx, tl, in)
	require.NoError(t, err)
	return text, isErr
}

func TestRegistered(t *testing.T) {
	ts, ok := tool.Get("x402")
	require.True(t, ok)
	assert.True(t, ts.Wallet)
	assert.Equal(t, "x402.webp", ts.Icon)
	assert.NotEmpty(t, ts.IconData)
	assert.True(t, pay.TeamOnly)
	assert.True(t, httpRequest.TeamOnly)
	assert.False(t, checkPrice.TeamOnly)
	assert.False(t, getOrders.TeamOnly)
	assert.Contains(t, pay.Info().Required, "max_value")
	assert.NotContains(t, pay.Info().Required, "idempotency_key")
	params := pay.Info().Parameters["params"].(map[string]any)
	assert.Equal(t, map[string]any{"type": "string"}, params["additionalProperties"])
	prop := httpRequest.Info().Parameters["wallet_address"].(map[string]any)
	assert.Equal(t, wallets.AddressArgDescription, prop["description"])
}

func TestQueryValue(t *testing.T) {
	var v map[string]queryValue
	require.NoError(t, json.Unmarshal([]byte(`{"a":"x","b":2,"c":1.5,"d":true,"e":null,"f":12345678901234567890}`), &v))
	assert.Equal(t, map[string]queryValue{"a": "x", "b": "2", "c": "1.5", "d": "true", "e": "", "f": "12345678901234567890"}, v)
	assert.Error(t, json.Unmarshal([]byte(`{"a":[1]}`), &v))
}

func TestNewRequest(t *testing.T) {
	ctx := context.Background()
	_, err := httpArgs{Method: "PUT", URL: "https://x.example"}.newRequest(ctx, nil)
	assert.ErrorContains(t, err, "Only GET and POST are allowed")
	_, err = httpArgs{Method: "GET", URL: "/relative"}.newRequest(ctx, nil)
	assert.ErrorContains(t, err, "absolute URL")
	_, err = httpArgs{Method: "GET", URL: "https://x.example", Data: "x"}.newRequest(ctx, nil)
	assert.ErrorContains(t, err, "only supported for POST")

	req, err := httpArgs{Method: "post", URL: "https://x.example/p?a=1", Params: map[string]queryValue{"b": "2"},
		Data: map[string]any{"q": 1}, Headers: map[string]string{"X-Test": "y"}}.newRequest(ctx, map[string]string{"Idempotency-Key": "k"})
	require.NoError(t, err)
	assert.Equal(t, http.MethodPost, req.Method)
	assert.Equal(t, "https://x.example/p?a=1&b=2", req.URL.String())
	assert.Equal(t, "application/json", req.Header.Get("Content-Type"))
	assert.Equal(t, "y", req.Header.Get("X-Test"))
	assert.Equal(t, "k", req.Header.Get("Idempotency-Key"))
	b, _ := io.ReadAll(req.Body)
	assert.JSONEq(t, `{"q":1}`, string(b))

	req, err = httpArgs{Method: "POST", URL: "https://x.example", Data: "raw", Headers: map[string]string{"content-type": "text/plain"}}.newRequest(ctx, nil)
	require.NoError(t, err)
	assert.Equal(t, "text/plain", req.Header.Get("Content-Type"))
	b, _ = io.ReadAll(req.Body)
	assert.Equal(t, "raw", string(b))

	assert.Equal(t, defaultTimeout, httpArgs{}.timeout())
	assert.Equal(t, 1500*time.Millisecond, httpArgs{Timeout: 1.5}.timeout())
	assert.Equal(t, maxTimeout, httpArgs{Timeout: 1e9}.timeout())
}

func TestFormatting(t *testing.T) {
	assert.Equal(t, "200 OK", statusText(200))
	assert.Equal(t, "402 Payment Required", statusText(402))
	assert.Equal(t, "299 Success", statusText(299))
	assert.Equal(t, "599 Server Error", statusText(599))
	assert.Equal(t, strings.Repeat("a", 1000), truncate(strings.Repeat("a", 1000)))
	assert.Equal(t, strings.Repeat("a", 1000)+"... [truncated]", truncate(strings.Repeat("a", 1001)))
	// A multi-byte rune straddling the cut is dropped whole.
	assert.Equal(t, strings.Repeat("a", 999)+"... [truncated]", truncate(strings.Repeat("a", 999)+"é"+"b"))

	assert.Equal(t, map[string]any{"a": "b"}, decodeHeaderJSON(base64.StdEncoding.EncodeToString([]byte(`{"a":"b"}`))))
	assert.Equal(t, map[string]any{"a": "b"}, decodeHeaderJSON(base64.RawStdEncoding.EncodeToString([]byte(`{"a":"b"}`))))
	assert.Nil(t, decodeHeaderJSON("%%%"))

	assert.Equal(t, "base-mainnet", normalizeNetwork("eip155:8453"))
	assert.Equal(t, "avalanche-mainnet", normalizeNetwork("eip155:43114"))
	assert.Equal(t, "eip155:999999", normalizeNetwork("eip155:999999"))
	assert.Equal(t, "base", normalizeNetwork("base"))

	assert.Equal(t, "1.5 USDC", formatOrderAmount(1_500_000, "USDC"))
	assert.Equal(t, "0.01 USDC", formatOrderAmount(10_000, usdcSepolia.Hex()))
	assert.Equal(t, "1 WETH", formatOrderAmount(1e18, "WETH"))
	assert.Equal(t, "0.000001 0xabc", formatOrderAmount(1, "0xabc"))

	at := time.Date(2026, 10, 11, 8, 30, 0, 0, time.UTC)
	desc, tx := "Weather data", "0xabc"
	assert.Equal(t, "No successful x402 payment orders found for this agent.", formatOrders(nil))
	assert.Equal(t, "Recent x402 Orders (2):\n\n[1] 2026-10-11 08:30:00 UTC\n    URL: https://a.example\n"+
		"    Description: Weather data\n    Amount: 0.01 USDC\n    TxHash: 0xabc\n\n[2] 2026-10-11 08:30:00 UTC\n"+
		"    URL: https://b.example\n    Amount: 2 USDC",
		formatOrders([]order{
			{URL: "https://a.example", Description: &desc, Amount: 10_000, Asset: usdcSepolia.Hex(), TxHash: &tx, CreatedAt: at},
			{URL: "https://b.example", Amount: 2_000_000, Asset: "USDC", CreatedAt: at},
		}))
}

func TestPrefundMessages(t *testing.T) {
	p := &payment{toolName: "x402_pay", args: httpArgs{Method: "GET", URL: "https://x.example"}, log: zap.NewNop()}
	assert.EqualError(t, p.prefundMessage(errors.New("failed to send transaction: insufficient funds for gas * price + value")),
		"safe wallet prefund is temporarily unavailable. Please try again later")
	assert.ErrorContains(t, p.prefundMessage(errors.New("transaction 0x1 not confirmed yet: context deadline exceeded")),
		"not confirmed before timeout")
	assert.EqualError(t, p.prefundMessage(errors.New("boom")), "safe wallet prefund failed: boom")
}

func TestCheckPrice(t *testing.T) {
	ctx := tooltest.Context(tooltest.Env(t))
	v2 := offer("10000", "eip155:84532", usdcSepolia)
	v2["extra"].(map[string]any)["inputSchema"] = map[string]any{"type": "object"}
	required := b64(map[string]any{"x402Version": 2, "resource": map[string]any{"url": "u", "description": "Weather data"},
		"accepts": []any{v2}, "extensions": map[string]any{"bazaar": map[string]any{
			"info": map[string]any{"input": map[string]any{"city": "Paris"}, "output": "sunny"}}}})
	s := &seller{t: t, challenge: func(w http.ResponseWriter) {
		w.Header().Set("Payment-Required", required)
		w.WriteHeader(http.StatusPaymentRequired)
	}}
	url := s.start()

	text, isErr := run(t, ctx, checkPrice, map[string]any{"method": "GET", "url": url + "/weather", "params": map[string]any{"city": "Paris"}})
	require.False(t, isErr, text)
	assert.Equal(t, `Payment Required:
  Bazaar Input Example: {
    "city": "Paris"
  }
  Bazaar Output Example: "sunny"
  - Amount: 10000
    Asset: `+usdcSepolia.Hex()+`
    Network: eip155:84532
    Scheme: exact
    Pay To: `+payTo.Hex()+`
    Description: Weather data
    Max Timeout: 60s
    Input Schema: {
      "type": "object"
    }`, text)
	assert.Empty(t, s.payloads, "checking the price never pays")

	// A v1 seller answers with a JSON body.
	v1 := &seller{t: t, challenge: func(w http.ResponseWriter) {
		w.WriteHeader(http.StatusPaymentRequired)
		_, _ = w.Write([]byte(`{"x402Version":1,"error":"X-PAYMENT header is required","accepts":[{"scheme":"exact",
"network":"base-sepolia","maxAmountRequired":"5000","resource":"u","description":"Joke","payTo":"0x1","maxTimeoutSeconds":30,
"asset":"0x2","outputSchema":{"type":"string"}}]}`))
	}}
	text, isErr = run(t, ctx, checkPrice, map[string]any{"method": "POST", "url": v1.start(), "data": map[string]any{"a": 1}})
	require.False(t, isErr, text)
	assert.Contains(t, text, "  - Amount: 5000\n    Asset: 0x2\n    Network: base-sepolia\n")
	assert.Contains(t, text, "    Description: Joke\n    Max Timeout: 30s\n    Output Schema: {\n      \"type\": \"string\"\n    }")

	free := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) }))
	t.Cleanup(free.Close)
	text, isErr = run(t, ctx, checkPrice, map[string]any{"method": "GET", "url": free.URL})
	require.False(t, isErr, text)
	assert.Equal(t, "No payment required for this resource. It is freely accessible.", text)

	broken := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Payment-Required", "%%%")
		w.WriteHeader(http.StatusPaymentRequired)
	}))
	t.Cleanup(broken.Close)
	text, isErr = run(t, ctx, checkPrice, map[string]any{"method": "GET", "url": broken.URL})
	assert.True(t, isErr)
	assert.Contains(t, text, "failed to decode payment required header")

	missing := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(missing.Close)
	text, isErr = run(t, ctx, checkPrice, map[string]any{"method": "GET", "url": missing.URL})
	assert.True(t, isErr)
	assert.Contains(t, text, "unexpected response: HTTP 404")
}

func newChain(t *testing.T, env *tool.Env) *chaintest.Chain {
	c := chaintest.New(t, chaintest.Config{Env: env, Alloc: types.GenesisAlloc{tokenAddr: chaintest.Code(chaintest.TokenCode)}})
	c.Install(t)
	return c
}

func TestPay(t *testing.T) {
	c := newChain(t, nil)
	ctx := c.Context()
	s := &seller{t: t, challenge: func(w http.ResponseWriter) {
		w.Header().Set("Payment-Required", v2Required(offer("10000", "eip155:84532", usdcSepolia)))
		w.WriteHeader(http.StatusPaymentRequired)
	}}
	url := s.start()

	text, isErr := run(t, ctx, pay, map[string]any{"wallet_address": c.Addr.Hex(), "method": "POST", "url": url + "/weather",
		"max_value": 10000, "data": map[string]any{"city": "Paris"}, "idempotency_key": "key-1"})
	require.False(t, isErr, text)
	assert.Equal(t, "Status: 200 OK\nChain: eip155:84532\nTxHash: 0xabc\nContent: paid content", text)
	require.Len(t, s.payloads, 1)
	verifyAuthorization(t, s.payloads[0], 84532, usdcSepolia, c.Addr)
	accepted := s.payloads[0]["accepted"].(map[string]any)
	assert.Equal(t, "10000", accepted["amount"])
	// The paid retry repeats the request, body and idempotency key.
	require.Equal(t, 2, s.requests)
	for i := range 2 {
		assert.Equal(t, "key-1", s.headers[i].Get("Idempotency-Key"))
		assert.JSONEq(t, `{"city":"Paris"}`, s.bodies[i])
	}

	// Over max_value: refused before signing.
	text, isErr = run(t, ctx, pay, map[string]any{"wallet_address": c.Addr.Hex(), "method": "GET", "url": url, "max_value": 9999})
	assert.True(t, isErr)
	assert.Contains(t, text, "payment amount 10000 exceeds max_value 9999")
	assert.Len(t, s.payloads, 1)

	// The cheaper of two offers is paid when it fits.
	s.challenge = func(w http.ResponseWriter) {
		w.Header().Set("Payment-Required", v2Required(offer("20000", "eip155:84532", usdcSepolia), offer("500", "eip155:84532", usdcSepolia)))
		w.WriteHeader(http.StatusPaymentRequired)
	}
	text, isErr = run(t, ctx, pay, map[string]any{"wallet_address": c.Addr.Hex(), "method": "GET", "url": url, "max_value": 1000})
	require.False(t, isErr, text)
	assert.Equal(t, "500", s.payloads[1]["accepted"].(map[string]any)["amount"])

	text, isErr = run(t, ctx, pay, map[string]any{"wallet_address": c.Addr.Hex(), "method": "GET", "url": url, "max_value": 0})
	assert.True(t, isErr)
	assert.Contains(t, text, "max_value must be a positive integer")

	text, isErr = run(t, c.GuestContext(), pay, map[string]any{"wallet_address": c.Addr.Hex(), "method": "GET", "url": url, "max_value": 1})
	assert.True(t, isErr)
	assert.Contains(t, text, "Signing is not allowed")
}

func TestHTTPRequest(t *testing.T) {
	c := newChain(t, nil)
	ctx := c.Context()
	// A v1 seller: requirements in the body, X-PAYMENT header.
	s := &seller{t: t, challenge: func(w http.ResponseWriter) {
		w.WriteHeader(http.StatusPaymentRequired)
		_, _ = w.Write([]byte(`{"x402Version":1,"accepts":[{"scheme":"exact","network":"base-sepolia","maxAmountRequired":"2000000",
"resource":"u","description":"Joke","payTo":"` + payTo.Hex() + `","maxTimeoutSeconds":60,"asset":"` + usdcSepolia.Hex() + `",
"extra":{"name":"USDC","version":"2"}}]}`))
	}}
	url := s.start()

	// Uncapped: a 2 USDC payment goes through (the SDK's $1 default cap is off).
	text, isErr := run(t, ctx, httpRequest, map[string]any{"wallet_address": c.Addr.Hex(), "method": "GET", "url": url})
	require.False(t, isErr, text)
	assert.Contains(t, text, "Status: 200 OK\n")
	require.Len(t, s.payloads, 1)
	verifyAuthorization(t, s.payloads[0], 84532, usdcSepolia, c.Addr)
	assert.Len(t, s.headers[0].Get("Idempotency-Key"), 20, "an xid is generated")
	assert.NotEmpty(t, s.headers[1].Get("X-Payment"))

	// The seller refuses the payment.
	s.paid = func(w http.ResponseWriter, _ map[string]any) {
		w.WriteHeader(http.StatusPaymentRequired)
		_, _ = w.Write([]byte(`{"error":"insufficient_funds"}`))
	}
	text, isErr = run(t, ctx, httpRequest, map[string]any{"wallet_address": c.Addr.Hex(), "method": "GET", "url": url})
	assert.True(t, isErr)
	assert.Contains(t, text, `HTTP 402 - {"error":"insufficient_funds"}`)

	text, isErr = run(t, ctx, httpRequest, map[string]any{"wallet_address": c.Addr.Hex(), "method": "GET", "url": "http://127.0.0.1:1/x"})
	assert.True(t, isErr)
	assert.Contains(t, text, "x402 request to http://127.0.0.1:1/x failed")
}

// safeWallet presents the chain's native wallet as a Safe owned by another
// signer, so the prefund path can run on the simulated chain. Payments are
// signed by the native key; the fake seller does not verify them.
type safeWallet struct {
	wallets.Wallet
	owner common.Address
}

func (w *safeWallet) Provider() string              { return models.WalletProviderSafe }
func (w *safeWallet) SignerAddress() common.Address { return w.owner }

func TestSafePrefund(t *testing.T) {
	c := newChain(t, nil)
	owner := common.HexToAddress("0x0000000000000000000000000000000000000Ace")
	safe := &safeWallet{Wallet: c.Wallet(t), owner: owner}
	onchain.Wallet = func(context.Context, string) (wallets.Wallet, error) { return safe, nil }
	c.Transact(t, tokenAddr, chaintest.TokenABI, nil, "mint", c.Addr, big.NewInt(1_000_000))
	c.Transact(t, tokenAddr, chaintest.TokenABI, nil, "mint", owner, big.NewInt(4_000))

	network := "eip155:1337"
	s := &seller{t: t, challenge: func(w http.ResponseWriter) {
		w.Header().Set("Payment-Required", v2Required(offer("10000", network, tokenAddr)))
		w.WriteHeader(http.StatusPaymentRequired)
	}}
	url := s.start()
	payArgs := map[string]any{"wallet_address": c.Addr.Hex(), "method": "GET", "url": url, "max_value": 10000}

	text, isErr := run(t, c.Context(), pay, payArgs)
	require.False(t, isErr, text)
	assert.Equal(t, big.NewInt(10_000), c.TokenBalance(t, tokenAddr, owner), "the owner was topped up to the price")
	assert.Equal(t, big.NewInt(994_000), c.TokenBalance(t, tokenAddr, c.Addr))
	auth := s.payloads[0]["payload"].(map[string]any)["authorization"].(map[string]any)
	assert.Equal(t, owner.Hex(), common.HexToAddress(auth["from"].(string)).Hex(), "the owner pays")

	// Enough already: nothing moves.
	text, isErr = run(t, c.Context(), pay, payArgs)
	require.False(t, isErr, text)
	assert.Equal(t, big.NewInt(994_000), c.TokenBalance(t, tokenAddr, c.Addr))

	// An offer on another chain is not prefunded from this one.
	network = "eip155:8453"
	payArgs["max_value"] = 1_000_000
	s.challenge = func(w http.ResponseWriter) {
		w.Header().Set("Payment-Required", v2Required(offer("500000", network, tokenAddr)))
		w.WriteHeader(http.StatusPaymentRequired)
	}
	text, isErr = run(t, c.Context(), pay, payArgs)
	require.False(t, isErr, text)
	assert.Equal(t, big.NewInt(994_000), c.TokenBalance(t, tokenAddr, c.Addr))

	// The Safe cannot cover the price.
	network = "eip155:1337"
	payArgs["max_value"] = 10_000_000
	s.challenge = func(w http.ResponseWriter) {
		w.Header().Set("Payment-Required", v2Required(offer("5000000", network, tokenAddr)))
		w.WriteHeader(http.StatusPaymentRequired)
	}
	text, isErr = run(t, c.Context(), pay, payArgs)
	assert.True(t, isErr)
	assert.Contains(t, text, "safe wallet prefund failed")
}

func TestOrders(t *testing.T) {
	db := testdb.New(t)
	env := tooltest.Env(t)
	env.DB = db
	c := newChain(t, env)
	s := &seller{t: t, challenge: func(w http.ResponseWriter) {
		w.Header().Set("Payment-Required", v2Required(offer("10000", "eip155:84532", usdcSepolia)))
		w.WriteHeader(http.StatusPaymentRequired)
	}}
	url := s.start()

	ctx := c.Context()
	text, isErr := run(t, ctx, getOrders, map[string]any{})
	require.False(t, isErr, text)
	assert.Equal(t, "No successful x402 payment orders found for this agent.", text)

	// An autonomous run records its task.
	sc := *tool.ScopeFrom(ctx)
	sc.ChatID = models.AutonomousChatPrefix + "task-1"
	text, isErr = run(t, tool.WithScope(ctx, &sc), pay, map[string]any{"wallet_address": c.Addr.Hex(), "method": "GET",
		"url": url + "/weather", "max_value": 10000})
	require.False(t, isErr, text)

	var rows []order
	require.NoError(t, db.Find(&rows).Error)
	require.Len(t, rows, 1)
	o := rows[0]
	assert.Equal(t, "agent1", o.AgentID)
	assert.Equal(t, "task-1", *o.TaskID)
	assert.Equal(t, "x402_pay", o.ToolName)
	assert.Equal(t, "GET", o.Method)
	assert.Equal(t, url+"/weather", o.URL)
	assert.Equal(t, int64(10000), *o.MaxValue)
	assert.Equal(t, int64(10000), o.Amount)
	assert.Equal(t, usdcSepolia.Hex(), o.Asset)
	assert.Equal(t, "base-sepolia", o.Network)
	assert.Equal(t, payTo.Hex(), o.PayTo)
	assert.Equal(t, c.Addr.Hex(), *o.Payer)
	assert.Equal(t, "0xabc", *o.TxHash)
	assert.Equal(t, "success", o.Status)
	assert.Equal(t, 200, *o.HTTPStatus)
	assert.Equal(t, "Weather data", *o.Description)

	// x402_http_request records no max_value.
	text, isErr = run(t, ctx, httpRequest, map[string]any{"wallet_address": c.Addr.Hex(), "method": "GET", "url": url})
	require.False(t, isErr, text)

	text, isErr = run(t, ctx, getOrders, map[string]any{"limit": 1})
	require.False(t, isErr, text)
	assert.True(t, strings.HasPrefix(text, "Recent x402 Orders (1):\n\n[1] "), text)
	assert.Contains(t, text, "    URL: "+url+"\n    Description: Weather data\n    Amount: 0.01 USDC\n    TxHash: 0xabc")

	text, isErr = run(t, ctx, getOrders, map[string]any{"limit": 11})
	assert.True(t, isErr)
	assert.Contains(t, text, "limit must be between 1 and 10")
}
