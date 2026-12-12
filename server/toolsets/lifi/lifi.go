// Package lifi quotes and executes cross-chain token transfers and
// same-chain swaps through the LiFi aggregator. Executions spend from a team
// wallet, on the network the wallet lives on.
package lifi

import (
	"cmp"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/common/math"
	"github.com/shopspring/decimal"

	"github.com/crestalnetwork/intentkit/server/tool"
	"github.com/crestalnetwork/intentkit/server/toolsets/internal/onchain"
	"github.com/crestalnetwork/intentkit/server/wallets"
)

//go:embed lifi.png
var icon []byte

// apiURL is the LiFi API root; a variable so tests can point it at a fake.
var apiURL = "https://li.quest/v1"

// A cross-chain transfer is polled every statusInterval, at most
// statusAttempts times (five minutes); variables so tests run fast.
var (
	statusInterval = 10 * time.Second
	statusAttempts = 30
)

const (
	defaultSlippage = 0.03
	quoteTimeout    = 30 * time.Second
	statusTimeout   = 10 * time.Second
	// dummyAddress stands in for the sender of a quote-only request.
	dummyAddress = "0x552008c0f6870c2f77e5cC1d2eb9bdff03e30Ea0"
)

func init() {
	tool.Register(&tool.Toolset{
		Name:        "lifi",
		Title:       "LiFi Token Transfer",
		Description: "Cross-chain token transfer and swap capabilities using the LiFi protocol",
		Tags:        []string{"DeFi"},
		Wallet:      true,
		Icon:        "lifi.png",
		IconData:    icon,
		Tools:       []*tool.Tool{tokenQuote, tokenExecute},
	})
}

type quoteInput struct {
	FromChain  string   `json:"from_chain" description:"Source chain (e.g. 'ETH', 'POL', 'ARB'). Chain ID or key."`
	ToChain    string   `json:"to_chain" description:"Destination chain (e.g. 'ETH', 'POL', 'ARB'). Chain ID or key."`
	FromToken  string   `json:"from_token" description:"Token to send (e.g. 'USDC', 'ETH'). Address or symbol."`
	ToToken    string   `json:"to_token" description:"Token to receive (e.g. 'USDC', 'ETH'). Address or symbol."`
	FromAmount string   `json:"from_amount" description:"Amount in smallest unit (e.g. '1000000' for 1 USDC)."`
	Slippage   *float64 `json:"slippage,omitempty" description:"Max slippage as decimal (e.g. 0.03 for 3%)."`
}

type executeInput struct {
	WalletAddress string   `json:"wallet_address" description:"Address of the team wallet to use. Must be one of the wallet addresses listed in your system prompt."`
	FromChain     string   `json:"from_chain" description:"Source chain (e.g. 'ETH', 'POL', 'ARB'). Chain ID or key."`
	ToChain       string   `json:"to_chain" description:"Destination chain (e.g. 'ETH', 'POL', 'ARB'). Chain ID or key."`
	FromToken     string   `json:"from_token" description:"Token to send (e.g. 'USDC', 'ETH'). Address or symbol."`
	ToToken       string   `json:"to_token" description:"Token to receive (e.g. 'USDC', 'ETH'). Address or symbol."`
	FromAmount    string   `json:"from_amount" description:"Amount in smallest unit (e.g. '1000000' for 1 USDC)."`
	Slippage      *float64 `json:"slippage,omitempty" description:"Max slippage as decimal (e.g. 0.03 for 3%)."`
}

func (in executeInput) quote() quoteInput {
	return quoteInput{FromChain: in.FromChain, ToChain: in.ToChain, FromToken: in.FromToken, ToToken: in.ToToken,
		FromAmount: in.FromAmount, Slippage: in.Slippage}
}

var tokenQuote = tool.New(tool.Spec{
	Name:  "lifi_token_quote",
	Title: "Token Quote",
	Description: "Get a quote for cross-chain token transfers or same-chain swaps via LiFi. " +
		"Returns rates, fees, and estimated time without executing.",
	Parallel: true,
}, func(ctx context.Context, in quoteInput) (tool.Result, error) {
	req, err := in.request()
	if err != nil {
		return tool.Result{}, err
	}
	q, err := fetchQuote(ctx, req, dummyAddress)
	if err != nil {
		return tool.Result{}, err
	}
	return tool.Text(formatQuote(q)), nil
})

