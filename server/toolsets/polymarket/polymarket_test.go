package polymarket

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/signer/core/apitypes"
	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/crestalnetwork/intentkit/server/internal/secrettest"
	"github.com/crestalnetwork/intentkit/server/internal/testdb"
	"github.com/crestalnetwork/intentkit/server/models"
	"github.com/crestalnetwork/intentkit/server/secret"
	"github.com/crestalnetwork/intentkit/server/tool"
	"github.com/crestalnetwork/intentkit/server/tool/tooltest"
	"github.com/crestalnetwork/intentkit/server/toolsets/internal/chaintest"
	"github.com/crestalnetwork/intentkit/server/wallets"
)

// newChain serves a simulated wallet to the tools.
func newChain(t *testing.T) *chaintest.Chain {
	t.Helper()
	c := chaintest.New(t, chaintest.Config{})
	c.Install(t)
	old := lookupWallet
	lookupWallet = func(_ context.Context, _ *tool.Scope, address string) (*models.TeamWallet, error) {
		if !strings.EqualFold(address, c.Addr.Hex()) {
			return nil, errors.New("wallet is not one of this team's wallets")
		}
		return c.Row(), nil
	}
	t.Cleanup(func() { lookupWallet = old })
	return c
}

// serve points every API at h.
func serve(t *testing.T, h http.HandlerFunc) {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	oldG, oldC, oldD := gammaURL, clobURL, dataURL
	gammaURL, clobURL, dataURL = srv.URL+"/gamma", srv.URL, srv.URL+"/data-api"
	t.Cleanup(func() { gammaURL, clobURL, dataURL = oldG, oldC, oldD })
}

// setup serves h and a simulated wallet.
func setup(t *testing.T, h http.HandlerFunc) *chaintest.Chain {
	t.Helper()
	serve(t, h)
	return newChain(t)
}

func run(t *testing.T, ctx context.Context, tl *tool.Tool, in any) (string, bool) {
	t.Helper()
	text, isErr, err := tooltest.Call(ctx, tl, in)
	require.NoError(t, err)
	return text, isErr
}

func TestRegistered(t *testing.T) {
	ts, ok := tool.Get("polymarket")
	require.True(t, ok)
	assert.Equal(t, "Polymarket", ts.Title)
	assert.Equal(t, []string{"Crypto", "Analytics"}, ts.Tags)
	assert.True(t, ts.Wallet)
	assert.NotEmpty(t, ts.IconData)
	type flags struct {
		price    int64
		teamOnly bool
	}
	got := map[string]flags{}
	var names []string
	for _, tl := range ts.Tools {
		names = append(names, tl.Name)
		got[tl.Name] = flags{tl.Price.IntPart(), tl.TeamOnly}
		if p, ok := tl.Info().Parameters["wallet_address"]; ok {
			assert.Equal(t, wallets.AddressArgDescription, p.(map[string]any)["description"])
		}
	}
	assert.Equal(t, []string{"polymarket_search_markets", "polymarket_get_market", "polymarket_get_orderbook",
		"polymarket_get_price_history", "polymarket_place_order", "polymarket_cancel_order", "polymarket_get_positions",
		"polymarket_get_orders", "polymarket_get_trades"}, names)
	assert.Equal(t, map[string]flags{
		"polymarket_search_markets": {1, false}, "polymarket_get_market": {2, false}, "polymarket_get_orderbook": {1, false},
		"polymarket_get_price_history": {2, false}, "polymarket_place_order": {100, true}, "polymarket_cancel_order": {10, true},
		"polymarket_get_positions": {5, false}, "polymarket_get_orders": {5, true}, "polymarket_get_trades": {5, true},
	}, got)
}

