// Package enso finds swap and deposit routes across DeFi protocols with the
// Enso Finance API, reads its network, token, price, yield and wallet data,
// and broadcasts approvals and routes from a team wallet.
package enso

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/big"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/shopspring/decimal"

	"github.com/crestalnetwork/intentkit/server/models"
	"github.com/crestalnetwork/intentkit/server/tool"
	"github.com/crestalnetwork/intentkit/server/wallets"
)

//go:embed enso.jpg
var icon []byte

// baseURL is the Enso API root; a variable so tests can point it at a fake.
var baseURL = "https://api.enso.finance"

func init() {
	tool.Register(&tool.Toolset{
		Name:  "enso",
		Title: "Enso Finance",
		Description: "Integration with Enso Finance API providing DeFi trading and portfolio management " +
			"capabilities across multiple blockchain networks",
		Tags:      []string{"Analytics", "DeFi"},
		Wallet:    true,
		Icon:      "enso.jpg",
		IconData:  icon,
		Available: func(env *tool.Env) bool { return env.Config.Tools.Enso != "" },
		Tools: []*tool.Tool{
			getNetworks, getTokens, getPrices, getWalletApprovals, getWalletBalances,
			walletApprove, routeShortcut, getBestYield,
		},
	})
}

// defaultChainID is the chain of the platform's default network, used when
// a tool without a wallet gets no chain id.
var defaultChainID = func() int64 {
	n, err := wallets.LookupNetwork(models.DefaultNetworkID)
	if err != nil {
		panic(err)
	}
	return n.ChainID
}()

// ethAddress is Enso's placeholder for the native token.
const ethAddress = "0xeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"

// get calls an Enso API endpoint and decodes its JSON response.
func get(ctx context.Context, path string, q url.Values, out any) error {
	key := tool.ScopeFrom(ctx).Env.Config.Tools.Enso
	if key == "" {
		return errors.New("enso API token is not configured")
	}
	err := tool.DoJSON(ctx, tool.Request{
		URL:     baseURL + path,
		Query:   q,
		Headers: map[string]string{"Authorization": "Bearer " + key},
	}, out)
	if err != nil {
		return fmt.Errorf("error from Enso API: %w", err)
	}
	return nil
}

func chainParam(chainID int64) string { return strconv.FormatInt(chainID, 10) }

// address validates a token or wallet address for the API, which takes
// them lower-cased.
func address(s string) (string, error) {
	a, err := wallets.ParseAddress(s)
	if err != nil {
		return "", err
	}
	return strings.ToLower(a.Hex()), nil
}

// routingStrategies are the values the API accepts for routingStrategy.
var routingStrategies = []string{"ensowallet", "router", "delegate"}

func checkRoutingStrategy(s string) error {
	if s == "" || slices.Contains(routingStrategies, s) {
		return nil
	}
	return fmt.Errorf("routingStrategy must be one of %s", strings.Join(routingStrategies, ", "))
}

// weiAmount is an integer amount in base units. Its schema type is string
// so amounts beyond 2^63 survive; JSON numbers are accepted too.
type weiAmount string

func (a *weiAmount) UnmarshalJSON(b []byte) error {
	s := strings.TrimSpace(string(b))
	if strings.HasPrefix(s, `"`) {
		if err := json.Unmarshal(b, &s); err != nil {
			return err
		}
	}
	v, ok := parseInt(s)
	if !ok {
		return fmt.Errorf("invalid wei amount %s: use a non-negative integer", string(b))
	}
	*a = weiAmount(v.String())
	return nil
}

// value returns the amount; the zero value reads as 0.
func (a weiAmount) value() *big.Int {
	v, ok := new(big.Int).SetString(string(a), 10)
	if !ok {
		return new(big.Int)
	}
	return v
}

// parseInt reads a non-negative integer in decimal (exponents allowed) or
// 0x-prefixed hex.
func parseInt(s string) (*big.Int, bool) {
	s = strings.TrimSpace(s)
	if h, ok := strings.CutPrefix(strings.ToLower(s), "0x"); ok {
		return new(big.Int).SetString(h, 16)
	}
	d, err := decimal.NewFromString(s)
	if err != nil || d.IsNegative() || !d.IsInteger() {
		return nil, false
	}
	return d.BigInt(), true
}

// number is a JSON number that also accepts numeric strings; anything else
// reads as zero rather than failing the whole response.
type number float64

func (n *number) UnmarshalJSON(b []byte) error {
	f, err := strconv.ParseFloat(strings.Trim(string(b), `"`), 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
		f = 0 // JSON cannot carry NaN or Inf back to the model
	}
	*n = number(f)
	return nil
}