var tokenExecute = tool.New(tool.Spec{
	Name:  "lifi_token_execute",
	Title: "Token Execute",
	Description: "Execute a cross-chain token transfer or same-chain swap via LiFi. " +
		"Use lifi_token_quote first to check rates.",
	TeamOnly: true,
}, func(ctx context.Context, in executeInput) (tool.Result, error) {
	req, err := in.quote().request()
	if err != nil {
		return tool.Result{}, err
	}
	w, err := onchain.Wallet(ctx, in.WalletAddress)
	if err != nil {
		return tool.Result{}, err
	}
	// The transaction is sent on the wallet's network, so the transfer must
	// start there.
	if n := w.Network(); req.fromChain != n.ChainID {
		return tool.Result{}, fmt.Errorf("wallet %s operates on %s (chain id %d); from_chain must be that network, got %q",
			w.Address().Hex(), n.Name, n.ChainID, in.FromChain)
	}
	q, err := fetchQuote(ctx, req, w.Address().Hex())
	if err != nil {
		return tool.Result{}, err
	}
	if q.TransactionRequest == nil {
		return tool.Result{}, errors.New("no transaction request found in the quote. Cannot execute transfer")
	}
	tx, err := q.TransactionRequest.txRequest(req.fromChain)
	if err != nil {
		return tool.Result{}, fmt.Errorf("failed to execute transaction: %w", err)
	}
	if err := approve(ctx, w, q); err != nil {
		return tool.Result{}, fmt.Errorf("failed to approve token: %w", err)
	}
	h, err := onchain.Send(ctx, w, tx)
	if err != nil {
		return tool.Result{}, fmt.Errorf("failed to execute transaction: %w", err)
	}

	from, to, n := q.Action.FromToken, q.Action.ToToken, w.Network()
	result := fmt.Sprintf("Transaction successful!\nTransaction Hash: %s\nNetwork: %s\nExplorer: %s\nToken: %s → %s\nAmount: %s\n",
		h.Hex(), n.Name, n.TxURL(h),
		cmp.Or(from.Symbol, "Unknown"), cmp.Or(to.Symbol, "Unknown"), formatAmount(q.Action.FromAmount, from.decimals()))
	if req.fromChain == req.toChain {
		return tool.Text("**Token Swap Executed Successfully**\n\n" + result +
			"\n**Status:** Completed (same-chain swap)\n\n" + formatQuote(q) + "\n"), nil
	}
	status := waitForTransfer(ctx, h, req)
	return tool.Text("**Token Transfer Executed Successfully**\n\n" + result + "\n" + status + "\n\n" + formatQuote(q) + "\n"), nil
})

// quoteRequest is a validated quote request.
type quoteRequest struct {
	quoteInput
	fromChain, toChain int64
	// amount is in the token's smallest unit.
	amount   string
	slippage float64
}

// request validates the input like the Python tool (slippage, chains, then
// amount) and normalizes the amount to base units.
func (in quoteInput) request() (quoteRequest, error) {
	slippage := defaultSlippage
	if in.Slippage != nil {
		slippage = *in.Slippage
	}
	if slippage < 0.001 || slippage > 0.5 {
		return quoteRequest{}, errors.New("invalid slippage: must be between 0.001 (0.1%) and 0.5 (50%)")
	}
	from, err := chainID(in.FromChain)
	if err != nil {
		return quoteRequest{}, fmt.Errorf("invalid source chain: %w", err)
	}
	to, err := chainID(in.ToChain)
	if err != nil {
		return quoteRequest{}, fmt.Errorf("invalid destination chain: %w", err)
	}
	amount, err := baseUnits(in.FromAmount, in.FromToken)
	if err != nil {
		return quoteRequest{}, err
	}
	return quoteRequest{quoteInput: in, fromChain: from, toChain: to, amount: amount, slippage: slippage}, nil
}

