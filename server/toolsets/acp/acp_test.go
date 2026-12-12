package acp

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/crestalnetwork/intentkit/server/netguard"
	"github.com/crestalnetwork/intentkit/server/tool"
	"github.com/crestalnetwork/intentkit/server/tool/tooltest"
)

// merchant is a fake ACP merchant.
type merchant struct {
	mu       sync.Mutex
	products string
	lastBody map[string]any
	lastPath string
}

func (m *merchant) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	m.lastPath = r.URL.EscapedPath()
	m.lastBody = nil
	_ = json.NewDecoder(r.Body).Decode(&m.lastBody)
	products := m.products
	m.mu.Unlock()
	write := func(s string) { _, _ = w.Write([]byte(s)) }
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/shop/products":
		write(products)
	case r.Method == http.MethodPost && r.URL.Path == "/shop/checkout_sessions":
		write(`{"id":"cs_1","status":"created","total_amount":1500000,"payment_url":"https://pay.example/cs_1"}`)
	case r.Method == http.MethodGet && r.URL.Path == "/shop/checkout_sessions/cs_1":
		write(`{"id":"cs_1","status":"paid","total_amount":1500000,"tx_hash":"0xabc",
			"items":[{"product_id":"prod_001","quantity":2},{"product_id":"prod_002"}]}`)
	case r.Method == http.MethodGet && r.URL.Path == "/shop/checkout_sessions/cs_bare":
		write(`{"id":"cs_bare","status":"created"}`)
	case r.Method == http.MethodPost && r.URL.Path == "/shop/checkout_sessions/cs_1/complete":
		write(`{"id":"cs_1","status":"completed","total_amount":1500000}`)
	case r.Method == http.MethodPost && r.URL.Path == "/shop/checkout_sessions/cs_1/cancel":
		write(`{"id":"cs_1","status":"cancelled"}`)
	case r.URL.Path == "/shop/checkout_sessions/cs_paid/cancel":
		w.WriteHeader(http.StatusConflict)
		write(`{"error":"session already paid"}`)
	case r.URL.Path == "/slow/products":
		time.Sleep(200 * time.Millisecond)
		write(`[]`)
	case r.URL.Path == "/broken/checkout_sessions":
		write(`{"status":"created"}`)
	case r.URL.Path == "/fractional/checkout_sessions":
		write(`{"id":"cs_x","total_amount":1500000.5,"payment_url":"https://pay.example/x"}`)
	case r.URL.Path == "/odd/checkout_sessions/cs_odd":
		write(`{"id":"cs_odd","status":"created","items":["junk",{"product_id":"p1","quantity":3}]}`)
	default:
		w.WriteHeader(http.StatusNotFound)
		write("not found")
	}
}

func setup(t *testing.T) (context.Context, *merchant, string) {
	m := &merchant{products: `[
		{"id":"prod_001","name":"Sticker","price":2500000,"description":"A shiny sticker"},
		{"id":"prod_002","name":"Mug","price":12345678,"description":"Ceramic"}]`}
	srv := httptest.NewServer(m)
	t.Cleanup(srv.Close)
	// tooltest's Guarded client is a plain client, so the loopback merchant
	// is reachable.
	return tooltest.Context(tooltest.Env(t)), m, srv.URL
}

func call(t *testing.T, ctx context.Context, tl *tool.Tool, in map[string]any) (string, bool) {
	t.Helper()
	text, isErr, err := tooltest.Call(ctx, tl, in)
	require.NoError(t, err)
	return text, isErr
}

func TestRegistered(t *testing.T) {
	ts, ok := tool.Get("acp")
	require.True(t, ok)
	var names []string
	for _, tl := range ts.Tools {
		names = append(names, tl.Name)
		assert.Equal(t, "1", tl.Price.String())
		assert.False(t, tl.TeamOnly)
	}
	assert.Equal(t, []string{"acp_list_products", "acp_create_checkout", "acp_get_checkout", "acp_complete_checkout", "acp_cancel_checkout"}, names)
	assert.True(t, ts.Web3)
	assert.False(t, ts.Wallet)
	assert.True(t, ts.IsAvailable(tooltest.Env(t)))
	assert.NotEmpty(t, ts.IconData)
	assert.True(t, listProducts.Parallel)
	assert.False(t, createCheckout.Parallel)
	assert.ElementsMatch(t, []string{"merchant_url", "session_id", "tx_hash", tool.DisplayMessageArg}, completeCheckout.Info().Required)
}

func TestListProducts(t *testing.T) {
	ctx, m, base := setup(t)
	text, isErr := call(t, ctx, listProducts, map[string]any{"merchant_url": base + "/shop/"})
	require.False(t, isErr, text)
	assert.Equal(t, "Available products:\n- prod_001: Sticker ($2.50 USDC) - A shiny sticker\n- prod_002: Mug ($12.35 USDC) - Ceramic", text)

	m.products = `[]`
	text, _ = call(t, ctx, listProducts, map[string]any{"merchant_url": base + "/shop"})
	assert.Equal(t, "No products available.", text)

	m.products = `{"not":"a list"}`
	text, isErr = call(t, ctx, listProducts, map[string]any{"merchant_url": base + "/shop"})
	assert.True(t, isErr)
	assert.Contains(t, text, "invalid merchant response")
}

