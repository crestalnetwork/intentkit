package wallets

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/ethclient"
	"github.com/ethereum/go-ethereum/rpc"
	"github.com/hack-fan/x/xerr"

	"github.com/crestalnetwork/intentkit/server/tool"
)

// Client is the shared JSON-RPC client of a network. *ethclient.Client
// implements it (as does go-ethereum's simulated backend in tests); it also
// satisfies bind.ContractBackend, so generated or bound contracts can use
// it directly.
type Client interface {
	ethereum.BlockNumberReader
	ethereum.ChainReader
	ethereum.ChainStateReader
	ethereum.ContractCaller
	ethereum.GasEstimator
	ethereum.GasPricer
	ethereum.GasPricer1559
	ethereum.FeeHistoryReader
	ethereum.LogFilterer
	ethereum.PendingStateReader
	ethereum.PendingContractCaller
	ethereum.TransactionReader
	ethereum.TransactionSender
	ethereum.ChainIDReader
}

// Network is a supported EVM network. Values are static and shared; never
// modify one.
type Network struct {
	// ID is the IntentKit network id stored on wallets ("base-mainnet").
	ID      string
	Name    string
	ChainID int64
	// NativeSymbol is the symbol of the gas token.
	NativeSymbol string
	// Explorer is the block explorer base URL (no trailing slash).
	Explorer string
	// CDPName is the network name of the Coinbase Developer Platform API.
	CDPName string
	// USDC is the canonical USDC token of the network.
	USDC common.Address

	infura    string // Infura subdomain
	allowance common.Address
	singleton common.Address
}

// ChainIDBig returns the chain id as a big.Int.
func (n *Network) ChainIDBig() *big.Int { return big.NewInt(n.ChainID) }

// TxURL returns the explorer page of a transaction.
func (n *Network) TxURL(h common.Hash) string { return n.Explorer + "/tx/" + h.Hex() }

// AddressURL returns the explorer page of an address.
func (n *Network) AddressURL(a common.Address) string { return n.Explorer + "/address/" + a.Hex() }

// Safe contract deployments (v1.3.0). The L2 singleton exists at two
// addresses (canonical and EIP-155 deployments); both are the same code.
var (
	safeSingletonL2Canonical = common.HexToAddress("0x3E5c63644E683549055b9Be8653de26E0B4CD36E")
	safeSingletonL2EIP155    = common.HexToAddress("0xfb1bffC9d739B8D520DaF37dF666da4C687191EA")
	defaultAllowanceModule   = common.HexToAddress("0xCFbFaC74C26F8647cBDb8c5caf80BB5b32E43134")
)

