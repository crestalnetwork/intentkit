package polymarket

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/common/math"
	"github.com/ethereum/go-ethereum/signer/core/apitypes"
	"github.com/shopspring/decimal"
	"go.uber.org/zap"

	"github.com/crestalnetwork/intentkit/server/models"
	"github.com/crestalnetwork/intentkit/server/secret"
	"github.com/crestalnetwork/intentkit/server/tool"
	"github.com/crestalnetwork/intentkit/server/toolsets/internal/onchain"
	"github.com/crestalnetwork/intentkit/server/wallets"
)

// Polymarket trades on Polygon mainnet.
const polygonChainID = 137

// CTF exchanges that verify orders: the standard one and the one of
// negative-risk (multi-outcome) markets.
var (
	exchange        = common.HexToAddress("0x4bFb41d5B3570DeFd03C39a9A4D8dE6Bd8B8982E")
	negRiskExchange = common.HexToAddress("0xC5d563A36AE78145C45a50134d48A1215220f80a")
)

// Order signature types: a plain EOA, or the owner of a Gnosis Safe that
// holds the funds.
const (
	sigEOA        = 0
	sigGnosisSafe = 2
)

const clobAuthMessage = "This message attests that I control the given wallet"

// clobAuthTypedData is the L1 message proving control of signer.
func clobAuthTypedData(signer common.Address, timestamp string) apitypes.TypedData {
	return apitypes.TypedData{
		Types: apitypes.Types{"ClobAuth": {{Name: "address", Type: "address"}, {Name: "timestamp", Type: "string"},
			{Name: "nonce", Type: "uint256"}, {Name: "message", Type: "string"}}},
		PrimaryType: "ClobAuth",
		Domain:      apitypes.TypedDataDomain{Name: "ClobAuthDomain", Version: "1", ChainId: math.NewHexOrDecimal256(polygonChainID)},
		Message: apitypes.TypedDataMessage{"address": signer.Hex(), "timestamp": timestamp, "nonce": "0",
			"message": clobAuthMessage},
	}
}

// apiCreds are CLOB API credentials, stored as the Python service stores
// them (agent tool data "polymarket", key "api_creds:<wallet>") but with
// the credential fields sealed. They are a cache of what deriveCreds
// returns: stored ones that do not open are derived again.
type apiCreds struct {
	APIKey        string `json:"api_key"`
	APISecret     string `json:"api_secret"`
	APIPassphrase string `json:"api_passphrase"`
	// WalletAddress is the signer the credentials were derived for.
	WalletAddress string `json:"wallet_address"`
}

// validFor reports complete credentials derived for signer; others (e.g.
// from before the wallet's signer changed) are derived again.
func (c apiCreds) validFor(signer common.Address) bool {
	return c.APIKey != "" && c.APISecret != "" && c.APIPassphrase != "" && strings.EqualFold(c.WalletAddress, signer.Hex())
}

// credsStore names the agent tool data of the credentials.
const credsStore = "polymarket"

// fields returns the credential fields.
func (c *apiCreds) fields() []*string { return []*string{&c.APIKey, &c.APISecret, &c.APIPassphrase} }

// sealed returns c with its credentials sealed for storage.
func (c apiCreds) sealed() apiCreds {
	for _, f := range c.fields() {
		*f = secret.Seal(*f)
	}
	return c
}

// open opens stored credentials in place. stale reports credentials to
// store again: plaintext, or sealed under a retired key.
func (c *apiCreds) open() (stale bool, err error) {
	for _, f := range c.fields() {
		stale = stale || secret.Stale(*f)
		if *f, err = secret.Open(*f); err != nil {
			return false, err
		}
	}
	return stale, nil
}

