// Package chainlist looks up EVM networks and their RPC endpoints on
// chainlist.org.
package chainlist

import (
	"context"
	_ "embed"
	"strings"
	"sync"
	"time"

	"github.com/crestalnetwork/intentkit/server/tool"
)

//go:embed chainlist.png
var icon []byte

// rpcsURL is the chain registry; a variable so tests can point it at a fake.
var rpcsURL = "https://chainlist.org/rpcs.json"

func init() {
	tool.Register(&tool.Toolset{
		Name:  "chainlist",
		Title: "Chainlist Tools",
		Description: "Access blockchain RPC endpoints and network information from chainlist.org. " +
			"Enable this tool to look up EVM-compatible networks by name, symbol, or chain ID and get " +
			"their RPC endpoints, native currencies, and explorer links.",
		Tags:     []string{"Crypto", "Infrastructure"},
		Web3:     true,
		Icon:     "chainlist.png",
		IconData: icon,
		Tools:    []*tool.Tool{chainLookup},
	})
}

type lookupInput struct {
	SearchTerm string `json:"search_term,omitempty" description:"Chain name, symbol, or ID to search."`
	ChainID    int64  `json:"chain_id,omitempty" description:"Chain ID to look up."`
	NoTracking bool   `json:"no_tracking,omitempty" description:"Only return no-tracking RPCs."`
	Limit      int    `json:"limit,omitempty" description:"Max results (default 5)."`
}

var chainLookup = tool.New(tool.Spec{
	Name:        "chain_lookup",
	Title:       "Chain Lookup",
	Description: "Look up blockchain RPC endpoints by chain name, symbol, or ID.",
	Parallel:    true,
}, func(ctx context.Context, in lookupInput) (tool.Result, error) {
	if in.SearchTerm == "" && in.ChainID == 0 {
		return tool.JSON(map[string]any{"error": "Please provide either a search term or a chain ID to lookup."})
	}
	chains, err := registry.get(ctx)
	if err != nil {
		return tool.Result{}, err
	}
	limit := in.Limit
	if limit <= 0 {
		limit = 5
	}
	matched := filter(chains, in, limit)
	if len(matched) == 0 {
		return tool.JSON(map[string]any{"found": false, "message": "No chains found matching the search criteria."})
	}
	out := make([]map[string]any, 0, len(matched))
	for _, c := range matched {
		out = append(out, format(c))
	}
	return tool.JSON(map[string]any{"found": true, "count": len(out), "chains": out})
})

type rpc struct {
	URL      string
	Tracking string
}

type chain struct {
	Name           string         `json:"name"`
	Chain          string         `json:"chain"`
	ChainID        int64          `json:"chainId"`
	NetworkID      int64          `json:"networkId"`
	ShortName      string         `json:"shortName"`
	InfoURL        string         `json:"infoURL"`
	NativeCurrency map[string]any `json:"nativeCurrency"`
	RPC            []any          `json:"rpc"`
	Explorers      []struct {
		Name string `json:"name"`
		URL  string `json:"url"`
	} `json:"explorers"`
}

// rpcs normalizes the rpc list, which mixes strings and objects.
func (c chain) rpcs() []rpc {
	out := make([]rpc, 0, len(c.RPC))
	for _, r := range c.RPC {
		switch v := r.(type) {
		case string:
			out = append(out, rpc{URL: v, Tracking: "unspecified"})
		case map[string]any:
			url, _ := v["url"].(string)
			tracking, _ := v["tracking"].(string)
			if tracking == "" {
				tracking = "unspecified"
			}
			out = append(out, rpc{URL: url, Tracking: tracking})
		}
	}
	return out
}

func filter(chains []chain, in lookupInput, limit int) []chain {
	term := strings.ToLower(strings.TrimSpace(in.SearchTerm))
	var out []chain
	for _, c := range chains {
		if in.ChainID != 0 {
			if c.ChainID != in.ChainID {
				continue
			}
		} else if term != "" &&
			!strings.Contains(strings.ToLower(c.Name), term) &&
			!strings.Contains(strings.ToLower(c.Chain), term) &&
			!strings.Contains(strings.ToLower(c.ShortName), term) {
			continue
		}
		if in.NoTracking {
			var kept []any
			for _, r := range c.rpcs() {
				if r.Tracking == "none" {
					kept = append(kept, map[string]any{"url": r.URL, "tracking": r.Tracking})
				}
			}
			if len(kept) == 0 {
				continue
			}
			c.RPC = kept
		}
		out = append(out, c)
		if len(out) == limit {
			break
		}
	}
	return out
}

func format(c chain) map[string]any {
	rpcs := c.rpcs()
	shown := make([]map[string]string, 0, 3)
	for _, r := range rpcs[:min(3, len(rpcs))] {
		shown = append(shown, map[string]string{"url": r.URL, "tracking": r.Tracking})
	}
	out := map[string]any{
		"name": c.Name, "chain": c.Chain, "chainId": c.ChainID, "networkId": c.NetworkID,
		"shortName": c.ShortName, "infoURL": c.InfoURL, "nativeCurrency": c.NativeCurrency,
		"rpc": shown, "total_rpc_count": len(rpcs),
	}
	if len(c.Explorers) > 0 {
		var ex []map[string]string
		for _, e := range c.Explorers[:min(2, len(c.Explorers))] {
			ex = append(ex, map[string]string{"name": e.Name, "url": e.URL})
		}
		out["explorers"] = ex
	}
	return out
}

// chainRegistry caches the chain list process-wide: it is a few MB that
// rarely changes, so one copy serves every agent.
type chainRegistry struct {
	mu        sync.Mutex
	chains    []chain
	fetchedAt time.Time
}

var registry = &chainRegistry{}

const registryTTL = time.Hour

func (r *chainRegistry) get(ctx context.Context) ([]chain, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.chains != nil && time.Since(r.fetchedAt) < registryTTL {
		return r.chains, nil
	}
	var chains []chain
	if err := tool.DoJSON(ctx, tool.Request{URL: rpcsURL}, &chains); err != nil {
		if r.chains != nil {
			return r.chains, nil // serve stale data rather than fail
		}
		return nil, err
	}
	r.chains, r.fetchedAt = chains, time.Now()
	return chains, nil
}