// networks are the networks a team wallet can live on, in display order.
var networks = []*Network{
	{ID: "base-mainnet", Name: "Base", ChainID: 8453, NativeSymbol: "ETH", Explorer: "https://basescan.org",
		CDPName: "base", USDC: common.HexToAddress("0x833589fCD6eDb6E08f4c7C32D4f71b54bdA02913"),
		infura: "base-mainnet", allowance: defaultAllowanceModule, singleton: safeSingletonL2EIP155},
	{ID: "ethereum-mainnet", Name: "Ethereum", ChainID: 1, NativeSymbol: "ETH", Explorer: "https://etherscan.io",
		CDPName: "ethereum", USDC: common.HexToAddress("0xA0b86991c6218b36c1d19D4a2e9Eb0cE3606eB48"),
		infura: "mainnet", allowance: defaultAllowanceModule, singleton: safeSingletonL2EIP155},
	{ID: "polygon-mainnet", Name: "Polygon", ChainID: 137, NativeSymbol: "POL", Explorer: "https://polygonscan.com",
		CDPName: "polygon", USDC: common.HexToAddress("0x3c499c542cEF5E3811e1192ce70d8cC03d5c3359"),
		infura:    "polygon-mainnet",
		allowance: common.HexToAddress("0x1Fb403834C911eB98d56E74F5182b0d64C3b3b4D"), singleton: safeSingletonL2EIP155},
	{ID: "arbitrum-mainnet", Name: "Arbitrum One", ChainID: 42161, NativeSymbol: "ETH", Explorer: "https://arbiscan.io",
		CDPName: "arbitrum", USDC: common.HexToAddress("0xaf88d065e77c8cC2239327C5EDb3A432268e5831"),
		infura: "arbitrum-mainnet", allowance: defaultAllowanceModule, singleton: safeSingletonL2EIP155},
	{ID: "optimism-mainnet", Name: "Optimism", ChainID: 10, NativeSymbol: "ETH", Explorer: "https://optimistic.etherscan.io",
		CDPName: "optimism", USDC: common.HexToAddress("0x0b2C639c533813f4Aa9D7837CAf62653d097Ff85"),
		infura: "optimism-mainnet", allowance: defaultAllowanceModule, singleton: safeSingletonL2EIP155},
	{ID: "bnb-mainnet", Name: "BNB Smart Chain", ChainID: 56, NativeSymbol: "BNB", Explorer: "https://bscscan.com",
		CDPName: "bsc", USDC: common.HexToAddress("0x8AC76a51cc950d9822D68b83fE1Ad97B32Cd580d"),
		infura: "bsc-mainnet", allowance: defaultAllowanceModule, singleton: safeSingletonL2Canonical},
	{ID: "base-sepolia", Name: "Base Sepolia", ChainID: 84532, NativeSymbol: "ETH", Explorer: "https://sepolia.basescan.org",
		CDPName: "base-sepolia", USDC: common.HexToAddress("0x036CbD53842c5426634e7929541eC2318f3dCF7e"),
		infura: "base-sepolia",
		// A custom Allowance Module deployment: the canonical one is missing.
		allowance: common.HexToAddress("0x3cfE2CEb10FC1654B5F4422704288D08BDF7d27F"), singleton: safeSingletonL2EIP155},
}

// networkAliases map alternative spellings to network ids.
var networkAliases = map[string]string{
	"binance-mainnet": "bnb-mainnet",
	"bsc-mainnet":     "bnb-mainnet",
	"ethereum":        "ethereum-mainnet",
	"matic":           "polygon-mainnet",
	"matic-mainnet":   "polygon-mainnet",
	"polygon":         "polygon-mainnet",
}

// Networks returns the supported networks in display order.
func Networks() []*Network { return slices.Clone(networks) }

// NetworkIDs returns the ids selectable as a wallet's network.
func NetworkIDs() []string {
	ids := make([]string, len(networks))
	for i, n := range networks {
		ids[i] = n.ID
	}
	return ids
}

// IsNetworkID reports whether id is exactly a supported network id (no
// aliases); request validation uses it.
func IsNetworkID(id string) bool {
	return slices.ContainsFunc(networks, func(n *Network) bool { return n.ID == id })
}

// LookupNetwork resolves a network id or alias.
func LookupNetwork(id string) (*Network, error) {
	norm := strings.ToLower(strings.TrimSpace(id))
	if alias, ok := networkAliases[norm]; ok {
		norm = alias
	}
	for _, n := range networks {
		if n.ID == norm {
			return n, nil
		}
	}
	if norm == "" {
		return nil, xerr.New(http.StatusBadRequest, "BadNetworkID", "No network is configured for this wallet.")
	}
	return nil, xerr.New(http.StatusBadRequest, "BadNetworkID", fmt.Sprintf("Unsupported network ID: %s", id))
}

// NetworkByChainID returns the supported network with a chain id.
func NetworkByChainID(chainID int64) (*Network, bool) {
	for _, n := range networks {
		if n.ChainID == chainID {
			return n, true
		}
	}
	return nil, false
}

// explorers covers chains outside the wallet networks (cross-chain tools).
var explorers = map[int64]string{
	100:      "https://gnosisscan.io",
	250:      "https://ftmscan.com",
	324:      "https://explorer.zksync.io",
	1101:     "https://zkevm.polygonscan.com",
	43114:    "https://snowtrace.io",
	59144:    "https://lineascan.build",
	534352:   "https://scrollscan.com",
	11155111: "https://sepolia.etherscan.io",
	421614:   "https://sepolia.arbiscan.io",
	11155420: "https://sepolia-optimism.etherscan.io",
}