// Signature vectors generated with eth_account 0.14 and the web3
// documentation key vectorKey. The HMAC vectors use an independent reference
// implementation.
const (
	vectorKey          = "4c0883a69102937d6231471b5dbb6204fe5129617082792ae468d01a3f362318"
	vecTokenID         = "62813604754427508641245639139740674925348067927945159093643391364730231238161"
	vecOrderHash       = "0x5c4964313d57b61c9d716cb078a61d65a64b4819077c7852586b8a9f4c1810dd"
	vecOrderSig        = "0xb486d644eb7f09ec0b3effd6b18315aadbf11ac8947cc230f20a941687733fbb0d720732effe2db63a78e466e2544b33532bd2256ea25fa307e0ee9abfaaa7721b"
	vecNegRiskHash     = "0x5cf1dda8fd9ee0e18e997252c46b46d238b00bceeb5eccf68acfadd5c069d9af"
	vecNegRiskSig      = "0xc88b1235589ed703ac2695824f6cd0185b4fd61c2300422b09cb1f4cd03ffd6a6caf4ed30d809ca2084f96bb51e381bee723c9bae14ff461b87c5ad1eb0dadaf1b"
	vecClobAuthHash    = "0xb4ca6cadf435b394f37d55fe6730d2276aab5e56dd314d32c34f7bad0286b188"
	vecClobAuthSig     = "0xaa541ee28fab54d848c37e4d6c69ce3bca78c3c67bbfe102e9736de2589f18573619c82c113a99cbd31a576b4166a9b2964de7a6845770dc4beb1ad757c4ae1d1b"
	vecSecret          = "AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8="
	vecHMACGetOrders   = "NTt0e8XQzUuVTici5whIU-0NfgRXijqf0FarNw-ik2Q="
	vecHMACDeleteOrder = "R6Zjd0XmcT575-SA5KWD9BUc-qkFqvudAxkHd3R1vpw="
)

func sign(t *testing.T, td apitypes.TypedData) (common.Hash, string) {
	t.Helper()
	h, err := wallets.TypedDataHash(td)
	require.NoError(t, err)
	key, err := crypto.HexToECDSA(vectorKey)
	require.NoError(t, err)
	sig, err := crypto.Sign(h[:], key)
	require.NoError(t, err)
	sig[64] += 27
	return h, hexutil.Encode(sig)
}

// signedBy reports whether sig over td was made by signer.
func signedBy(t *testing.T, td apitypes.TypedData, sig string, signer common.Address) bool {
	t.Helper()
	h, err := wallets.TypedDataHash(td)
	require.NoError(t, err)
	b, err := hexutil.Decode(sig)
	require.NoError(t, err)
	require.Len(t, b, 65)
	b[64] -= 27
	pub, err := crypto.SigToPub(h[:], b)
	require.NoError(t, err)
	return crypto.PubkeyToAddress(*pub) == signer
}

func TestSignatureReferenceVectors(t *testing.T) {
	key, err := crypto.HexToECDSA(vectorKey)
	require.NoError(t, err)
	addr := crypto.PubkeyToAddress(key.PublicKey)
	id, _ := new(big.Int).SetString(vecTokenID, 10)
	order := newOrder(addr, addr, id, "BUY", big.NewInt(6500000), big.NewInt(10000000), 1000, 123456789)
	assert.Equal(t, sigEOA, order.SignatureType)
	for verifier, want := range map[common.Address][2]string{
		exchange:        {vecOrderHash, vecOrderSig},
		negRiskExchange: {vecNegRiskHash, vecNegRiskSig},
	} {
		h, sig := sign(t, order.typedData(verifier))
		assert.Equal(t, want[0], h.Hex())
		assert.Equal(t, want[1], sig)
	}
	h, sig := sign(t, clobAuthTypedData(addr, "1700000000"))
	assert.Equal(t, vecClobAuthHash, h.Hex())
	assert.Equal(t, vecClobAuthSig, sig)

	got, err := hmacSignature(vecSecret, "1700000000", "GET", "/data/orders", "")
	require.NoError(t, err)
	assert.Equal(t, vecHMACGetOrders, got)
	body, _ := json.Marshal(map[string]string{"orderID": "0xabc"})
	got, err = hmacSignature(vecSecret, "1700000000", "DELETE", "/order", string(body))
	require.NoError(t, err)
	assert.Equal(t, vecHMACDeleteOrder, got)
	got, err = hmacSignature(strings.TrimRight(vecSecret, "="), "1700000000", "GET", "/data/orders", "")
	require.NoError(t, err)
	assert.Equal(t, vecHMACGetOrders, got, "unpadded secrets decode too")

	// A Safe trades from the Safe, signed by its owner.
	safe := common.HexToAddress("0x00000000000000000000000000000000005AFE00")
	assert.Equal(t, sigGnosisSafe, newOrder(safe, addr, id, "SELL", big.NewInt(1), big.NewInt(1), 0, 1).SignatureType)
}

