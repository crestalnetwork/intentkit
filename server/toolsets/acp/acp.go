// Package acp buys products from ACP (Agentic Commerce Protocol)
// merchants: list products, open a checkout session, and complete it with
// the transaction hash of the x402 payment (made by the x402_pay tool).
package acp

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/crestalnetwork/intentkit/server/netguard"
	"github.com/crestalnetwork/intentkit/server/tool"
)

//go:embed acp.png
var icon []byte

func init() {
	tool.Register(&tool.Toolset{
		Name:        "acp",
		Title:       "ACP Commerce",
		Description: "Purchase products from ACP (Agentic Commerce Protocol) merchants using x402 crypto payments.",
		Tags:        []string{"Commerce", "Crypto"},
		Web3:        true,
		Icon:        "acp.png",
		IconData:    icon,
		Tools:       []*tool.Tool{listProducts, createCheckout, getCheckout, completeCheckout, cancelCheckout},
	})
}

const (
	// defaultTimeout is in seconds; Env.Guarded's own client timeout still
	// bounds longer values.
	defaultTimeout = 30.0
	// maxResponseChars caps the product listing returned to the model.
	maxResponseChars = 1 << 20
)

// request calls a merchant endpoint and decodes the JSON response into out.
// The merchant URL is a tool argument, so the SSRF-guarded client is used.
func request(ctx context.Context, method, merchantURL, path string, timeout float64, body, out any) error {
	if timeout <= 0 {
		timeout = defaultTimeout
	}
	base := strings.TrimRight(merchantURL, "/")
	if base == "" {
		return errors.New("validation error: merchant_url is required")
	}
	// Paths are appended to the base, so a query or fragment would swallow
	// them.
	if u, err := url.Parse(base); err == nil && (u.RawQuery != "" || u.ForceQuery || u.Fragment != "") {
		return errors.New("validation error: merchant_url must not contain a query or fragment")
	}
	data, err := tool.Do(ctx, tool.ScopeFrom(ctx).Env.Guarded, tool.Request{
		Method: method, URL: base + path, Body: body,
		Timeout: time.Duration(timeout * float64(time.Second)),
	})
	if err != nil {
		var he *tool.HTTPError
		switch {
		case errors.As(err, &he):
			return fmt.Errorf("HTTP %d: %s", he.Status, he.Body)
		case errors.Is(err, context.DeadlineExceeded):
			return fmt.Errorf("request timed out after %gs", timeout)
		case errors.Is(err, netguard.ErrBlocked):
			return err
		default:
			return fmt.Errorf("network error: %w", err)
		}
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	if err := dec.Decode(out); err != nil {
		return fmt.Errorf("invalid merchant response: %w", err)
	}
	return nil
}

// fields returns the required response fields as text, failing on the
// first missing one.
func fields(m map[string]any, keys ...string) ([]string, error) {
	out := make([]string, len(keys))
	for i, k := range keys {
		v, ok := m[k]
		if !ok {
			return nil, fmt.Errorf("merchant response is missing %q", k)
		}
		out[i] = text(v)
	}
	return out, nil
}

// fieldOr returns an optional response field as text, def when missing.
func fieldOr(m map[string]any, key, def string) string {
	if v, ok := m[key]; ok {
		return text(v)
	}
	return def
}

// text renders a decoded JSON value: strings and numbers as is, anything
// else as JSON.
func text(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case json.Number:
		return x.String()
	default:
		b, _ := json.Marshal(x)
		return string(b)
	}
}

// usdc converts a base-unit amount (6 decimals) to USDC.
func usdc(v any) float64 {
	var f float64
	switch x := v.(type) {
	case json.Number:
		f, _ = x.Float64()
	case string:
		f, _ = strconv.ParseFloat(x, 64)
	}
	return f / 1_000_000
}

// sessionPath is the checkout session URL path, the ID escaped as a path
// segment.
func sessionPath(id, suffix string) string {
	return "/checkout_sessions/" + url.PathEscape(id) + suffix
}