// chainIDs maps chain names and keys to chain ids; numeric ids pass through.
var chainIDs = map[string]int64{
	"ethereum": 1, "eth": 1,
	"optimism": 10, "opt": 10,
	"binance": 56, "bsc": 56, "bnb": 56,
	"gnosis":  100,
	"polygon": 137, "pol": 137, "matic": 137,
	"fantom": 250, "ftm": 250,
	"base": 8453, "base-mainnet": 8453,
	"arbitrum": 42161, "arb": 42161,
	"avalanche": 43114, "avax": 43114,
	"linea":            59144,
	"zksync":           324,
	"polygon-zkevm":    1101,
	"scroll":           534352,
	"ethereum-sepolia": 11155111, "sepolia": 11155111,
	"base-sepolia":     84532,
	"arbitrum-sepolia": 421614,
	"optimism-sepolia": 11155420,
	"polygon-mumbai":   80001, "mumbai": 80001,
}

func chainID(chain string) (int64, error) {
	if id, err := strconv.ParseInt(chain, 10, 64); err == nil && id > 0 && strings.Trim(chain, "0123456789") == "" {
		return id, nil
	}
	if id, ok := chainIDs[strings.ToLower(chain)]; ok {
		return id, nil
	}
	return 0, fmt.Errorf("unsupported chain identifier: %s", chain)
}

// chainNames are display names of chain ids.
var chainNames = map[int64]string{
	1: "Ethereum", 10: "Optimism", 56: "BNB Chain", 100: "Gnosis Chain", 137: "Polygon", 250: "Fantom",
	8453: "Base", 42161: "Arbitrum One", 43114: "Avalanche", 59144: "Linea", 324: "zkSync Era",
	1101: "Polygon zkEVM", 534352: "Scroll",
	11155111: "Ethereum Sepolia", 84532: "Base Sepolia", 421614: "Arbitrum Sepolia",
	11155420: "Optimism Sepolia", 80001: "Polygon Mumbai", 5: "Ethereum Goerli", 420: "Optimism Goerli",
}

func chainName(id int64) string {
	if name, ok := chainNames[id]; ok {
		return name
	}
	return fmt.Sprintf("Chain %d", id)
}

// tokenDecimals are the decimals assumed when an amount with a fraction is
// given for a well-known symbol; anything else counts as 18.
var tokenDecimals = map[string]int32{
	"ETH": 18, "USDC": 6, "USDT": 6, "DAI": 18, "WETH": 18, "MATIC": 18, "BNB": 18, "AVAX": 18,
}

// baseUnits validates a positive amount. An integer is taken as already in
// base units; a decimal amount is scaled by the token's decimals and
// truncated.
func baseUnits(amount, token string) (string, error) {
	s := strings.TrimSpace(amount)
	d, err := decimal.NewFromString(s)
	if err != nil {
		return "", fmt.Errorf("invalid amount format: %s. Must be a numeric value", amount)
	}
	if d.Sign() <= 0 {
		return "", errors.New("amount must be greater than 0")
	}
	if strings.Trim(s, "0123456789") == "" {
		return d.String(), nil
	}
	dec, ok := tokenDecimals[strings.ToUpper(token)]
	if !ok {
		dec = 18
	}
	return d.Shift(dec).Truncate(0).String(), nil
}

// flex is a JSON scalar that may arrive as a string or a number.
type flex string

func (f *flex) UnmarshalJSON(b []byte) error {
	if len(b) > 0 && b[0] == '"' {
		var s string
		if err := json.Unmarshal(b, &s); err != nil {
			return err
		}
		*f = flex(s)
	} else if string(b) != "null" {
		*f = flex(b)
	}
	return nil
}

func (f flex) float() (float64, bool) {
	v, err := strconv.ParseFloat(string(f), 64)
	return v, err == nil
}

// bigInt parses a hex (0x) or decimal integer; empty is nil.
func (f flex) bigInt() (*big.Int, error) {
	s := strings.TrimSpace(string(f))
	if s == "" {
		return nil, nil
	}
	if v, ok := math.ParseBig256(s); ok {
		return v, nil
	}
	return nil, fmt.Errorf("invalid quantity %q", s)
}