func TestOrderAmounts(t *testing.T) {
	for _, c := range []struct {
		buy          bool
		price, size  string
		tick         string
		maker, taker string
	}{
		{true, "0.65", "10", "0.01", "6500000", "10000000"},
		{false, "0.65", "10", "0.01", "10000000", "6500000"},
		{true, "0.653", "10.129", "0.01", "6578000", "10120000"},  // price rounds to the tick, size down to 0.01
		{true, "0.655", "10.129", "0.001", "6628600", "10120000"}, // finer tick keeps the price
		{false, "0.5", "3", "0.25", "3000000", "1500000"},         // unknown ticks use 0.01
		{true, "0.29", "100", "0.01", "29000000", "100000000"},    // no float truncation (0.29*1e6)
	} {
		maker, taker, err := orderAmounts(c.buy, decimal.RequireFromString(c.price), decimal.RequireFromString(c.size), c.tick)
		require.NoError(t, err, c)
		assert.Equal(t, c.maker, maker.String(), c)
		assert.Equal(t, c.taker, taker.String(), c)
	}
	_, _, err := orderAmounts(true, decimal.RequireFromString("0.999"), decimal.NewFromInt(1), "0.01")
	assert.ErrorContains(t, err, "price must be between 0.01 and 0.99")
	_, _, err = orderAmounts(true, decimal.RequireFromString("0.5"), decimal.RequireFromString("0.009"), "0.01")
	assert.ErrorContains(t, err, "size must be at least 0.01 shares")
}

// clobStub is the authenticated CLOB: it checks L1 and L2 signatures.
type clobStub struct {
	t                *testing.T
	owner            common.Address
	creates, derives atomic.Int32
	createFails      bool
	handle           func(w http.ResponseWriter, r *http.Request, body []byte)
}

const stubSecret = "c2VjcmV0LXNlY3JldC1zZWNyZXQtc2VjcmV0LTEyMzQ="

func (s *clobStub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	t := s.t
	body, _ := io.ReadAll(r.Body)
	switch {
	case strings.HasPrefix(r.URL.Path, "/auth/"):
		ts := r.Header.Get("POLY_TIMESTAMP")
		assert.Equal(t, s.owner.Hex(), r.Header.Get("POLY_ADDRESS"))
		assert.Equal(t, "0", r.Header.Get("POLY_NONCE"))
		assert.True(t, signedBy(t, clobAuthTypedData(s.owner, ts), r.Header.Get("POLY_SIGNATURE"), s.owner), "L1 signature")
		if r.URL.Path == "/auth/api-key" {
			assert.Equal(t, http.MethodPost, r.Method)
			s.creates.Add(1)
			if s.createFails {
				http.Error(w, `{"error":"Could not create api key"}`, http.StatusBadRequest)
				return
			}
		} else {
			assert.Equal(t, "/auth/derive-api-key", r.URL.Path)
			assert.Equal(t, http.MethodGet, r.Method)
			s.derives.Add(1)
		}
		_, _ = w.Write([]byte(`{"apiKey":"key-1","secret":"` + stubSecret + `","passphrase":"pass-1"}`))
	default:
		// L2: the HMAC covers the path without the query.
		assert.Equal(t, "key-1", r.Header.Get("POLY_API_KEY"))
		assert.Equal(t, "pass-1", r.Header.Get("POLY_PASSPHRASE"))
		assert.Equal(t, s.owner.Hex(), r.Header.Get("POLY_ADDRESS"))
		secret, _ := base64.URLEncoding.DecodeString(stubSecret)
		mac := hmac.New(sha256.New, secret)
		mac.Write([]byte(r.Header.Get("POLY_TIMESTAMP") + r.Method + r.URL.Path + string(body)))
		assert.Equal(t, base64.URLEncoding.EncodeToString(mac.Sum(nil)), r.Header.Get("POLY_SIGNATURE"), "L2 signature")
		s.handle(w, r, body)
	}
}