// credentials returns the wallet's CLOB credentials for the calling agent:
// stored ones, or ones derived with an L1 signature and then stored.
// Callers hold the wallet from onchain.Wallet, so the signing rule applies
// to stored credentials too.
func credentials(ctx context.Context, w wallets.Wallet) (apiCreds, error) {
	s := tool.ScopeFrom(ctx)
	key := "api_creds:" + strings.ToLower(w.Address().Hex())
	signer := w.SignerAddress()
	store := func(c apiCreds) {
		if err := models.SaveAgentToolData(ctx, s.Env.DB, s.Agent.ID, credsStore, key, c.sealed()); err != nil && s.Env.Log != nil {
			s.Env.Log.Warn("store Polymarket API credentials", zap.Error(err))
		}
	}
	if s.Env.DB != nil {
		var c apiCreds
		found, err := models.GetAgentToolData(ctx, s.Env.DB, s.Agent.ID, credsStore, key, &c)
		if err == nil && found {
			if stale, err := c.open(); err == nil && c.validFor(signer) {
				if stale {
					store(c)
				}
				return c, nil
			}
		}
	}
	c, err := deriveCreds(ctx, w)
	if err != nil {
		return apiCreds{}, err
	}
	if s.Env.DB != nil {
		store(c)
	}
	return c, nil
}

// session returns the CLOB credentials of one of the team's wallets.
func session(ctx context.Context, walletAddress string) (apiCreds, error) {
	w, err := onchain.Wallet(ctx, walletAddress)
	if err != nil {
		return apiCreds{}, err
	}
	return credentials(ctx, w)
}

// deriveCreds creates the signer's API key, or derives the existing one,
// authenticated by a ClobAuth signature (L1).
func deriveCreds(ctx context.Context, w wallets.Wallet) (apiCreds, error) {
	signer := w.SignerAddress()
	ts := strconv.FormatInt(time.Now().Unix(), 10)
	sig, err := w.SignTypedData(ctx, clobAuthTypedData(signer, ts))
	if err != nil {
		return apiCreds{}, fmt.Errorf("sign Polymarket auth message: %w", err)
	}
	headers := map[string]string{"POLY_ADDRESS": signer.Hex(), "POLY_SIGNATURE": hexutil.Encode(sig),
		"POLY_TIMESTAMP": ts, "POLY_NONCE": "0"}
	var resp struct {
		APIKey     string `json:"apiKey"`
		Secret     string `json:"secret"`
		Passphrase string `json:"passphrase"`
	}
	// Creating fails when the key exists; it is derived then.
	err = request(ctx, tool.Request{Method: http.MethodPost, URL: clobURL + "/auth/api-key", Headers: headers}, &resp)
	if err != nil || resp.APIKey == "" {
		if err := request(ctx, tool.Request{URL: clobURL + "/auth/derive-api-key", Headers: headers}, &resp); err != nil {
			return apiCreds{}, fmt.Errorf("derive Polymarket API key: %w", err)
		}
	}
	if resp.APIKey == "" || resp.Secret == "" || resp.Passphrase == "" {
		return apiCreds{}, errors.New("polymarket returned incomplete API credentials")
	}
	return apiCreds{APIKey: resp.APIKey, APISecret: resp.Secret, APIPassphrase: resp.Passphrase, WalletAddress: signer.Hex()}, nil
}

// hmacSignature is the L2 signature of a request: base64url HMAC-SHA256,
// keyed by the base64 secret, over timestamp + method + path + body.
func hmacSignature(secret, timestamp, method, path, body string) (string, error) {
	var key []byte
	var err error
	for _, enc := range []*base64.Encoding{base64.URLEncoding, base64.RawURLEncoding, base64.StdEncoding} {
		if key, err = enc.DecodeString(secret); err == nil {
			break
		}
	}
	if err != nil {
		return "", errors.New("invalid Polymarket API secret")
	}
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(timestamp + method + path + strings.ReplaceAll(body, "'", `"`)))
	return base64.URLEncoding.EncodeToString(mac.Sum(nil)), nil
}

// clob sends an L2-authenticated CLOB request. Like the reference client,
// the signature covers the path without its query.
func clob(ctx context.Context, c apiCreds, method, path string, query url.Values, body, out any) error {
	var raw []byte
	if body != nil {
		var err error
		if raw, err = json.Marshal(body); err != nil {
			return err
		}
	}
	ts := strconv.FormatInt(time.Now().Unix(), 10)
	sig, err := hmacSignature(c.APISecret, ts, method, path, string(raw))
	if err != nil {
		return err
	}
	req := tool.Request{Method: method, URL: clobURL + path, Query: query, Headers: map[string]string{
		"POLY_ADDRESS": c.WalletAddress, "POLY_SIGNATURE": sig, "POLY_TIMESTAMP": ts,
		"POLY_API_KEY": c.APIKey, "POLY_PASSPHRASE": c.APIPassphrase,
	}}
	if raw != nil {
		// The exact bytes signed are sent.
		req.Body = json.RawMessage(raw)
	}
	return request(ctx, req, out)
}

