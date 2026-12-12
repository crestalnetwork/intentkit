package enso

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/shopspring/decimal"
	"golang.org/x/sync/errgroup"

	"github.com/crestalnetwork/intentkit/server/tool"
	"github.com/crestalnetwork/intentkit/server/toolsets/internal/onchain"
	"github.com/crestalnetwork/intentkit/server/wallets"
)

// walletRef is a resolved team wallet; signer is set only for signing
// calls.
type walletRef struct {
	addr   common.Address
	net    *wallets.Network
	signer wallets.Wallet
}

// chain returns chainID, or the wallet's chain when it is zero. A signing
// call must stay on the wallet's chain: its transaction is sent there.
func (r walletRef) chain(chainID int64) (int64, error) {
	if chainID == 0 {
		return r.net.ChainID, nil
	}
	if r.signer != nil && chainID != r.net.ChainID {
		return 0, fmt.Errorf("chainId %d does not match the wallet's network %s (chain %d)", chainID, r.net.ID, r.net.ChainID)
	}
	return chainID, nil
}

// resolveWallet resolves one of the team's wallets: for signing when sign
// is set (guests and readonly wallets are refused), else for reading.
func resolveWallet(ctx context.Context, addr string, sign bool) (walletRef, error) {
	if sign {
		w, err := onchain.Wallet(ctx, addr)
		if err != nil {
			return walletRef{}, err
		}
		return walletRef{addr: w.Address(), net: w.Network(), signer: w}, nil
	}
	w, err := onchain.Lookup(ctx, addr)
	if err != nil {
		return walletRef{}, err
	}
	return walletRef{addr: w.Address, net: w.Network}, nil
}

// walletInput is a tool input naming a team wallet (wallet_address).
type walletInput interface {
	Wallet() string
}

// walletTool builds a tool that resolves its wallet (for signing when sign
// is set) before running.
func walletTool[In walletInput](spec tool.Spec, sign bool,
	run func(context.Context, walletRef, In) (tool.Result, error)) *tool.Tool {
	spec.TeamOnly = sign
	spec.Parallel = !sign
	return tool.New(spec, func(ctx context.Context, in In) (tool.Result, error) {
		ref, err := resolveWallet(ctx, in.Wallet(), sign)
		if err != nil {
			return tool.Result{}, err
		}
		return run(ctx, ref, in)
	})
}

type balancesInput struct {
	WalletAddress string `json:"wallet_address" description:"Address of the team wallet to use. Must be one of the wallet addresses listed in your system prompt."`
	ChainID       int64  `json:"chainId,omitempty" description:"Chain ID"`
}

// walletBalance is a balance entry; values pass through as Enso sends them.
type walletBalance struct {
	Token    json.RawMessage `json:"token,omitempty"`
	Amount   json.RawMessage `json:"amount,omitempty"`
	Decimals json.RawMessage `json:"decimals,omitempty"`
	Price    json.RawMessage `json:"price,omitempty"`
}

// maxBalances and maxApprovals cap the entries returned to the model.
const (
	maxBalances  = 20
	maxApprovals = 50
)

var getWalletBalances = walletTool(tool.Spec{
	Name:        "enso_get_wallet_balances",
	Title:       "Get Wallet Balances",
	Description: "Get wallet token balances on a blockchain network.",
}, false, balances)

func (in balancesInput) Wallet() string { return in.WalletAddress }

func balances(ctx context.Context, ref walletRef, in balancesInput) (tool.Result, error) {
	chainID, err := ref.chain(in.ChainID)
	if err != nil {
		return tool.Result{}, err
	}
	q := url.Values{"chainId": {chainParam(chainID)}, "eoaAddress": {ref.addr.Hex()}, "useEoa": {"true"}}
	var items []walletBalance
	if err := get(ctx, "/api/v1/wallet/balances", q, &items); err != nil {
		return tool.Result{}, err
	}
	return tool.JSON(map[string]any{"res": items[:min(maxBalances, len(items))]})
}

type approvalsInput struct {
	WalletAddress   string `json:"wallet_address" description:"Address of the team wallet to use. Must be one of the wallet addresses listed in your system prompt."`
	ChainID         int64  `json:"chainId,omitempty" description:"Chain ID"`
	RoutingStrategy string `json:"routingStrategy,omitempty" description:"Routing strategy" enum:"ensowallet,router,delegate"`
}

type walletAllowance struct {
	Token     json.RawMessage `json:"token,omitempty"`
	Allowance json.RawMessage `json:"allowance,omitempty"`
	Spender   json.RawMessage `json:"spender,omitempty"`
}