func TestPlaceOrder(t *testing.T) {
	chain := newChain(t)
	var orders atomic.Int32
	stub := &clobStub{t: t, owner: chain.Addr}
	stub.handle = func(w http.ResponseWriter, r *http.Request, body []byte) {
		require.Equal(t, "/order", r.URL.Path)
		var req struct {
			Order     signedOrder `json:"order"`
			Owner     string      `json:"owner"`
			OrderType string      `json:"orderType"`
		}
		require.NoError(t, json.Unmarshal(body, &req))
		assert.Equal(t, "key-1", req.Owner)
		assert.Equal(t, "GTC", req.OrderType)
		o := req.Order
		assert.Equal(t, chain.Addr.Hex(), o.Maker)
		assert.Equal(t, chain.Addr.Hex(), o.Signer)
		assert.Equal(t, "BUY", o.Side)
		assert.Equal(t, "6628600", o.MakerAmount)
		assert.Equal(t, "10120000", o.TakerAmount)
		assert.Equal(t, "1000", o.FeeRateBps, "the market's fee rate is signed")
		assert.Less(t, o.Salt, int64(1)<<53)
		sig := o.Signature
		o.Signature = ""
		assert.True(t, signedBy(t, o.typedData(negRiskExchange), sig, chain.Addr), "signed for the neg-risk exchange")
		if orders.Add(1) == 2 {
			_, _ = w.Write([]byte(`{"success":false,"errorMsg":"not enough balance / allowance"}`))
			return
		}
		_, _ = w.Write([]byte(`{"success":true,"errorMsg":"","orderID":"0xorder","status":"live"}`))
	}
	serve(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/tick-size/" + vecTokenID:
			_, _ = w.Write([]byte(`{"minimum_tick_size":0.001}`))
		case "/fee-rate/" + vecTokenID:
			_, _ = w.Write([]byte(`{"base_fee":1000}`))
		case "/neg-risk":
			assert.Equal(t, vecTokenID, r.URL.Query().Get("token_id"))
			_, _ = w.Write([]byte(`{"neg_risk":true}`))
		default:
			stub.ServeHTTP(w, r)
		}
	})
	ctx := chain.Context()
	in := map[string]any{"wallet_address": chain.Addr.Hex(), "token_id": vecTokenID, "side": "buy",
		"price": 0.655, "size": 10.129}
	text, isErr := run(t, ctx, placeOrder, in)
	require.False(t, isErr, text)
	assert.JSONEq(t, `{"success":true,"order_id":"0xorder","status":"live","side":"BUY","price":0.655,"size":10.129,
		"token_id":"`+vecTokenID+`"}`, text)

	// A rejected order is an error. (Without a database every call derives
	// credentials; TestCredentialsStored covers reuse.)
	text, isErr = run(t, ctx, placeOrder, in)
	assert.True(t, isErr)
	assert.Contains(t, text, "order rejected: not enough balance / allowance")
	assert.Equal(t, int32(2), orders.Load())

	for _, bad := range []map[string]any{{"side": "HOLD"}, {"price": 1.0}, {"size": 0}, {"token_id": "0xabc"}} {
		args := maps.Clone(in)
		maps.Copy(args, bad)
		text, isErr = run(t, ctx, placeOrder, args)
		assert.True(t, isErr, text)
	}
	assert.Equal(t, int32(2), orders.Load())
}