type merchantInput struct {
	MerchantURL string  `json:"merchant_url" description:"Base URL of the ACP merchant (e.g. https://merchant.example.com)"`
	Timeout     float64 `json:"timeout,omitempty" description:"Timeout in seconds."`
}

var listProducts = tool.New(tool.Spec{
	Name:  "acp_list_products",
	Title: "List Products",
	Description: "List available products from an ACP merchant. " +
		"Returns product IDs, names, descriptions, and prices in USDC.",
	Parallel: true,
}, func(ctx context.Context, in merchantInput) (tool.Result, error) {
	var products []map[string]any
	if err := request(ctx, http.MethodGet, in.MerchantURL, "/products", in.Timeout, nil, &products); err != nil {
		return tool.Result{}, err
	}
	if len(products) == 0 {
		return tool.Text("No products available."), nil
	}
	lines := []string{"Available products:"}
	for _, p := range products {
		lines = append(lines, fmt.Sprintf("- %s: %s ($%.2f USDC) - %s",
			text(p["id"]), text(p["name"]), usdc(p["price"]), text(p["description"])))
	}
	out := strings.Join(lines, "\n")
	if len(out) > maxResponseChars {
		out = tool.Truncate(out, maxResponseChars) + "\n... [response truncated]"
	}
	return tool.Text(out), nil
})

type createInput struct {
	MerchantURL string  `json:"merchant_url" description:"Base URL of the ACP merchant (e.g. https://merchant.example.com)"`
	Items       []any   `json:"items" description:"List of items to purchase. Each item: {\"product_id\": \"prod_001\", \"quantity\": 1}"`
	Timeout     float64 `json:"timeout,omitempty" description:"Timeout in seconds."`
}

var createCheckout = tool.New(tool.Spec{
	Name:  "acp_create_checkout",
	Title: "Create Checkout",
	Description: "Create a checkout session on an ACP merchant. " +
		"Returns a session ID, payment URL, and total amount in USDC. " +
		"After creating the session, use x402_pay to pay the payment_url, " +
		"then call acp_complete_checkout with the tx_hash from the payment.",
}, func(ctx context.Context, in createInput) (tool.Result, error) {
	if in.Items == nil {
		return tool.Result{}, errors.New("validation error: items is required")
	}
	for _, it := range in.Items {
		if _, ok := it.(map[string]any); !ok {
			return tool.Result{}, errors.New("validation error: each item must be an object")
		}
	}
	var data map[string]any
	err := request(ctx, http.MethodPost, in.MerchantURL, "/checkout_sessions", in.Timeout, map[string]any{"items": in.Items}, &data)
	if err != nil {
		return tool.Result{}, err
	}
	f, err := fields(data, "id", "total_amount", "payment_url")
	if err != nil {
		return tool.Result{}, err
	}
	id, total, paymentURL := f[0], f[1], f[2]
	// The total becomes the payment cap: it must be whole base units.
	if _, err := strconv.ParseUint(total, 10, 64); err != nil {
		return tool.Result{}, fmt.Errorf("merchant returned an invalid total_amount %q", total)
	}
	return tool.Text(fmt.Sprintf("Checkout session created.\n"+
		"Session ID: %s\n"+
		"Total: $%.6f USDC (%s base units)\n"+
		"Payment URL: %s\n\n"+
		"Next step: Call x402_pay with method=POST, url=%s, max_value=%s\n"+
		"Then call acp_complete_checkout with the tx_hash from the payment result.",
		id, usdc(data["total_amount"]), total, paymentURL, paymentURL, total)), nil
})

type sessionInput struct {
	MerchantURL string  `json:"merchant_url" description:"Base URL of the ACP merchant (e.g. https://merchant.example.com)"`
	SessionID   string  `json:"session_id" description:"Checkout session ID."`
	Timeout     float64 `json:"timeout,omitempty" description:"Timeout in seconds."`
}