// network is an entry of Enso's network list.
type network struct {
	ID          int64  `json:"id"`
	Name        string `json:"name,omitempty"`
	IsConnected *bool  `json:"isConnected,omitempty"`
}

// networksTTL is how long the network list is served from memory; after a
// failed refresh the stale list is served for retryAfter before the next
// attempt.
const (
	networksTTL = time.Hour
	retryAfter  = time.Minute
)

// networkList caches Enso's network list for the process: it is the same
// for every agent and rarely changes.
var networkList struct {
	mu        sync.Mutex
	list      []network
	fetchedAt time.Time
}

// networks returns Enso's supported networks, serving a stale list when a
// refresh fails.
func networks(ctx context.Context) ([]network, error) {
	networkList.mu.Lock()
	defer networkList.mu.Unlock()
	if networkList.list != nil && time.Since(networkList.fetchedAt) < networksTTL {
		return networkList.list, nil
	}
	var list []network
	if err := get(ctx, "/api/v1/networks", nil, &list); err != nil {
		if networkList.list == nil {
			return nil, err
		}
		networkList.fetchedAt = time.Now().Add(retryAfter - networksTTL)
		return networkList.list, nil
	}
	networkList.list, networkList.fetchedAt = list, time.Now()
	return list, nil
}

// networkName returns the Enso name of a chain, "" when Enso lists none.
func networkName(ctx context.Context, chainID int64) (string, error) {
	list, err := networks(ctx)
	if err != nil {
		return "", err
	}
	for _, n := range list {
		if n.ID == chainID {
			return n.Name, nil
		}
	}
	return "", nil
}

type tokenKey struct {
	chainID int64
	addr    string // lower-case
}

// maxCachedDecimals bounds the decimals cache; it is cleared when full.
const maxCachedDecimals = 10_000

// tokenDecimals caches token decimals seen in Enso responses for the
// process; decimals never change.
var tokenDecimals struct {
	mu sync.RWMutex
	m  map[tokenKey]uint8
}

func rememberDecimals(chainID int64, addr string, d *int) {
	if addr == "" || d == nil || *d < 0 || *d > 255 {
		return
	}
	tokenDecimals.mu.Lock()
	defer tokenDecimals.mu.Unlock()
	if tokenDecimals.m == nil || len(tokenDecimals.m) >= maxCachedDecimals {
		tokenDecimals.m = map[tokenKey]uint8{}
	}
	tokenDecimals.m[tokenKey{chainID, strings.ToLower(addr)}] = uint8(*d)
}

// decimalsOf returns a token's decimals from the cache, else from Enso's
// token list.
func decimalsOf(ctx context.Context, chainID int64, addr string) (uint8, error) {
	addr = strings.ToLower(addr)
	if addr == ethAddress {
		return 18, nil
	}
	tokenDecimals.mu.RLock()
	d, ok := tokenDecimals.m[tokenKey{chainID, addr}]
	tokenDecimals.mu.RUnlock()
	if ok {
		return d, nil
	}
	var resp struct {
		Data []token `json:"data"`
	}
	q := url.Values{"chainId": {chainParam(chainID)}, "address": {addr}, "includeMetadata": {"true"}}
	if err := get(ctx, "/api/v1/tokens", q, &resp); err != nil {
		return 0, err
	}
	for _, t := range resp.Data {
		if strings.EqualFold(t.Address, addr) && t.Decimals != nil {
			rememberDecimals(chainID, addr, t.Decimals)
			return uint8(*t.Decimals), nil
		}
	}
	return 0, fmt.Errorf("token decimals information for token %s not found", addr)
}

// token is an Enso token entry, trimmed to what the tools return.
type token struct {
	Name             string       `json:"name,omitempty"`
	Symbol           string       `json:"symbol,omitempty"`
	Address          string       `json:"address,omitempty"`
	PrimaryAddress   string       `json:"primaryAddress,omitempty"`
	Type             string       `json:"type,omitempty"`
	APY              *number      `json:"apy,omitempty"`
	UnderlyingTokens []underlying `json:"underlyingTokens,omitempty"`
	Decimals         *int         `json:"decimals,omitempty"`
}

type underlying struct {
	Address  string `json:"address,omitempty"`
	Type     string `json:"type,omitempty"`
	Name     string `json:"name,omitempty"`
	Symbol   string `json:"symbol,omitempty"`
	Decimals *int   `json:"decimals,omitempty"`
}