func TestCancelAndListings(t *testing.T) {
	chain := newChain(t)
	stub := &clobStub{t: t, owner: chain.Addr, createFails: true}
	stub.handle = func(w http.ResponseWriter, r *http.Request, body []byte) {
		switch r.Method + " " + r.URL.Path {
		case "DELETE /order":
			assert.Equal(t, `{"orderID":"0xgone"}`, string(body))
			_, _ = w.Write([]byte(`{"canceled":[],"not_canceled":{"0xgone":"order already matched"}}`))
		case "DELETE /cancel-all":
			assert.Empty(t, body)
			_, _ = w.Write([]byte(`{"canceled":["0x1","0x2"],"not_canceled":{}}`))
		case "GET /data/orders":
			assert.Equal(t, "0xcond", r.URL.Query().Get("market"))
			_, _ = w.Write([]byte(`{"data":[{"id":"0x1","market":"0xcond","asset_id":"7","side":"BUY","price":"0.5",
				"original_size":"10","size_matched":"2.5","status":"LIVE","created_at":1700000000,"order_type":"GTC"}],"next_cursor":"LTE="}`))
		case "GET /data/trades":
			assert.Empty(t, r.URL.RawQuery)
			_, _ = w.Write([]byte(`{"data":[{"id":"t1","market":"0xcond","asset_id":"7","side":"SELL","price":"0.6","size":"4",
				"fee_rate_bps":"0","match_time":"1700000001","status":"CONFIRMED","taker_order_id":"0x9"},{"id":"t2"}]}`))
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
	}
	serve(t, stub.ServeHTTP)
	ctx := chain.Context()
	wallet := chain.Addr.Hex()

	text, isErr := run(t, ctx, cancelOrder, map[string]any{"wallet_address": wallet})
	assert.True(t, isErr)
	assert.Contains(t, text, "provide either an order_id or set cancel_all=true")

	text, isErr = run(t, ctx, cancelOrder, map[string]any{"wallet_address": wallet, "order_id": "0xgone"})
	assert.True(t, isErr)
	assert.Contains(t, text, "order 0xgone was not canceled: order already matched")
	assert.Equal(t, int32(1), stub.derives.Load(), "an existing key is derived after create fails")

	text, isErr = run(t, ctx, cancelOrder, map[string]any{"wallet_address": wallet, "cancel_all": true})
	require.False(t, isErr, text)
	assert.JSONEq(t, `{"success":true,"action":"cancel_all","message":"All open orders have been canceled",
		"details":{"canceled":["0x1","0x2"],"not_canceled":{}}}`, text)

	text, isErr = run(t, ctx, getOrders, map[string]any{"wallet_address": wallet, "market": "0xcond"})
	require.False(t, isErr, text)
	assert.JSONEq(t, `{"count":1,"orders":[{"order_id":"0x1","market":"0xcond","token_id":"7","side":"BUY","price":"0.5",
		"original_size":"10","remaining_size":"7.5","status":"LIVE","created_at":1700000000,"order_type":"GTC"}]}`, text)

	text, isErr = run(t, ctx, getTrades, map[string]any{"wallet_address": wallet, "limit": 1})
	require.False(t, isErr, text)
	assert.JSONEq(t, `{"count":1,"trades":[{"trade_id":"t1","market":"0xcond","token_id":"7","side":"SELL","price":"0.6",
		"size":"4","fee":"0","timestamp":"1700000001","status":"CONFIRMED","order_id":"0x9"}]}`, text)
	assert.Equal(t, stub.creates.Load(), stub.derives.Load(), "an existing key is derived each time create fails")
}

func TestGuestCannotTrade(t *testing.T) {
	chain := setup(t, func(http.ResponseWriter, *http.Request) { t.Error("no request for guests") })
	for _, tl := range []*tool.Tool{placeOrder, cancelOrder, getOrders, getTrades} {
		text, isErr := run(t, chain.GuestContext(), tl, map[string]any{"wallet_address": chain.Addr.Hex(), "token_id": "1",
			"side": "BUY", "price": 0.5, "size": 1, "cancel_all": true})
		assert.True(t, isErr, tl.Name)
		assert.Contains(t, text, "Signing is not allowed", tl.Name)
	}
}

func TestSearchMarkets(t *testing.T) {
	market := func(id string, closed bool) string {
		return `{"conditionId":"` + id + `","question":"Q` + id + `","description":"` + strings.Repeat("é", 250) + `",
			"outcomePrices":"[\"0.4\", \"0.6\"]","outcomes":"[\"Yes\", \"No\"]","volume24hr":1234.5,"liquidity":"99.5",
			"endDate":"2026-12-31","active":true,"closed":` + strconv.FormatBool(closed) + `}`
	}
	chain := setup(t, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		switch r.URL.Path {
		case "/gamma/public-search":
			assert.Equal(t, "bitcoin", q.Get("q"))
			assert.Equal(t, "active", q.Get("events_status"))
			assert.Equal(t, "crypto", q.Get("events_tag"))
			assert.Equal(t, "2", q.Get("limit_per_type"))
			_, _ = w.Write([]byte(`{"events":[{"markets":[` + market("0x1", true) + `,` + market("0x2", false) + `]},
				{"markets":[` + market("0x3", false) + `,` + market("0x4", false) + `]}]}`))
		case "/gamma/events":
			assert.Equal(t, "politics", q.Get("tag_slug"))
			assert.Empty(t, q.Get("closed"), "inactive listings include resolved markets")
			_, _ = w.Write([]byte(`[{"markets":[` + market("0x5", true) + `]}]`))
		case "/gamma/markets":
			assert.Equal(t, "false", q.Get("closed"))
			assert.Equal(t, "volume24hr", q.Get("order"))
			assert.Equal(t, "10", q.Get("limit"))
			_, _ = w.Write([]byte(`[` + market("0x6", false) + `]`))
		default:
			t.Errorf("unexpected %s", r.URL.Path)
		}
	})
	ctx := chain.Context()
	text, isErr := run(t, ctx, searchMarkets, map[string]any{"query": "bitcoin", "tag": "crypto", "limit": 2})
	require.False(t, isErr, text)
	var out struct {
		Markets []marketSummary `json:"markets"`
		Count   int             `json:"count"`
	}
	require.NoError(t, json.Unmarshal([]byte(text), &out))
	require.Equal(t, 2, out.Count)
	assert.Equal(t, "0x2", out.Markets[0].ConditionID, "closed markets are skipped")
	assert.Equal(t, "0x3", out.Markets[1].ConditionID)
	assert.Equal(t, strings.Repeat("é", 200), out.Markets[0].Description)
	assert.Equal(t, `["0.4", "0.6"]`, out.Markets[0].OutcomePrices)
	assert.Contains(t, text, `"volume_24h":1234.5`)

	text, _ = run(t, ctx, searchMarkets, map[string]any{"tag": "politics", "active": false})
	assert.Contains(t, text, `"condition_id":"0x5"`)
	text, _ = run(t, ctx, searchMarkets, map[string]any{})
	assert.Contains(t, text, `"condition_id":"0x6"`)
}