// signedOrder is a CTF exchange order as the CLOB takes it.
type signedOrder struct {
	Salt          int64  `json:"salt"`
	Maker         string `json:"maker"`
	Signer        string `json:"signer"`
	Taker         string `json:"taker"`
	TokenID       string `json:"tokenId"`
	MakerAmount   string `json:"makerAmount"`
	TakerAmount   string `json:"takerAmount"`
	Expiration    string `json:"expiration"`
	Nonce         string `json:"nonce"`
	FeeRateBps    string `json:"feeRateBps"`
	Side          string `json:"side"`
	SignatureType int    `json:"signatureType"`
	Signature     string `json:"signature,omitempty"`
}

var orderType = apitypes.Types{"Order": {
	{Name: "salt", Type: "uint256"}, {Name: "maker", Type: "address"}, {Name: "signer", Type: "address"},
	{Name: "taker", Type: "address"}, {Name: "tokenId", Type: "uint256"}, {Name: "makerAmount", Type: "uint256"},
	{Name: "takerAmount", Type: "uint256"}, {Name: "expiration", Type: "uint256"}, {Name: "nonce", Type: "uint256"},
	{Name: "feeRateBps", Type: "uint256"}, {Name: "side", Type: "uint8"}, {Name: "signatureType", Type: "uint8"},
}}

// typedData is the EIP-712 message of the order for an exchange.
func (o signedOrder) typedData(verifier common.Address) apitypes.TypedData {
	side := "0"
	if o.Side == "SELL" {
		side = "1"
	}
	return apitypes.TypedData{
		Types:       orderType,
		PrimaryType: "Order",
		Domain: apitypes.TypedDataDomain{Name: "Polymarket CTF Exchange", Version: "1",
			ChainId: math.NewHexOrDecimal256(polygonChainID), VerifyingContract: verifier.Hex()},
		Message: apitypes.TypedDataMessage{
			"salt": strconv.FormatInt(o.Salt, 10), "maker": o.Maker, "signer": o.Signer, "taker": o.Taker,
			"tokenId": o.TokenID, "makerAmount": o.MakerAmount, "takerAmount": o.TakerAmount,
			"expiration": o.Expiration, "nonce": o.Nonce, "feeRateBps": o.FeeRateBps,
			"side": side, "signatureType": strconv.Itoa(o.SignatureType),
		},
	}
}

// priceDecimals are the price decimals of each tick size.
var priceDecimals = map[string]int32{"0.1": 1, "0.01": 2, "0.001": 3, "0.0001": 4}

// orderAmounts returns the maker and taker amounts (6 decimals) of a limit
// order, rounded like Polymarket's reference client: price to the tick,
// size down to 0.01 shares. A buyer gives USDC for shares, a seller the
// reverse.
func orderAmounts(buy bool, price, size decimal.Decimal, tick string) (maker, taker *big.Int, err error) {
	pd, ok := priceDecimals[tick]
	if !ok {
		tick, pd = "0.01", 2
	}
	t := decimal.RequireFromString(tick)
	p := price.Round(pd)
	if p.LessThan(t) || p.GreaterThan(decimal.NewFromInt(1).Sub(t)) {
		return nil, nil, fmt.Errorf("price must be between %s and %s for this market (tick size %s)", t, decimal.NewFromInt(1).Sub(t), tick)
	}
	shares := size.RoundDown(2)
	if !shares.IsPositive() {
		return nil, nil, errors.New("size must be at least 0.01 shares")
	}
	units := func(d decimal.Decimal) *big.Int { return d.Shift(6).Round(0).BigInt() }
	usdc := shares.Mul(p)
	if buy {
		return units(usdc), units(shares), nil
	}
	return units(shares), units(usdc), nil
}