// ExplorerTxURL returns the explorer page of a transaction on any known
// chain, falling back to Etherscan like the Python tools.
func ExplorerTxURL(chainID int64, txHash string) string {
	if n, ok := NetworkByChainID(chainID); ok {
		return n.Explorer + "/tx/" + txHash
	}
	if base, ok := explorers[chainID]; ok {
		return base + "/tx/" + txHash
	}
	return "https://etherscan.io/tx/" + txHash
}

// RPC endpoints come only from configuration (Infura/QuickNode keys), never
// from wallet rows or tool input, so no request can point the server at an
// arbitrary URL.

const quickNodeEndpointsURL = "https://api.quicknode.com/v0/endpoints?limit=100&offset=0"

// quickNodeRetry delays a new endpoint listing after a failed one.
const quickNodeRetry = time.Minute

// rpcResolver maps networks to RPC URLs.
type rpcResolver struct {
	quickNodeKey string
	infuraKey    string
	http         *http.Client

	mu       sync.Mutex
	qnURLs   map[string]string // network id -> http url
	qnLoaded bool
	qnFailed time.Time
}

// url returns the RPC URL of a network: QuickNode when configured and it
// has an endpoint for the network, else Infura.
func (r *rpcResolver) url(ctx context.Context, n *Network) (string, error) {
	if r.quickNodeKey != "" {
		if u := r.quickNode(ctx)[n.ID]; u != "" {
			return u, nil
		}
	}
	if r.infuraKey != "" && n.infura != "" {
		return "https://" + n.infura + ".infura.io/v3/" + r.infuraKey, nil
	}
	return "", xerr.New(http.StatusInternalServerError, "RPCNotConfigured",
		fmt.Sprintf("No RPC endpoint is configured for network %s.", n.ID))
}

// quickNode returns the QuickNode endpoints, listing them on first use.
func (r *rpcResolver) quickNode(ctx context.Context) map[string]string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.qnLoaded || time.Since(r.qnFailed) < quickNodeRetry {
		return r.qnURLs
	}
	urls, err := r.listQuickNode(ctx)
	if err != nil {
		r.qnFailed = time.Now()
		return r.qnURLs
	}
	r.qnURLs, r.qnLoaded = urls, true
	return urls
}

func (r *rpcResolver) listQuickNode(ctx context.Context) (map[string]string, error) {
	var body struct {
		Data []struct {
			Chain   string `json:"chain"`
			Network string `json:"network"`
			HTTPURL string `json:"http_url"`
		} `json:"data"`
	}
	err := tool.DoJSONWith(ctx, r.http, tool.Request{URL: quickNodeEndpointsURL,
		Headers: map[string]string{"x-api-key": r.quickNodeKey}, MaxBytes: 4 << 20}, &body)
	if err != nil {
		return nil, err
	}
	urls := map[string]string{}
	for _, e := range body.Data {
		id := quickNodeNetwork(strings.ToLower(e.Chain), strings.ToLower(e.Network))
		if id != "" && strings.HasPrefix(e.HTTPURL, "https://") {
			urls[id] = e.HTTPURL
		}
	}
	return urls, nil
}

// quickNodeNetwork maps a QuickNode (chain, network) pair to a network id.
// The bare "mainnet" slug is shared by many chains, so the chain decides.
func quickNodeNetwork(chain, network string) string {
	switch network {
	case "mainnet":
		switch chain {
		case "eth":
			return "ethereum-mainnet"
		case "bsc":
			return "bnb-mainnet"
		}
		return ""
	case "arbitrum-mainnet":
		return "arbitrum-mainnet"
	case "optimism", "optimism-mainnet":
		return "optimism-mainnet"
	case "bsc", "bnb-mainnet":
		return "bnb-mainnet"
	case "matic":
		return "polygon-mainnet"
	case "base-mainnet":
		return "base-mainnet"
	case "base-sepolia":
		return "base-sepolia"
	}
	return ""
}

// rpcPool holds one lazily dialed client per network for the process.
type rpcPool struct {
	resolver *rpcResolver
	base     http.RoundTripper

	mu       sync.Mutex
	clients  map[string]Client
	networks map[string]*Network // set by use, beyond the built-in ones
}

func newRPCPool(resolver *rpcResolver, base http.RoundTripper) *rpcPool {
	if base == nil {
		base = http.DefaultTransport
	}
	return &rpcPool{
		resolver: resolver,
		base:     base,
		clients:  map[string]Client{},
		networks: map[string]*Network{},
	}
}