func TestGetMarket(t *testing.T) {
	const cond = "0x280c14084a09a377759f936bf7dd0af17758dde65353b3c26b42bf7bec9b1d17"
	body := `{"id":"5473050","conditionId":"` + cond + `","question":"MOUZ vs Spirit","description":"d",
		"outcomes":"[\"MOUZ\", \"Spirit\"]","outcomePrices":"[\"0.425\", \"0.575\"]","clobTokenIds":"[\"111\", \"222\"]",
		"volume24hr":2435777.1511269975,"volumeNum":2423669.247507001,"liquidity":"432273.56","endDate":"2026-10-10T23:45:00Z",
		"active":true,"closed":false,"negRisk":false,"slug":"cs2-mouz"}`
	chain := setup(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/gamma/markets":
			assert.Equal(t, cond, r.URL.Query().Get("condition_ids"))
			_, _ = w.Write([]byte(`[` + body + `]`))
		case "/gamma/markets/slug/cs2-mouz", "/gamma/markets/5473050":
			_, _ = w.Write([]byte(body))
		case "/gamma/markets/slug/nope":
			http.Error(w, `{"error":"not found"}`, http.StatusNotFound)
		case "/midpoint":
			if r.URL.Query().Get("token_id") == "111" {
				_, _ = w.Write([]byte(`{"mid":"0.425"}`))
				return
			}
			http.Error(w, "no book", http.StatusNotFound)
		default:
			t.Errorf("unexpected %s", r.URL.Path)
		}
	})
	ctx := chain.Context()
	want := `{"condition_id":"` + cond + `","question":"MOUZ vs Spirit","description":"d","outcomes":["MOUZ","Spirit"],
		"outcome_prices":"[\"0.425\", \"0.575\"]","tokens":[{"token_id":"111","midpoint_price":"0.425"},
		{"token_id":"222","midpoint_price":"N/A"}],"volume_24h":2435777.1511269975,"total_volume":2423669.247507001,
		"liquidity":"432273.56","end_date":"2026-10-10T23:45:00Z","active":true,"closed":false,"neg_risk":false,
		"market_slug":"cs2-mouz"}`
	for _, id := range []string{cond, "cs2-mouz", "5473050"} {
		text, isErr := run(t, ctx, getMarket, map[string]any{"market_id": id})
		require.False(t, isErr, text)
		assert.JSONEq(t, want, text, id)
	}
	text, isErr := run(t, ctx, getMarket, map[string]any{"market_id": "nope"})
	assert.True(t, isErr)
	assert.Contains(t, text, "market not found: nope")
}