// newOrder builds the unsigned GTC limit order of a wallet; side is BUY or
// SELL. Safe wallets trade from the Safe, signed by its owner.
func newOrder(maker, signer common.Address, tokenID *big.Int, side string, makerAmount, takerAmount *big.Int, feeBps, salt int64) signedOrder {
	sigType := sigEOA
	if maker != signer {
		sigType = sigGnosisSafe
	}
	return signedOrder{
		Salt: salt, Maker: maker.Hex(), Signer: signer.Hex(), Taker: common.Address{}.Hex(),
		TokenID: tokenID.String(), MakerAmount: makerAmount.String(), TakerAmount: takerAmount.String(),
		Expiration: "0", Nonce: "0", FeeRateBps: strconv.FormatInt(feeBps, 10), Side: side, SignatureType: sigType,
	}
}

// randomSalt returns a random salt below 2^53, which JSON numbers carry
// exactly in every client.
func randomSalt() (int64, error) {
	n, err := rand.Int(rand.Reader, big.NewInt(1<<53))
	if err != nil {
		return 0, err
	}
	return n.Int64(), nil
}

// marketParams are a token's tick size, fee rate and exchange.
type marketParams struct {
	tick    string
	feeBps  int64
	negRisk bool
}

// fetchMarketParams reads a token's trading parameters concurrently. A
// failed read keeps the default: tick 0.01, no fee, negRisk as given.
func fetchMarketParams(ctx context.Context, tokenID string, negRisk bool) marketParams {
	p := marketParams{tick: "0.01", negRisk: negRisk}
	var wg sync.WaitGroup
	wg.Go(func() {
		var r obj
		if get(ctx, clobURL+"/tick-size/"+tokenID, nil, &r) == nil {
			if s := str(r["minimum_tick_size"]); s != "" {
				p.tick = s
			}
		}
	})
	wg.Go(func() {
		var r obj
		if get(ctx, clobURL+"/fee-rate/"+tokenID, nil, &r) == nil {
			if n, err := strconv.ParseInt(str(pick(r, nil, "base_fee", "fee_rate_bps")), 10, 64); err == nil {
				p.feeBps = n
			}
		}
	})
	wg.Go(func() {
		var r obj
		if get(ctx, clobURL+"/neg-risk", url.Values{"token_id": {tokenID}}, &r) == nil {
			if v, ok := r["neg_risk"].(bool); ok {
				p.negRisk = v
			}
		}
	})
	wg.Wait()
	return p
}

type placeOrderInput struct {
	WalletAddress string  `json:"wallet_address" description:"Address of the team wallet to use. Must be one of the wallet addresses listed in your system prompt."`
	TokenID       string  `json:"token_id" description:"The token ID of the outcome to trade. Get token IDs from the get_market tool."`
	Side          string  `json:"side" description:"Order side: 'BUY' to buy outcome tokens, 'SELL' to sell" enum:"BUY,SELL"`
	Price         float64 `json:"price" description:"Price per share between 0 and 1 (exclusive). Represents the probability you're willing to pay/receive. E.g. 0.65 means 65 cents per share."`
	Size          float64 `json:"size" description:"Number of shares to buy or sell"`
	NegRisk       bool    `json:"neg_risk,omitempty" description:"Set to true for negative risk markets (multi-outcome events)"`
}