// client returns the shared client of a network. The URL is resolved
// outside the mutex: a first QuickNode listing must not stall lookups of
// networks already dialed.
func (p *rpcPool) client(ctx context.Context, n *Network) (Client, error) {
	p.mu.Lock()
	c, ok := p.clients[n.ID]
	p.mu.Unlock()
	if ok {
		return c, nil
	}
	raw, err := p.resolver.url(ctx, n)
	if err != nil {
		return nil, err
	}
	target, err := url.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("rpc url for %s is invalid", n.ID)
	}
	// Provider keys sit in the URL path, and HTTP errors quote the URL, so
	// the client is dialed at a placeholder and the transport swaps in the
	// real endpoint. Dialing an HTTP endpoint opens no connection.
	hc := &http.Client{Transport: &rpcTransport{base: p.base, target: target}}
	rc, err := rpc.DialOptions(ctx, "https://"+n.ID+".rpc.invalid/", rpc.WithHTTPClient(hc))
	if err != nil {
		return nil, fmt.Errorf("rpc client for %s: %w", n.ID, err)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if c, ok := p.clients[n.ID]; ok {
		rc.Close()
		return c, nil
	}
	c = ethclient.NewClient(rc)
	p.clients[n.ID] = c
	return c, nil
}

// use serves network n through client c.
func (p *rpcPool) use(n *Network, c Client) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.clients[n.ID] = c
	p.networks[n.ID] = n
}

// custom returns a network registered with use.
func (p *rpcPool) custom(id string) (*Network, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	n, ok := p.networks[id]
	return n, ok
}

// RPC transport limits.
const (
	rpcAttempts       = 3
	rpcAttemptTimeout = 30 * time.Second
	maxRPCResponse    = 64 << 20
)

// rpcTransport sends JSON-RPC requests to target (when set), bounds each
// with a timeout and retries transient failures (connection errors, 429
// and gateway errors), as the Python client did. Broadcasts are only
// retried when the node surely did not process them (429), so a slow node
// never sees one transaction twice.
type rpcTransport struct {
	base   http.RoundTripper
	target *url.URL
}

func (t *rpcTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	var body []byte
	if req.Body != nil {
		b, err := io.ReadAll(req.Body)
		_ = req.Body.Close()
		if err != nil {
			return nil, err
		}
		body = b
	}
	broadcast := bytes.Contains(body, []byte(`"eth_sendRawTransaction"`))
	var lastErr error
	for attempt := range rpcAttempts {
		if attempt > 0 {
			if err := sleepCtx(req.Context(), time.Duration(attempt)*300*time.Millisecond); err != nil {
				return nil, err
			}
		}
		ctx, cancel := context.WithTimeout(req.Context(), rpcAttemptTimeout)
		r := req.Clone(ctx)
		if t.target != nil {
			u := *t.target
			r.URL, r.Host = &u, u.Host
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		r.ContentLength = int64(len(body))
		resp, err := t.base.RoundTrip(r)
		if err != nil {
			cancel()
			lastErr = err
			if req.Context().Err() != nil || broadcast {
				return nil, err
			}
			continue
		}
		retryable := resp.StatusCode == http.StatusTooManyRequests ||
			!broadcast && (resp.StatusCode == http.StatusBadGateway ||
				resp.StatusCode == http.StatusServiceUnavailable || resp.StatusCode == http.StatusGatewayTimeout)
		if retryable && attempt < rpcAttempts-1 {
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
			_ = resp.Body.Close()
			cancel()
			lastErr = fmt.Errorf("rpc: HTTP %d", resp.StatusCode)
			continue
		}
		// Read the body before the attempt's timeout is released.
		data, err := io.ReadAll(io.LimitReader(resp.Body, maxRPCResponse))
		_ = resp.Body.Close()
		cancel()
		if err != nil {
			lastErr = err
			if req.Context().Err() != nil || broadcast {
				return nil, err
			}
			continue
		}
		resp.Body = io.NopCloser(bytes.NewReader(data))
		resp.ContentLength = int64(len(data))
		return resp, nil
	}
	return nil, lastErr
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
