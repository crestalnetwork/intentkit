package defillama

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/crestalnetwork/intentkit/server/tool"
)

type protocolSummary struct {
	ID             string   `json:"id"`
	Name           string   `json:"name"`
	Slug           string   `json:"slug,omitempty"`
	Symbol         string   `json:"symbol,omitempty"`
	Category       string   `json:"category,omitempty"`
	Chain          string   `json:"chain,omitempty"`
	Chains         []string `json:"chains,omitempty"`
	TVL            *float64 `json:"tvl,omitempty"`
	Change1h       *float64 `json:"change_1h,omitempty"`
	Change1d       *float64 `json:"change_1d,omitempty"`
	Change7d       *float64 `json:"change_7d,omitempty"`
	Mcap           *float64 `json:"mcap,omitempty"`
	ParentProtocol string   `json:"parentProtocol,omitempty"`
	GeckoID        string   `json:"gecko_id,omitempty"`
	Twitter        string   `json:"twitter,omitempty"`
	URL            string   `json:"url,omitempty"`
}

var fetchProtocols = newTool(tool.Spec{
	Name:        "defillama_fetch_protocols",
	Title:       "Fetch Protocols",
	Description: "Fetch all DeFi protocols tracked by DefiLlama with TVL, chain, and metadata.",
}, func(ctx context.Context, _ tool.NoInput) (tool.Result, error) {
	return fetchShared(ctx, apiBaseURL+"/protocols", nil, func(all []protocolSummary) any {
		listed := top(all, func(p protocolSummary) float64 { return value(p.TVL) })
		return map[string]any{
			"protocols": listed,
			"total":     len(all),
			"note": fmt.Sprintf("Top %d of %d protocols by TVL; use the slug with defillama_fetch_protocol for details.",
				len(listed), len(all)),
		}
	})
})

// slugOf normalizes a protocol name to a DeFi Llama slug ("Aave V3" ->
// "aave-v3").
func slugOf(protocol string) (string, error) {
	slug := strings.ReplaceAll(strings.ToLower(strings.TrimSpace(protocol)), " ", "-")
	if slug == "" {
		return "", errors.New("protocol is required")
	}
	return slug, nil
}

type slugInput struct {
	Protocol string `json:"protocol" description:"Protocol slug (e.g. 'aave')"`
}

type tvlPoint struct {
	Date              int64   `json:"date"`
	TotalLiquidityUSD float64 `json:"totalLiquidityUSD"`
}

type protocolInfo struct {
	ID               string             `json:"id"`
	Name             string             `json:"name"`
	Address          string             `json:"address,omitempty"`
	Symbol           string             `json:"symbol,omitempty"`
	URL              string             `json:"url,omitempty"`
	Description      string             `json:"description,omitempty"`
	Category         string             `json:"category,omitempty"`
	Chains           []string           `json:"chains,omitempty"`
	CurrentChainTvls map[string]float64 `json:"currentChainTvls,omitempty"`
	GeckoID          string             `json:"gecko_id,omitempty"`
	CmcID            string             `json:"cmcId,omitempty"`
	Twitter          string             `json:"twitter,omitempty"`
	Treasury         string             `json:"treasury,omitempty"`
	GovernanceID     []string           `json:"governanceID,omitempty"`
	Github           []string           `json:"github,omitempty"`
	ParentProtocol   string             `json:"parentProtocol,omitempty"`
	IsParentProtocol bool               `json:"isParentProtocol,omitempty"`
	OtherProtocols   []string           `json:"otherProtocols,omitempty"`
	Mcap             *float64           `json:"mcap,omitempty"`
	Raises           []json.RawMessage  `json:"raises,omitempty"`
}

type hallmark struct {
	// Timestamp is a unix time or a [start, end] range.
	Timestamp   any `json:"timestamp"`
	Description any `json:"description"`
}