var placeOrder = newTool(tool.Spec{
	Name:  "polymarket_place_order",
	Title: "Place Order",
	Description: "Place a limit order to buy or sell Polymarket outcome tokens. " +
		"Specify the token_id, side (BUY/SELL), price (0-1), and size. " +
		"Price represents the probability - e.g. price=0.60 means you pay " +
		"$0.60 per share. If the outcome resolves YES, each share pays $1. " +
		"IMPORTANT: Ensure you have sufficient USDC balance on Polygon.",
	Price:    credits(100),
	TeamOnly: true,
}, 10, false, func(ctx context.Context, in placeOrderInput) (tool.Result, error) {
	side := strings.ToUpper(in.Side)
	buy := side == "BUY"
	if !buy && side != "SELL" {
		return tool.Result{}, errors.New("side must be BUY or SELL")
	}
	if in.Price <= 0 || in.Price >= 1 {
		return tool.Result{}, errors.New("price must be between 0 and 1 (exclusive)")
	}
	if in.Size <= 0 {
		return tool.Result{}, errors.New("size must be greater than 0")
	}
	tokenID, ok := new(big.Int).SetString(strings.TrimSpace(in.TokenID), 10)
	if !ok || tokenID.Sign() <= 0 {
		return tool.Result{}, fmt.Errorf("invalid token_id %q", in.TokenID)
	}
	w, err := onchain.Wallet(ctx, in.WalletAddress)
	if err != nil {
		return tool.Result{}, err
	}
	// The exchange, tick and fee come from the market; the fee rate is
	// part of the signed order and must match the market's.
	mp := fetchMarketParams(ctx, tokenID.String(), in.NegRisk)
	makerAmt, takerAmt, err := orderAmounts(buy, decimal.NewFromFloat(in.Price), decimal.NewFromFloat(in.Size), mp.tick)
	if err != nil {
		return tool.Result{}, err
	}
	c, err := credentials(ctx, w)
	if err != nil {
		return tool.Result{}, err
	}
	salt, err := randomSalt()
	if err != nil {
		return tool.Result{}, err
	}
	order := newOrder(w.Address(), w.SignerAddress(), tokenID, side, makerAmt, takerAmt, mp.feeBps, salt)
	verifier := exchange
	if mp.negRisk {
		verifier = negRiskExchange
	}
	sig, err := w.SignTypedData(ctx, order.typedData(verifier))
	if err != nil {
		return tool.Result{}, fmt.Errorf("sign order: %w", err)
	}
	order.Signature = hexutil.Encode(sig)
	var resp obj
	body := map[string]any{"order": order, "owner": c.APIKey, "orderType": "GTC"}
	if err := clob(ctx, c, http.MethodPost, "/order", nil, body, &resp); err != nil {
		return tool.Result{}, err
	}
	if msg := str(resp["errorMsg"]); msg != "" || resp["success"] == false {
		return tool.Result{}, fmt.Errorf("order rejected: %s", msg)
	}
	return tool.JSON(map[string]any{
		"success": true, "order_id": pick(resp, "", "orderID", "id"), "status": pick(resp, "", "status"),
		"side": side, "price": in.Price, "size": in.Size, "token_id": in.TokenID,
	})
})

var cancelOrder = newTool(tool.Spec{
	Name:  "polymarket_cancel_order",
	Title: "Cancel Order",
	Description: "Cancel orders on Polymarket. Either provide an order_id to cancel " +
		"a specific order, or set cancel_all=true to cancel all open orders.",
	Price:    credits(10),
	TeamOnly: true,
}, 20, false, func(ctx context.Context, in struct {
	WalletAddress string `json:"wallet_address" description:"Address of the team wallet to use. Must be one of the wallet addresses listed in your system prompt."`
	OrderID       string `json:"order_id,omitempty" description:"ID of a specific order to cancel. Leave empty to cancel all."`
	CancelAll     bool   `json:"cancel_all,omitempty" description:"Set to true to cancel all open orders"`
}) (tool.Result, error) {
	if in.OrderID == "" && !in.CancelAll {
		return tool.Result{}, errors.New("provide either an order_id or set cancel_all=true")
	}
	c, err := session(ctx, in.WalletAddress)
	if err != nil {
		return tool.Result{}, err
	}
	var details obj
	if in.CancelAll {
		if err := clob(ctx, c, http.MethodDelete, "/cancel-all", nil, nil, &details); err != nil {
			return tool.Result{}, err
		}
		return tool.JSON(map[string]any{"success": true, "action": "cancel_all",
			"message": "All open orders have been canceled", "details": details})
	}
	if err := clob(ctx, c, http.MethodDelete, "/order", nil, map[string]string{"orderID": in.OrderID}, &details); err != nil {
		return tool.Result{}, err
	}
	if reasons, _ := details["not_canceled"].(obj); reasons[in.OrderID] != nil {
		return tool.Result{}, fmt.Errorf("order %s was not canceled: %v", in.OrderID, reasons[in.OrderID])
	}
	return tool.JSON(map[string]any{"success": true, "action": "cancel_single", "order_id": in.OrderID, "details": details})
})