func TestCheckoutFlow(t *testing.T) {
	ctx, m, base := setup(t)
	shop := base + "/shop"

	text, isErr := call(t, ctx, createCheckout, map[string]any{
		"merchant_url": shop, "items": []map[string]any{{"product_id": "prod_001", "quantity": 1}},
	})
	require.False(t, isErr, text)
	assert.Equal(t, "Checkout session created.\nSession ID: cs_1\nTotal: $1.500000 USDC (1500000 base units)\n"+
		"Payment URL: https://pay.example/cs_1\n\n"+
		"Next step: Call x402_pay with method=POST, url=https://pay.example/cs_1, max_value=1500000\n"+
		"Then call acp_complete_checkout with the tx_hash from the payment result.", text)
	assert.Equal(t, map[string]any{"items": []any{map[string]any{"product_id": "prod_001", "quantity": float64(1)}}}, m.lastBody)

	text, isErr = call(t, ctx, getCheckout, map[string]any{"merchant_url": shop, "session_id": "cs_1"})
	require.False(t, isErr, text)
	assert.Equal(t, "Session: cs_1\nStatus: paid\nTotal: $1.500000 USDC (1500000 base units)\nTxHash: 0xabc\n"+
		"Items: 2\n  - prod_001 x2\n  - prod_002 x1", text)

	text, _ = call(t, ctx, getCheckout, map[string]any{"merchant_url": shop, "session_id": "cs_bare"})
	assert.Equal(t, "Session: cs_bare\nStatus: created\nTotal: $0.000000 USDC (0 base units)", text)

	text, isErr = call(t, ctx, completeCheckout, map[string]any{"merchant_url": shop, "session_id": "cs_1", "tx_hash": "0xdef"})
	require.False(t, isErr, text)
	assert.Equal(t, "Order completed successfully!\nSession: cs_1\nStatus: completed\nTotal: $1.500000 USDC\nTxHash: 0xdef", text)
	assert.Equal(t, map[string]any{"tx_hash": "0xdef"}, m.lastBody)

	text, isErr = call(t, ctx, cancelCheckout, map[string]any{"merchant_url": shop, "session_id": "cs_1"})
	require.False(t, isErr, text)
	assert.Equal(t, "Session cs_1 cancelled. Status: cancelled", text)
}

func TestErrors(t *testing.T) {
	ctx, m, base := setup(t)
	text, isErr := call(t, ctx, cancelCheckout, map[string]any{"merchant_url": base + "/shop", "session_id": "cs_paid"})
	assert.True(t, isErr)
	assert.Contains(t, text, `HTTP 409: {"error":"session already paid"}`)

	text, _ = call(t, ctx, listProducts, map[string]any{"merchant_url": base + "/slow", "timeout": 0.05})
	assert.Contains(t, text, "request timed out after 0.05s")

	text, _ = call(t, ctx, createCheckout, map[string]any{"merchant_url": base + "/broken", "items": []any{}})
	assert.Contains(t, text, `merchant response is missing "id"`)

	text, _ = call(t, ctx, createCheckout, map[string]any{"merchant_url": base + "/shop", "items": []any{"prod_001"}})
	assert.Contains(t, text, "validation error: each item must be an object")
	text, _ = call(t, ctx, createCheckout, map[string]any{"merchant_url": base + "/shop"})
	assert.Contains(t, text, "validation error: items is required")
	text, _ = call(t, ctx, listProducts, map[string]any{"merchant_url": ""})
	assert.Contains(t, text, "merchant_url is required")

	text, _ = call(t, ctx, createCheckout, map[string]any{"merchant_url": base + "/fractional", "items": []any{}})
	assert.Contains(t, text, `merchant returned an invalid total_amount "1500000.5"`)
	text, _ = call(t, ctx, listProducts, map[string]any{"merchant_url": base + "/shop?x=1"})
	assert.Contains(t, text, "validation error: merchant_url must not contain a query or fragment")
	text, _ = call(t, ctx, getCheckout, map[string]any{"merchant_url": base + "/odd", "session_id": "cs_odd"})
	assert.Equal(t, "Session: cs_odd\nStatus: created\nTotal: $0.000000 USDC (0 base units)\nItems: 2\n  - p1 x3", text)

	// Session IDs are escaped into a single path segment.
	_, _ = call(t, ctx, getCheckout, map[string]any{"merchant_url": base + "/shop", "session_id": "../products"})
	assert.Equal(t, "/shop/checkout_sessions/..%2Fproducts", m.lastPath)

	text, _ = call(t, ctx, listProducts, map[string]any{"merchant_url": "http://127.0.0.1:1/x", "timeout": 1})
	assert.True(t, strings.HasPrefix(text, "tool error: network error:"), text)
}

func TestGuardedClient(t *testing.T) {
	ctx, _, base := setup(t)
	// In production the merchant is fetched with the SSRF-guarded client.
	env := tool.ScopeFrom(ctx).Env
	env.Guarded = &http.Client{Transport: blockAll{}}
	text, isErr := call(t, ctx, listProducts, map[string]any{"merchant_url": base})
	assert.True(t, isErr)
	assert.Contains(t, text, "guarded")
}

func TestBlockedMerchant(t *testing.T) {
	env := tooltest.Env(t)
	env.Guarded = netguard.NewClient(5 * time.Second)
	ctx := tooltest.Context(env)
	text, isErr := call(t, ctx, listProducts, map[string]any{"merchant_url": "http://169.254.169.254/latest"})
	assert.True(t, isErr)
	assert.Contains(t, text, "blocked request")
	assert.NotContains(t, text, "network error")
}

type blockAll struct{}

func (blockAll) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("guarded client used")
}