func TestOrderbookAndHistory(t *testing.T) {
	chain := setup(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/book":
			// The CLOB lists both sides worst first.
			_, _ = w.Write([]byte(`{"market":"0xcond","asset_id":"7","bids":[{"price":"0.01","size":"100"},{"price":"0.41","size":"5"},
				{"price":"0.42","size":"8"}],"asks":[{"price":"0.99","size":"1"},{"price":"0.44","size":"2"},{"price":"0.43","size":"3"}],
				"tick_size":"0.01","last_trade_price":"0.420"}`))
		case "/prices-history":
			q := r.URL.Query()
			assert.Equal(t, "7", q.Get("market"))
			assert.Equal(t, "max", q.Get("interval"))
			assert.Equal(t, "60", q.Get("fidelity"))
			_, _ = w.Write([]byte(`{"history":[{"t":1,"p":0.4},{"t":2,"p":0.55},{"t":3,"p":0.39}]}`))
		default:
			t.Errorf("unexpected %s", r.URL.Path)
		}
	})
	ctx := chain.Context()
	text, isErr := run(t, ctx, getOrderbook, map[string]any{"token_id": "7"})
	require.False(t, isErr, text)
	assert.JSONEq(t, `{"token_id":"7",
		"bids":[{"price":"0.42","size":"8"},{"price":"0.41","size":"5"},{"price":"0.01","size":"100"}],
		"asks":[{"price":"0.43","size":"3"},{"price":"0.44","size":"2"},{"price":"0.99","size":"1"}],
		"summary":{"best_bid":0.42,"best_ask":0.43,"spread":0.01,"bid_depth":3,"ask_depth":3},
		"tick_size":"0.01","last_trade_price":"0.420"}`, text)

	text, isErr = run(t, ctx, getPriceHistory, map[string]any{"token_id": "7", "interval": "all"})
	require.False(t, isErr, text)
	assert.JSONEq(t, `{"token_id":"7","interval":"all","data_points":3,
		"history":[{"timestamp":1,"price":0.4},{"timestamp":2,"price":0.55},{"timestamp":3,"price":0.39}],
		"summary":{"current":0.39,"high":0.55,"low":0.39,"change":-0.01}}`, text)

	text, isErr = run(t, ctx, getPriceHistory, map[string]any{"token_id": "7", "fidelity": 501})
	assert.True(t, isErr, text)
}