type token struct {
	Address  string `json:"address"`
	Symbol   string `json:"symbol"`
	Decimals flex   `json:"decimals"`
}

// decimals defaults to 18 like the Python formatter.
func (t token) decimals() int32 {
	if d, err := strconv.ParseInt(string(t.Decimals), 10, 32); err == nil {
		return int32(d)
	}
	return 18
}

type cost struct {
	Name       string `json:"name"`
	Type       string `json:"type"`
	Amount     flex   `json:"amount"`
	AmountUSD  flex   `json:"amountUSD"`
	Percentage flex   `json:"percentage"`
	Token      token  `json:"token"`
}

type quote struct {
	Tool   string `json:"tool"`
	Action struct {
		FromChainID flex  `json:"fromChainId"`
		ToChainID   flex  `json:"toChainId"`
		FromToken   token `json:"fromToken"`
		ToToken     token `json:"toToken"`
		FromAmount  flex  `json:"fromAmount"`
	} `json:"action"`
	Estimate struct {
		ToAmount          flex   `json:"toAmount"`
		ToAmountMin       flex   `json:"toAmountMin"`
		FromAmountUSD     flex   `json:"fromAmountUSD"`
		ToAmountUSD       flex   `json:"toAmountUSD"`
		ExecutionDuration flex   `json:"executionDuration"`
		ApprovalAddress   string `json:"approvalAddress"`
		GasCosts          []cost `json:"gasCosts"`
	} `json:"estimate"`
	IncludedSteps []struct {
		Tool     string `json:"tool"`
		Type     string `json:"type"`
		Estimate struct {
			FeeCosts []cost `json:"feeCosts"`
		} `json:"estimate"`
	} `json:"includedSteps"`
	TransactionRequest *txRequest `json:"transactionRequest"`
}

type txRequest struct {
	To       string `json:"to"`
	Data     string `json:"data"`
	Value    flex   `json:"value"`
	GasLimit flex   `json:"gasLimit"`
	Gas      flex   `json:"gas"`
	ChainID  flex   `json:"chainId"`
}

// txRequest converts LiFi's transaction for the wallet; it must target the
// chain the wallet sends on. Fee fields are left to the wallet provider.
func (r *txRequest) txRequest(chain int64) (wallets.TxRequest, error) {
	if !common.IsHexAddress(r.To) {
		return wallets.TxRequest{}, errors.New("transaction request is missing destination address")
	}
	if id, err := r.ChainID.bigInt(); err != nil || (id != nil && id.Cmp(big.NewInt(chain)) != 0) {
		return wallets.TxRequest{}, fmt.Errorf("transaction request targets chain %s, not %d", r.ChainID, chain)
	}
	value, err := r.Value.bigInt()
	if err != nil {
		return wallets.TxRequest{}, err
	}
	var data []byte
	if r.Data != "" && r.Data != "0x" {
		if data, err = hexutil.Decode(r.Data); err != nil {
			return wallets.TxRequest{}, fmt.Errorf("invalid transaction data: %w", err)
		}
	}
	gas, err := cmp.Or(r.GasLimit, r.Gas).bigInt()
	if err != nil {
		return wallets.TxRequest{}, err
	}
	tx := wallets.TxRequest{To: common.HexToAddress(r.To), Value: value, Data: data}
	if gas != nil && gas.IsUint64() {
		tx.Gas = gas.Uint64()
	}
	return tx, nil
}

