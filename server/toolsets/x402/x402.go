// Package x402 makes HTTP requests to resources paid through the x402
// protocol (v2, with v1 sellers supported), paying from a team wallet, and
// keeps a record of the payments.
package x402

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/rs/xid"
	"go.uber.org/zap"

	"github.com/crestalnetwork/intentkit/server/tool"
	"github.com/crestalnetwork/intentkit/server/toolsets/internal/onchain"
)

//go:embed x402.webp
var icon []byte

func init() {
	tool.Register(&tool.Toolset{
		Name:        "x402",
		Title:       "x402",
		Description: "Interact with other IntentKit agents through the x402 payment protocol.",
		Tags:        []string{"Communication", "Infrastructure"},
		Wallet:      true,
		Icon:        "x402.webp",
		IconData:    icon,
		Tools:       []*tool.Tool{httpRequest, checkPrice, pay, getOrders},
	})
}

var checkPrice = tool.New(tool.Spec{
	Name:        "x402_check_price",
	Title:       "Check Price",
	Description: "Check the price of a 402-protected resource without paying. Returns payment requirements (amount, asset, network).",
	Parallel:    true,
}, func(ctx context.Context, a httpArgs) (tool.Result, error) {
	req, err := a.newRequest(ctx, nil)
	if err != nil {
		return tool.Result{}, err
	}
	c, err := guardedClient(tool.ScopeFrom(ctx).Env, a.timeout())
	if err != nil {
		return tool.Result{}, err
	}
	resp, err := c.Do(req)
	if err != nil {
		return tool.Result{}, a.requestError(err)
	}
	defer func() { _ = resp.Body.Close() }()
	// A v1 challenge is the JSON body; otherwise only a preview is shown.
	limit := int64(maxContentLength + 1)
	if resp.StatusCode == http.StatusPaymentRequired {
		limit = maxBodyRead
	}
	body, err := readBody(resp, limit)
	if err != nil {
		return tool.Result{}, fmt.Errorf("read response from %s: %w", a.URL, err)
	}
	switch {
	case resp.StatusCode == http.StatusPaymentRequired:
		info, err := parsePaymentRequired(resp.Header, body)
		if err != nil {
			return tool.Result{}, err
		}
		return tool.Text(formatPrice(info)), nil
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		return tool.Text("No payment required for this resource. It is freely accessible."), nil
	}
	return tool.Result{}, fmt.Errorf("unexpected response: HTTP %d - %s", resp.StatusCode, truncate(body))
})

type httpRequestInput struct {
	WalletAddress  string                `json:"wallet_address" description:"Address of the team wallet to use. Must be one of the wallet addresses listed in your system prompt."`
	Method         string                `json:"method" description:"HTTP method (GET or POST)."`
	URL            string                `json:"url" description:"Absolute URL (must include scheme and host)."`
	Headers        map[string]string     `json:"headers,omitempty" description:"Optional request headers."`
	Params         map[string]queryValue `json:"params,omitempty" description:"Optional query parameters."`
	Data           any                   `json:"data,omitempty" description:"Optional body (dict as JSON, str as raw). POST only."`
	Timeout        float64               `json:"timeout,omitempty" description:"Timeout in seconds."`
	IdempotencyKey string                `json:"idempotency_key,omitempty" description:"Optional key to prevent duplicate payments. Auto-generated if omitted."`
}

var httpRequest = tool.New(tool.Spec{
	Name:        "x402_http_request",
	Title:       "HTTP Request",
	Description: "Send a paid HTTP request using the x402 protocol. Returns response status and body.",
	TeamOnly:    true,
}, func(ctx context.Context, in httpRequestInput) (tool.Result, error) {
	a := httpArgs{Method: in.Method, URL: in.URL, Headers: in.Headers, Params: in.Params, Data: in.Data, Timeout: in.Timeout}
	// No max_value: payments through this tool are uncapped by design.
	return paidRequest(ctx, &payment{toolName: "x402_http_request", args: a}, in.WalletAddress, in.IdempotencyKey)
})

type payInput struct {
	WalletAddress  string                `json:"wallet_address" description:"Address of the team wallet to use. Must be one of the wallet addresses listed in your system prompt."`
	Method         string                `json:"method" description:"HTTP method (GET or POST)."`
	URL            string                `json:"url" description:"Absolute URL (must include scheme and host)."`
	MaxValue       int64                 `json:"max_value" description:"Max payment in base units (e.g. 1000000 = 1 USDC). Fails if cost exceeds this."`
	Headers        map[string]string     `json:"headers,omitempty" description:"Optional request headers."`
	Params         map[string]queryValue `json:"params,omitempty" description:"Optional query parameters."`
	Data           any                   `json:"data,omitempty" description:"Optional body (dict as JSON, str as raw). POST only."`
	Timeout        float64               `json:"timeout,omitempty" description:"Timeout in seconds."`
	IdempotencyKey string                `json:"idempotency_key,omitempty" description:"Optional key to prevent duplicate payments. Auto-generated if omitted."`
}