func TestGetPositions(t *testing.T) {
	chain := newChain(t)
	serve(t, func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "/data-api/positions", r.URL.Path)
		if r.URL.Query().Get("user") == chain.Addr.Hex() {
			_, _ = w.Write([]byte(`[{"conditionId":"0xc","asset":"7","size":3130.8,"avgPrice":0.436,"currentValue":0,
				"cashPnl":-1365.2,"title":"NYC temperature","outcome":"Yes"}]`))
			return
		}
		_, _ = w.Write([]byte(`[]`))
	})
	ctx := chain.Context()
	addr := strings.ToLower(chain.Addr.Hex())
	text, isErr := run(t, ctx, getPositions, map[string]any{"wallet_address": addr})
	require.False(t, isErr, text)
	assert.JSONEq(t, `{"wallet_address":"`+addr+`","count":1,"positions":[{"market":"0xc","title":"NYC temperature",
		"token_id":"7","side":"Yes","size":3130.8,"avg_price":0.436,"current_value":0,"pnl":-1365.2}]}`, text)

	text, isErr = run(t, ctx, getPositions, map[string]any{"wallet_address": "0x0000000000000000000000000000000000000001"})
	assert.True(t, isErr, "only team wallets")
	assert.Contains(t, text, "not one of this team's wallets")
}

// TestCredentialsStored checks that credentials remain sealed under the
// existing agent tool data key.
func TestCredentialsStored(t *testing.T) {
	secrettest.Use(t, "k1")
	db := testdb.New(t)
	chain := newChain(t)
	chain.Env.DB = db
	stub := &clobStub{t: t, owner: chain.Addr, handle: func(w http.ResponseWriter, _ *http.Request, _ []byte) { _, _ = w.Write([]byte(`[]`)) }}
	serve(t, stub.ServeHTTP)
	ctx := chain.Context()
	in := map[string]any{"wallet_address": chain.Addr.Hex()}
	_, isErr := run(t, ctx, getOrders, in)
	require.False(t, isErr)

	var stored apiCreds
	key := "api_creds:" + strings.ToLower(chain.Addr.Hex())
	found, err := models.GetAgentToolData(context.Background(), db, "agent1", "polymarket", key, &stored)
	require.NoError(t, err)
	require.True(t, found)
	for _, f := range stored.fields() {
		assert.True(t, secret.IsSealed(*f))
	}
	stale, err := stored.open()
	require.NoError(t, err)
	assert.False(t, stale)
	assert.Equal(t, apiCreds{APIKey: "key-1", APISecret: stubSecret, APIPassphrase: "pass-1",
		WalletAddress: chain.Addr.Hex()}, stored)

	// Later calls read them back instead of deriving.
	_, isErr = run(t, ctx, getOrders, in)
	require.False(t, isErr)
	assert.Equal(t, int32(1), stub.creates.Load())

	// Plaintext ones (from before encryption) are used and stored sealed.
	require.NoError(t, models.SaveAgentToolData(context.Background(), db, "agent1", "polymarket", key, stored))
	_, isErr = run(t, ctx, getOrders, in)
	require.False(t, isErr)
	assert.Equal(t, int32(1), stub.creates.Load())
	var again apiCreds
	_, err = models.GetAgentToolData(context.Background(), db, "agent1", "polymarket", key, &again)
	require.NoError(t, err)
	assert.True(t, secret.IsSealed(again.APISecret))
}
