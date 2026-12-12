package defillama

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"

	"github.com/crestalnetwork/intentkit/server/tool"
)

// Amounts by peg type, e.g. {"peggedUSD": 1.2e9}.
type pegged map[string]float64

func (p pegged) sum() float64 {
	var s float64
	for _, v := range p {
		s += v
	}
	return s
}

// maxStablecoinChains caps the chain list of each stablecoin (ordered by
// circulating supply upstream); chain_count keeps the full number.
const maxStablecoinChains = 10

type stablecoin struct {
	ID                   string   `json:"id"`
	Name                 string   `json:"name"`
	Symbol               string   `json:"symbol"`
	GeckoID              string   `json:"gecko_id,omitempty"`
	PegType              string   `json:"pegType,omitempty"`
	PriceSource          string   `json:"priceSource,omitempty"`
	PegMechanism         string   `json:"pegMechanism,omitempty"`
	Circulating          pegged   `json:"circulating,omitempty"`
	CirculatingPrevDay   pegged   `json:"circulatingPrevDay,omitempty"`
	CirculatingPrevWeek  pegged   `json:"circulatingPrevWeek,omitempty"`
	CirculatingPrevMonth pegged   `json:"circulatingPrevMonth,omitempty"`
	Chains               []string `json:"chains,omitempty"`
	ChainCount           int      `json:"chain_count"`
	Price                *float64 `json:"price,omitempty"`
}

// usd estimates the circulating supply in USD for ranking.
func (s stablecoin) usd() float64 {
	v := s.Circulating.sum()
	if s.Price != nil {
		v *= *s.Price
	}
	return v
}

var fetchStablecoins = newTool(tool.Spec{
	Name:        "defillama_fetch_stablecoins",
	Title:       "Fetch Stablecoins",
	Description: "Fetch all stablecoins data from DefiLlama including supply, prices, and peg info.",
}, func(ctx context.Context, _ tool.NoInput) (tool.Result, error) {
	type raw struct {
		PeggedAssets []stablecoin `json:"peggedAssets"`
	}
	// Per-chain circulating breakdowns are dropped to keep the list readable.
	return fetchShared(ctx, stablecoinsBaseURL+"/stablecoins", url.Values{"includePrices": {"true"}}, func(r raw) any {
		all := r.PeggedAssets
		listed := top(all, stablecoin.usd)
		for i := range listed {
			listed[i].ChainCount = len(listed[i].Chains)
			listed[i].Chains = listed[i].Chains[:min(maxStablecoinChains, len(listed[i].Chains))]
		}
		return map[string]any{
			"peggedAssets": listed,
			"total":        len(all),
			"note": fmt.Sprintf("Top %d of %d stablecoins by circulating supply; chains lists the %d largest chains of each.",
				len(listed), len(all), maxStablecoinChains),
		}
	})
})

type stablecoinChartsInput struct {
	StablecoinID string `json:"stablecoin_id" description:"Stablecoin ID"`
	Chain        string `json:"chain,omitempty" description:"Optional chain filter"`
}

type stablecoinPoint struct {
	Date                json.Number `json:"date"`
	TotalCirculating    pegged      `json:"totalCirculating,omitempty"`
	TotalCirculatingUSD pegged      `json:"totalCirculatingUSD,omitempty"`
}

var fetchStablecoinCharts = newTool(tool.Spec{
	Name:        "defillama_fetch_stablecoin_charts",
	Title:       "Fetch Stablecoin Charts",
	Description: "Fetch historical circulating supply for a stablecoin via DefiLlama. Optionally filter by chain.",
}, func(ctx context.Context, in stablecoinChartsInput) (tool.Result, error) {
	id := strings.TrimSpace(in.StablecoinID)
	if id == "" {
		return tool.Result{}, fmt.Errorf("stablecoin_id is required")
	}
	endpoint := "/all"
	chain := ""
	if strings.TrimSpace(in.Chain) != "" {
		c, err := chainOf(in.Chain)
		if err != nil {
			return tool.Result{}, err
		}
		chain, endpoint = c, "/"+url.PathEscape(c)
	}
	return fetchShared(ctx, stablecoinsBaseURL+"/stablecoincharts"+endpoint, url.Values{"stablecoin": {id}},
		func(pts []stablecoinPoint) any {
			return struct {
				history[stablecoinPoint]
				Chain string `json:"chain,omitempty"`
			}{sampleHistory(pts), chain}
		})
})

type stablecoinChain struct {
	GeckoID             string `json:"gecko_id,omitempty"`
	TotalCirculatingUSD pegged `json:"totalCirculatingUSD"`
	TokenSymbol         string `json:"tokenSymbol,omitempty"`
	Name                string `json:"name"`
}

var fetchStablecoinChains = newTool(tool.Spec{
	Name:        "defillama_fetch_stablecoin_chains",
	Title:       "Fetch Stablecoin Chains",
	Description: "Fetch stablecoin distribution across all chains via DefiLlama.",
}, func(ctx context.Context, _ tool.NoInput) (tool.Result, error) {
	return fetchShared(ctx, stablecoinsBaseURL+"/stablecoinchains", nil, func(chains []stablecoinChain) any {
		sortDesc(chains, func(c stablecoinChain) float64 { return c.TotalCirculatingUSD.sum() })
		return map[string]any{"chains": chains}
	})
})

var fetchStablecoinPrices = newTool(tool.Spec{
	Name:        "defillama_fetch_stablecoin_prices",
	Title:       "Fetch Stablecoin Prices",
	Description: "Fetch current stablecoin prices via DefiLlama.",
}, func(ctx context.Context, _ tool.NoInput) (tool.Result, error) {
	// The endpoint returns daily prices since 2017; only the latest day is
	// kept. Prices stay raw bytes so the history is never expanded into maps.
	type point struct {
		Date   json.Number     `json:"date"`
		Prices json.RawMessage `json:"prices"`
	}
	return fetchShared(ctx, stablecoinsBaseURL+"/stablecoinprices", nil, func(pts []point) any {
		return map[string]any{"data": pts[max(0, len(pts)-1):]}
	})
})