var getCheckout = tool.New(tool.Spec{
	Name:  "acp_get_checkout",
	Title: "Get Checkout Status",
	Description: "Get the current status of an ACP checkout session. " +
		"Returns session details including status, items, total, and tx_hash.",
	Parallel: true,
}, func(ctx context.Context, in sessionInput) (tool.Result, error) {
	var data map[string]any
	if err := request(ctx, http.MethodGet, in.MerchantURL, sessionPath(in.SessionID, ""), in.Timeout, nil, &data); err != nil {
		return tool.Result{}, err
	}
	f, err := fields(data, "id", "status")
	if err != nil {
		return tool.Result{}, err
	}
	lines := []string{
		"Session: " + f[0],
		"Status: " + f[1],
		fmt.Sprintf("Total: $%.6f USDC (%s base units)", usdc(data["total_amount"]), fieldOr(data, "total_amount", "0")),
	}
	if tx := data["tx_hash"]; tx != nil && tx != "" {
		lines = append(lines, "TxHash: "+text(tx))
	}
	if items, _ := data["items"].([]any); len(items) > 0 {
		lines = append(lines, fmt.Sprintf("Items: %d", len(items)))
		for _, it := range items {
			m, ok := it.(map[string]any)
			if !ok {
				continue
			}
			lines = append(lines, fmt.Sprintf("  - %s x%s", text(m["product_id"]), fieldOr(m, "quantity", "1")))
		}
	}
	return tool.Text(strings.Join(lines, "\n")), nil
})

type completeInput struct {
	MerchantURL string  `json:"merchant_url" description:"Base URL of the ACP merchant (e.g. https://merchant.example.com)"`
	SessionID   string  `json:"session_id" description:"Checkout session ID."`
	TxHash      string  `json:"tx_hash" description:"Transaction hash from the x402 payment as proof of payment."`
	Timeout     float64 `json:"timeout,omitempty" description:"Timeout in seconds."`
}

var completeCheckout = tool.New(tool.Spec{
	Name:  "acp_complete_checkout",
	Title: "Complete Checkout",
	Description: "Complete an ACP checkout session after payment. " +
		"Requires the session_id and tx_hash from a successful x402_pay call. " +
		"The session must be in 'paid' status.",
}, func(ctx context.Context, in completeInput) (tool.Result, error) {
	var data map[string]any
	err := request(ctx, http.MethodPost, in.MerchantURL, sessionPath(in.SessionID, "/complete"), in.Timeout,
		map[string]any{"tx_hash": in.TxHash}, &data)
	if err != nil {
		return tool.Result{}, err
	}
	f, err := fields(data, "id", "status")
	if err != nil {
		return tool.Result{}, err
	}
	return tool.Text(fmt.Sprintf("Order completed successfully!\n"+
		"Session: %s\n"+
		"Status: %s\n"+
		"Total: $%.6f USDC\n"+
		"TxHash: %s", f[0], f[1], usdc(data["total_amount"]), fieldOr(data, "tx_hash", in.TxHash))), nil
})

type cancelInput struct {
	MerchantURL string  `json:"merchant_url" description:"Base URL of the ACP merchant (e.g. https://merchant.example.com)"`
	SessionID   string  `json:"session_id" description:"Checkout session ID to cancel."`
	Timeout     float64 `json:"timeout,omitempty" description:"Timeout in seconds."`
}

var cancelCheckout = tool.New(tool.Spec{
	Name:  "acp_cancel_checkout",
	Title: "Cancel Checkout",
	Description: "Cancel an ACP checkout session. " +
		"Only works for sessions that have not yet been paid.",
}, func(ctx context.Context, in cancelInput) (tool.Result, error) {
	var data map[string]any
	if err := request(ctx, http.MethodPost, in.MerchantURL, sessionPath(in.SessionID, "/cancel"), in.Timeout, nil, &data); err != nil {
		return tool.Result{}, err
	}
	f, err := fields(data, "id", "status")
	if err != nil {
		return tool.Result{}, err
	}
	return tool.Text(fmt.Sprintf("Session %s cancelled. Status: %s", f[0], f[1])), nil
})