var fetchProtocol = newTool(tool.Spec{
	Name:  "defillama_fetch_protocol",
	Title: "Fetch Protocol",
	Description: "Fetch detailed protocol info from DefiLlama including TVL, tokens, chains, and metadata. " +
		"Provide protocol slug (e.g. 'aave').",
}, func(ctx context.Context, in slugInput) (tool.Result, error) {
	slug, err := slugOf(in.Protocol)
	if err != nil {
		return tool.Result{}, err
	}
	type raw struct {
		protocolInfo
		TVL       []tvlPoint `json:"tvl"`
		Hallmarks [][]any    `json:"hallmarks"`
	}
	// The per-chain and per-token histories are dropped: they make up most
	// of a response that runs to megabytes for large protocols.
	return fetchShared(ctx, apiBaseURL+"/protocol/"+url.PathEscape(slug), nil, func(r raw) any {
		out := struct {
			protocolInfo
			TVL        history[tvlPoint] `json:"tvl"`
			CurrentTVL *float64          `json:"current_tvl,omitempty"`
			Hallmarks  []hallmark        `json:"hallmarks,omitempty"`
		}{protocolInfo: r.protocolInfo, TVL: sampleHistory(r.TVL)}
		if n := len(r.TVL); n > 0 {
			out.CurrentTVL = &r.TVL[n-1].TotalLiquidityUSD
		}
		for _, h := range r.Hallmarks {
			if len(h) == 2 {
				out.Hallmarks = append(out.Hallmarks, hallmark{Timestamp: h[0], Description: h[1]})
			}
		}
		return map[string]any{"protocol": out}
	})
})

type chainTVLPoint struct {
	Date int64   `json:"date"`
	TVL  float64 `json:"tvl"`
}

var fetchTotalHistoricalTVL = newTool(tool.Spec{
	Name:        "defillama_fetch_total_historical_tvl",
	Title:       "Fetch Historical TVL",
	Description: "Fetch historical aggregate TVL across all chains via DefiLlama.",
}, func(ctx context.Context, _ tool.NoInput) (tool.Result, error) {
	return fetchShared(ctx, apiBaseURL+"/v2/historicalChainTvl", nil, func(pts []chainTVLPoint) any {
		return sampleHistory(pts)
	})
})

type chainInput struct {
	Chain string `json:"chain" description:"Chain name (e.g. 'ethereum')"`
}

var fetchChainHistoricalTVL = newTool(tool.Spec{
	Name:        "defillama_fetch_chain_historical_tvl",
	Title:       "Fetch Chain Historical TVL",
	Description: "Fetch historical TVL for a specific chain via DefiLlama.",
}, func(ctx context.Context, in chainInput) (tool.Result, error) {
	chain, err := chainOf(in.Chain)
	if err != nil {
		return tool.Result{}, err
	}
	return fetchShared(ctx, apiBaseURL+"/v2/historicalChainTvl/"+url.PathEscape(chain), nil,
		func(pts []chainTVLPoint) any {
			return struct {
				Chain string `json:"chain"`
				history[chainTVLPoint]
			}{chain, sampleHistory(pts)}
		})
})

var fetchProtocolTVL = newTool(tool.Spec{
	Name:        "defillama_fetch_protocol_tvl",
	Title:       "Fetch Protocol Current TVL",
	Description: "Fetch current TVL for a DeFi protocol via DefiLlama. Provide protocol slug (e.g. 'aave').",
}, func(ctx context.Context, in slugInput) (tool.Result, error) {
	slug, err := slugOf(in.Protocol)
	if err != nil {
		return tool.Result{}, err
	}
	return fetchShared(ctx, apiBaseURL+"/tvl/"+url.PathEscape(slug), nil, func(tvl float64) any {
		return map[string]any{"protocol": slug, "tvl": tvl}
	})
})

type chainTVL struct {
	Name        string  `json:"name"`
	TVL         float64 `json:"tvl"`
	TokenSymbol string  `json:"tokenSymbol,omitempty"`
	GeckoID     string  `json:"gecko_id,omitempty"`
	ChainID     any     `json:"chainId,omitempty"`
}

var fetchChains = newTool(tool.Spec{
	Name:        "defillama_fetch_chains",
	Title:       "Fetch Chains",
	Description: "Fetch current TVL for all chains tracked by DefiLlama.",
}, func(ctx context.Context, _ tool.NoInput) (tool.Result, error) {
	return fetchShared(ctx, apiBaseURL+"/v2/chains", nil, func(all []chainTVL) any {
		var total float64
		listed := make([]chainTVL, 0, len(all))
		for _, c := range all {
			total += c.TVL
			if c.TVL > 0 {
				listed = append(listed, c)
			}
		}
		sortDesc(listed, func(c chainTVL) float64 { return c.TVL })
		return map[string]any{
			"chains":       listed,
			"total_tvl":    total,
			"total_chains": len(all),
			"note":         "Chains sorted by TVL; chains without TVL are omitted.",
		}
	})
})