// fetchQuote requests a quote for req sent from fromAddress.
func fetchQuote(ctx context.Context, req quoteRequest, fromAddress string) (*quote, error) {
	query := url.Values{
		"fromChain":   {strconv.FormatInt(req.fromChain, 10)},
		"toChain":     {strconv.FormatInt(req.toChain, 10)},
		"fromToken":   {req.FromToken},
		"toToken":     {req.ToToken},
		"fromAmount":  {req.amount},
		"fromAddress": {fromAddress},
		"slippage":    {strconv.FormatFloat(req.slippage, 'f', -1, 64)},
	}
	body, err := tool.Do(ctx, tool.ScopeFrom(ctx).Env.HTTP, tool.Request{URL: apiURL + "/quote", Query: query, Timeout: quoteTimeout})
	var he *tool.HTTPError
	switch {
	case err == nil:
	case errors.As(err, &he):
		switch he.Status {
		case http.StatusBadRequest:
			var e struct {
				Message string `json:"message"`
			}
			_ = json.Unmarshal([]byte(he.Body), &e)
			return nil, fmt.Errorf("invalid request: %s", cmp.Or(e.Message, he.Body))
		case http.StatusNotFound:
			return nil, fmt.Errorf("no route found for transfer from %s on %s to %s on %s. Try different tokens or chains",
				req.FromToken, req.FromChain, req.ToToken, req.ToChain)
		}
		return nil, fmt.Errorf("LiFi API error (%d): %s", he.Status, he.Body)
	case errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil:
		return nil, errors.New("request timed out. The LiFi service might be temporarily unavailable. Please try again")
	default:
		return nil, fmt.Errorf("error making API request: %w", err)
	}
	var q quote
	if err := json.Unmarshal(body, &q); err != nil {
		return nil, errors.New("invalid response from LiFi API. Please try again")
	}
	return &q, nil
}

// nativeTokens are the addresses LiFi uses for a chain's gas token.
var nativeTokens = map[string]bool{
	"": true, "0x0": true,
	"0x0000000000000000000000000000000000000000": true,
	"0xeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee": true,
}

// approve lets the quote's approval address spend the sent ERC-20 amount
// when the current allowance is lower, waiting for the approval to be mined.
func approve(ctx context.Context, w wallets.Wallet, q *quote) error {
	tokenAddr, spender := q.Action.FromToken.Address, q.Estimate.ApprovalAddress
	if nativeTokens[strings.ToLower(tokenAddr)] || spender == "" {
		return nil
	}
	if !common.IsHexAddress(tokenAddr) || !common.IsHexAddress(spender) {
		return fmt.Errorf("invalid token %q or approval address %q in the quote", tokenAddr, spender)
	}
	amount, err := q.Action.FromAmount.bigInt()
	if err != nil || amount == nil {
		return fmt.Errorf("invalid amount %q in the quote", q.Action.FromAmount)
	}
	_, err = wallets.EnsureAllowance(ctx, w, common.HexToAddress(tokenAddr), common.HexToAddress(spender), amount)
	return err
}

// waitForTransfer polls LiFi until a cross-chain transfer settles and
// returns its status line. Failed polls are retried.
func waitForTransfer(ctx context.Context, h common.Hash, req quoteRequest) string {
	query := url.Values{
		"txHash":    {h.Hex()},
		"fromChain": {strconv.FormatInt(req.fromChain, 10)},
		"toChain":   {strconv.FormatInt(req.toChain, 10)},
	}
	client := tool.ScopeFrom(ctx).Env.HTTP
	for range statusAttempts {
		// A bridge transfer is never settled right after the source receipt.
		select {
		case <-ctx.Done():
			return "**Status:** Processing (monitoring stopped, but transfer may still complete)"
		case <-time.After(statusInterval):
		}
		var st struct {
			Status    string `json:"status"`
			Receiving struct {
				TxHash string `json:"txHash"`
			} `json:"receiving"`
		}
		body, err := tool.Do(ctx, client, tool.Request{URL: apiURL + "/status", Query: query, Timeout: statusTimeout})
		if err == nil && json.Unmarshal(body, &st) == nil {
			switch st.Status {
			case "DONE":
				if st.Receiving.TxHash != "" {
					return fmt.Sprintf("**Status:** Complete (destination tx: %s)", st.Receiving.TxHash)
				}
				return "**Status:** Complete"
			case "FAILED":
				return "**Status:** Failed"
			case "PENDING", "NOT_FOUND", "":
			default:
				return "**Status:** " + st.Status
			}
		}
	}
	return "**Status:** Processing (monitoring timed out, but transfer may still complete)"
}