var pay = tool.New(tool.Spec{
	Name:        "x402_pay",
	Title:       "Pay Request",
	Description: "Send a paid x402 HTTP request with a max payment limit (max_value in base units, e.g. 1000000 = 1 USDC). Use x402_check_price first to preview costs.",
	TeamOnly:    true,
}, func(ctx context.Context, in payInput) (tool.Result, error) {
	if in.MaxValue <= 0 {
		return tool.Result{}, errors.New("max_value must be a positive integer")
	}
	a := httpArgs{Method: in.Method, URL: in.URL, Headers: in.Headers, Params: in.Params, Data: in.Data, Timeout: in.Timeout}
	return paidRequest(ctx, &payment{toolName: "x402_pay", args: a, maxValue: &in.MaxValue}, in.WalletAddress, in.IdempotencyKey)
})

// paidRequest sends p's request, paying a 402 challenge from the wallet,
// records the payment and renders the response.
func paidRequest(ctx context.Context, p *payment, walletAddress, idempotencyKey string) (tool.Result, error) {
	if idempotencyKey == "" {
		idempotencyKey = xid.New().String()
	}
	req, err := p.args.newRequest(ctx, map[string]string{"Idempotency-Key": idempotencyKey})
	if err != nil {
		return tool.Result{}, err
	}
	env := tool.ScopeFrom(ctx).Env
	base, err := guardedClient(env, p.args.timeout())
	if err != nil {
		return tool.Result{}, err
	}
	if p.w, err = onchain.Wallet(ctx, walletAddress); err != nil {
		return tool.Result{}, err
	}
	p.log = logger(env)
	resp, err := p.client(base).Do(req)
	if err != nil {
		return tool.Result{}, p.paymentError(err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := readBody(resp, maxContentLength+1)
	if err != nil {
		return tool.Result{}, fmt.Errorf("read response from %s: %w", p.args.URL, err)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return tool.Result{}, fmt.Errorf("HTTP %d - %s", resp.StatusCode, truncate(body))
	}
	settled := paymentResponse(resp.Header)
	p.recordOrder(ctx, resp, settled)
	return tool.Text(formatResponse(resp.StatusCode, settled, body)), nil
}

// guardedClient is the SSRF-guarded client with the timeout applied per
// round trip: a paid exchange also signs and may prefund a Safe, which the
// request timeout does not cover.
func guardedClient(env *tool.Env, timeout time.Duration) (*http.Client, error) {
	g := env.Guarded
	if g == nil {
		return nil, errors.New("outbound HTTP is not configured")
	}
	rt := g.Transport
	if rt == nil {
		rt = http.DefaultTransport
	}
	return &http.Client{Transport: timeoutTransport{base: rt, timeout: timeout}, CheckRedirect: g.CheckRedirect, Jar: g.Jar}, nil
}

func logger(env *tool.Env) *zap.Logger {
	if env.Log == nil {
		return zap.NewNop()
	}
	return env.Log.Named("x402")
}

type getOrdersInput struct {
	Limit int `json:"limit,omitempty" description:"Max orders to retrieve (1-10)."`
}

var getOrders = tool.New(tool.Spec{
	Name:        "x402_get_orders",
	Title:       "Get Orders",
	Description: "Retrieve recent x402 payment orders for this agent, including URL, amount, and tx hash.",
	Parallel:    true,
}, func(ctx context.Context, in getOrdersInput) (tool.Result, error) {
	limit := in.Limit
	if limit == 0 {
		limit = 5
	}
	if limit < 1 || limit > 10 {
		return tool.Result{}, errors.New("limit must be between 1 and 10")
	}
	s := tool.ScopeFrom(ctx)
	if s.Env.DB == nil {
		return tool.Result{}, errors.New("x402 orders are not available")
	}
	rows, err := listOrders(ctx, s.Env.DB, s.Agent.ID, limit)
	if err != nil {
		return tool.Result{}, fmt.Errorf("failed to load x402 orders: %w", err)
	}
	return tool.Text(formatOrders(rows)), nil
})