var getWalletApprovals = walletTool(tool.Spec{
	Name:        "enso_get_wallet_approvals",
	Title:       "Get Wallet Approvals",
	Description: "Get wallet token spend approvals on a blockchain network.",
}, false, approvals)

func (in approvalsInput) Wallet() string { return in.WalletAddress }

func approvals(ctx context.Context, ref walletRef, in approvalsInput) (tool.Result, error) {
	if err := checkRoutingStrategy(in.RoutingStrategy); err != nil {
		return tool.Result{}, err
	}
	chainID, err := ref.chain(in.ChainID)
	if err != nil {
		return tool.Result{}, err
	}
	q := url.Values{"chainId": {chainParam(chainID)}, "fromAddress": {ref.addr.Hex()}}
	if in.RoutingStrategy != "" {
		q.Set("routingStrategy", in.RoutingStrategy)
	}
	var items []walletAllowance
	if err := get(ctx, "/api/v1/wallet/approvals", q, &items); err != nil {
		return tool.Result{}, err
	}
	return tool.JSON(map[string]any{"res": items[:min(maxApprovals, len(items))]})
}

type approveInput struct {
	WalletAddress   string    `json:"wallet_address" description:"Address of the team wallet to use. Must be one of the wallet addresses listed in your system prompt."`
	TokenAddress    string    `json:"tokenAddress" description:"ERC20 token address"`
	Amount          weiAmount `json:"amount" description:"Amount to approve in wei"`
	ChainID         int64     `json:"chainId,omitempty" description:"Chain ID"`
	RoutingStrategy string    `json:"routingStrategy,omitempty" description:"Routing strategy" enum:"ensowallet,router,delegate"`
}

var walletApprove = walletTool(tool.Spec{
	Name:        "enso_wallet_approve",
	Title:       "Wallet Approve",
	Description: "Broadcast an ERC20 token spending approval transaction.",
}, true, approve)

func (in approveInput) Wallet() string { return in.WalletAddress }

func approve(ctx context.Context, ref walletRef, in approveInput) (tool.Result, error) {
	if in.Amount == "" {
		return tool.Result{}, errors.New("amount is required")
	}
	if err := checkRoutingStrategy(in.RoutingStrategy); err != nil {
		return tool.Result{}, err
	}
	chainID, err := ref.chain(in.ChainID)
	if err != nil {
		return tool.Result{}, err
	}
	token, err := address(in.TokenAddress)
	if err != nil {
		return tool.Result{}, err
	}
	amount := in.Amount.value()
	q := url.Values{
		"chainId":      {chainParam(chainID)},
		"fromAddress":  {ref.addr.Hex()},
		"tokenAddress": {token},
		"amount":       {amount.String()},
	}
	if in.RoutingStrategy != "" {
		q.Set("routingStrategy", in.RoutingStrategy)
	}
	var resp struct {
		Gas     json.RawMessage `json:"gas"`
		Spender string          `json:"spender"`
	}
	if err := get(ctx, "/api/v1/wallet/approve", q, &resp); err != nil {
		return tool.Result{}, err
	}
	// Only the spender is taken from the API: the approval itself is built
	// here, so a bad response cannot make the wallet sign something else.
	spender, err := wallets.ParseAddress(resp.Spender)
	if err != nil {
		return tool.Result{}, fmt.Errorf("enso API returned an invalid spender: %w", err)
	}
	h, err := onchain.Transact(ctx, ref.signer, common.HexToAddress(token), wallets.ERC20ABI, nil, "approve", spender, amount)
	if err != nil {
		return tool.Result{}, err
	}
	return tool.JSON(map[string]any{
		"gas": resp.Gas, "token": token, "amount": amount.String(), "spender": spender.Hex(), "txHash": h.Hex(),
	})
}

type routeInput struct {
	WalletAddress      string      `json:"wallet_address" description:"Address of the team wallet to use. Must be one of the wallet addresses listed in your system prompt."`
	BroadcastRequested bool        `json:"broadcast_requested,omitempty" description:"Whether to broadcast the transaction (default false)"`
	ChainID            int64       `json:"chainId,omitempty" description:"Chain ID (defaults to the wallet's network)"`
	AmountIn           []weiAmount `json:"amountIn" description:"Amount in wei (multiply value by token decimals)"`
	TokenIn            []string    `json:"tokenIn" description:"Token address to swap from (ETH: 0xeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee)"`
	TokenOut           []string    `json:"tokenOut" description:"Token address to swap to (ETH: 0xeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee)"`
}