var getOrders = newTool(tool.Spec{
	Name:  "polymarket_get_orders",
	Title: "Get Orders",
	Description: "Get open orders on Polymarket. " +
		"Optionally filter by market condition_id. " +
		"Shows order details including side, price, size, and status.",
	Price:    credits(5),
	TeamOnly: true,
	Parallel: true,
}, 30, false, func(ctx context.Context, in struct {
	WalletAddress string `json:"wallet_address" description:"Address of the team wallet to use. Must be one of the wallet addresses listed in your system prompt."`
	Market        string `json:"market,omitempty" description:"Filter by market condition_id. Leave empty for all markets."`
}) (tool.Result, error) {
	resp, err := authGet(ctx, in.WalletAddress, "/data/orders", in.Market)
	if err != nil {
		return tool.Result{}, err
	}
	orders := list(resp, "data", "orders")
	out := make([]map[string]any, len(orders))
	for i, o := range orders {
		out[i] = map[string]any{
			"order_id":       pick(o, "", "id", "orderID"),
			"market":         pick(o, "", "market"),
			"token_id":       pick(o, "", "asset_id", "tokenId"),
			"side":           pick(o, "", "side"),
			"price":          pick(o, "", "price"),
			"original_size":  pick(o, "", "original_size", "size"),
			"remaining_size": remaining(o),
			"status":         pick(o, "", "status"),
			"created_at":     pick(o, "", "created_at", "createdAt"),
			"order_type":     pick(o, "", "order_type", "type", "orderType"),
		}
	}
	return tool.JSON(map[string]any{"orders": out, "count": len(out)})
})

// remaining is an order's unfilled size: original minus matched.
func remaining(o obj) any {
	orig, err1 := decimal.NewFromString(str(o["original_size"]))
	matched, err2 := decimal.NewFromString(str(o["size_matched"]))
	if err1 == nil && err2 == nil {
		return orig.Sub(matched).String()
	}
	return pick(o, "", "remainingSize")
}

var getTrades = newTool(tool.Spec{
	Name:  "polymarket_get_trades",
	Title: "Get Trades",
	Description: "Get trade history on Polymarket. " +
		"Shows executed trades with prices, sizes, and timestamps. " +
		"Optionally filter by market.",
	Price:    credits(5),
	TeamOnly: true,
	Parallel: true,
}, 30, false, func(ctx context.Context, in struct {
	WalletAddress string `json:"wallet_address" description:"Address of the team wallet to use. Must be one of the wallet addresses listed in your system prompt."`
	Market        string `json:"market,omitempty" description:"Filter by market condition_id. Leave empty for all."`
	Limit         int    `json:"limit,omitempty" description:"Maximum number of trades to return (1-100)"`
}) (tool.Result, error) {
	limit, err := checkRange("limit", in.Limit, 20, 1, 100)
	if err != nil {
		return tool.Result{}, err
	}
	resp, err := authGet(ctx, in.WalletAddress, "/data/trades", in.Market)
	if err != nil {
		return tool.Result{}, err
	}
	trades := list(resp, "data", "trades")
	trades = trades[:min(len(trades), limit)]
	out := make([]map[string]any, len(trades))
	for i, t := range trades {
		out[i] = map[string]any{
			"trade_id":  pick(t, "", "id"),
			"market":    pick(t, "", "market"),
			"token_id":  pick(t, "", "asset_id", "tokenId"),
			"side":      pick(t, "", "side"),
			"price":     pick(t, "", "price"),
			"size":      pick(t, "", "size"),
			"fee":       pick(t, "", "fee", "fee_rate_bps"),
			"timestamp": pick(t, "", "created_at", "timestamp", "match_time"),
			"status":    pick(t, "MATCHED", "status"),
			"order_id":  pick(t, "", "order_id", "orderId", "taker_order_id"),
		}
	}
	return tool.JSON(map[string]any{"trades": out, "count": len(out)})
})

// authGet reads an L2-authenticated CLOB listing, optionally of one market.
func authGet(ctx context.Context, walletAddress, path, market string) (any, error) {
	c, err := session(ctx, walletAddress)
	if err != nil {
		return nil, err
	}
	var query url.Values
	if market != "" {
		query = url.Values{"market": {market}}
	}
	var resp any
	if err := clob(ctx, c, http.MethodGet, path, query, nil, &resp); err != nil {
		return nil, err
	}
	return resp, nil
}