// routeShortcut quotes without signing; only a requested broadcast needs
// the signing wallet, but the tool stays team-only because it can spend.
var routeShortcut = tool.New(tool.Spec{
	Name:        "enso_route_shortcut",
	Title:       "Route Shortcut",
	Description: "Find optimal swap/deposit route across DeFi protocols. Can broadcast if requested.",
	TeamOnly:    true,
}, func(ctx context.Context, in routeInput) (tool.Result, error) {
	ref, err := resolveWallet(ctx, in.WalletAddress, in.BroadcastRequested)
	if err != nil {
		return tool.Result{}, err
	}
	return route(ctx, ref, in)
})

// ensoTx is a transaction the API built.
type ensoTx struct {
	To    string          `json:"to"`
	Data  string          `json:"data"`
	Value json.RawMessage `json:"value"`
}

func (t *ensoTx) request() (wallets.TxRequest, error) {
	to, err := wallets.ParseAddress(t.To)
	if err != nil {
		return wallets.TxRequest{}, err
	}
	data, err := hexutil.Decode(cmp.Or(t.Data, "0x"))
	if err != nil {
		return wallets.TxRequest{}, fmt.Errorf("invalid transaction data: %w", err)
	}
	var value weiAmount
	if len(t.Value) > 0 && string(t.Value) != "null" {
		if err := json.Unmarshal(t.Value, &value); err != nil {
			return wallets.TxRequest{}, err
		}
	}
	return wallets.TxRequest{To: to, Data: data, Value: value.value()}, nil
}

type routeOutput struct {
	Network     string          `json:"network"`
	AmountOut   json.RawMessage `json:"amountOut,omitempty"`
	PriceImpact json.RawMessage `json:"priceImpact,omitempty"`
	TxHash      string          `json:"txHash,omitempty"`
}

func route(ctx context.Context, ref walletRef, in routeInput) (tool.Result, error) {
	if len(in.AmountIn) == 0 || len(in.TokenIn) == 0 || len(in.TokenOut) == 0 {
		return tool.Result{}, errors.New("amountIn, tokenIn and tokenOut must not be empty")
	}
	chainID, err := ref.chain(in.ChainID)
	if err != nil {
		return tool.Result{}, err
	}
	q := url.Values{"chainId": {chainParam(chainID)}, "fromAddress": {ref.addr.Hex()}}
	for _, a := range in.AmountIn {
		q.Add("amountIn", a.value().String())
	}
	for _, list := range []struct {
		key   string
		addrs []string
	}{{"tokenIn", in.TokenIn}, {"tokenOut", in.TokenOut}} {
		for _, s := range list.addrs {
			a, err := address(s)
			if err != nil {
				return tool.Result{}, err
			}
			q.Add(list.key, a)
		}
	}
	name, err := networkName(ctx, chainID)
	if err != nil {
		return tool.Result{}, err
	}
	if name == "" {
		return tool.Result{}, fmt.Errorf("network name not found for chainId: %d", chainID)
	}
	// The decimals only format the quote, so they are looked up alongside
	// it; a token Enso does not know still fails before any broadcast.
	var (
		decimals uint8
		resp     struct {
			AmountOut   json.RawMessage `json:"amountOut"`
			PriceImpact json.RawMessage `json:"priceImpact"`
			Tx          *ensoTx         `json:"tx"`
		}
	)
	g, gctx := errgroup.WithContext(ctx)
	g.Go(func() (err error) {
		decimals, err = decimalsOf(gctx, chainID, q["tokenOut"][0])
		return err
	})
	g.Go(func() error { return get(gctx, "/api/v1/shortcuts/route", q, &resp) })
	if err := g.Wait(); err != nil {
		return tool.Result{}, err
	}
	out := routeOutput{Network: name, AmountOut: scaleAmount(resp.AmountOut, decimals), PriceImpact: resp.PriceImpact}
	if in.BroadcastRequested {
		if resp.Tx == nil || resp.Tx.To == "" {
			return tool.Result{}, errors.New("enso API returned no transaction to broadcast")
		}
		req, err := resp.Tx.request()
		if err != nil {
			return tool.Result{}, err
		}
		h, err := onchain.Send(ctx, ref.signer, req)
		if err != nil {
			return tool.Result{}, err
		}
		out.TxHash = h.Hex()
	}
	return tool.JSON(out)
}

// scaleAmount renders a base-unit amount (a JSON string or number) in whole
// tokens; anything else passes through unchanged.
func scaleAmount(raw json.RawMessage, decimals uint8) json.RawMessage {
	s := strings.Trim(string(raw), `"`)
	d, err := decimal.NewFromString(s)
	if err != nil {
		return raw
	}
	b, _ := json.Marshal(d.Shift(-int32(decimals)).String())
	return b
}
