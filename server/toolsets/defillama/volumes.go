package defillama

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"

	"github.com/crestalnetwork/intentkit/server/tool"
)

// overview is the shared shape of the DEX, options and fees overviews.
type overview struct {
	Total24h         *float64           `json:"total24h,omitempty"`
	Total48hto24h    *float64           `json:"total48hto24h,omitempty"`
	Total7d          *float64           `json:"total7d,omitempty"`
	Total14dto7d     *float64           `json:"total14dto7d,omitempty"`
	Total30d         *float64           `json:"total30d,omitempty"`
	Total60dto30d    *float64           `json:"total60dto30d,omitempty"`
	Total1y          *float64           `json:"total1y,omitempty"`
	TotalAllTime     *float64           `json:"totalAllTime,omitempty"`
	Total7DaysAgo    *float64           `json:"total7DaysAgo,omitempty"`
	Total30DaysAgo   *float64           `json:"total30DaysAgo,omitempty"`
	Change1d         *float64           `json:"change_1d,omitempty"`
	Change7d         *float64           `json:"change_7d,omitempty"`
	Change1m         *float64           `json:"change_1m,omitempty"`
	Change7dover7d   *float64           `json:"change_7dover7d,omitempty"`
	Change30dover30d *float64           `json:"change_30dover30d,omitempty"`
	AllChains        []string           `json:"allChains"`
	Protocols        []overviewProtocol `json:"protocols"`
	TotalProtocols   int                `json:"total_protocols"`
	Note             string             `json:"note,omitempty"`
}

type overviewProtocol struct {
	Name           string   `json:"name"`
	DisplayName    string   `json:"displayName,omitempty"`
	Slug           string   `json:"slug,omitempty"`
	DefillamaID    string   `json:"defillamaId,omitempty"`
	Category       string   `json:"category,omitempty"`
	ProtocolType   string   `json:"protocolType,omitempty"`
	ParentProtocol string   `json:"parentProtocol,omitempty"`
	Chains         []string `json:"chains,omitempty"`
	Total24h       *float64 `json:"total24h,omitempty"`
	Total7d        *float64 `json:"total7d,omitempty"`
	Total30d       *float64 `json:"total30d,omitempty"`
	Total1y        *float64 `json:"total1y,omitempty"`
	TotalAllTime   *float64 `json:"totalAllTime,omitempty"`
	Change1d       *float64 `json:"change_1d,omitempty"`
	Change7d       *float64 `json:"change_7d,omitempty"`
	Change1m       *float64 `json:"change_1m,omitempty"`
}

// volumeQuery asks a volume endpoint for totals only, without the charts.
func volumeQuery(dataType string) url.Values {
	return url.Values{
		"excludeTotalDataChart":          {"true"},
		"excludeTotalDataChartBreakdown": {"true"},
		"dataType":                       {dataType},
	}
}

// fetchOverview loads one overview and keeps the protocols with the largest
// 24h totals, without per-chain breakdowns and methodology texts.
func fetchOverview(ctx context.Context, kind, dataType string) (tool.Result, error) {
	return fetchShared(ctx, apiBaseURL+"/overview/"+kind, volumeQuery(dataType), func(o overview) any {
		o.TotalProtocols = len(o.Protocols)
		o.Protocols = top(o.Protocols, func(p overviewProtocol) float64 { return value(p.Total24h) })
		o.Note = fmt.Sprintf("Top %d of %d protocols by 24h total.", len(o.Protocols), o.TotalProtocols)
		return o
	})
}

var fetchDexOverview = newTool(tool.Spec{
	Name:        "defillama_fetch_dex_overview",
	Title:       "Fetch DEX Overview",
	Description: "Fetch DEX volume overview from DefiLlama with totals, changes, and per-protocol data.",
}, func(ctx context.Context, _ tool.NoInput) (tool.Result, error) {
	return fetchOverview(ctx, "dexs", "dailyVolume")
})

var fetchOptionsOverview = newTool(tool.Spec{
	Name:        "defillama_fetch_options_overview",
	Title:       "Fetch Options Overview",
	Description: "Fetch options protocols overview from DefiLlama with volumes, changes, and per-protocol data.",
}, func(ctx context.Context, _ tool.NoInput) (tool.Result, error) {
	return fetchOverview(ctx, "options", "dailyPremiumVolume")
})

var fetchFeesOverview = newTool(tool.Spec{
	Name:        "defillama_fetch_fees_overview",
	Title:       "Fetch Fees Overview",
	Description: "Fetch protocol fees overview from DefiLlama, including totals, changes, and per-protocol breakdowns.",
}, func(ctx context.Context, _ tool.NoInput) (tool.Result, error) {
	return fetchOverview(ctx, "fees", "dailyFees")
})

type dexSummaryInput struct {
	Protocol string `json:"protocol" description:"Protocol slug (e.g. 'uniswap')"`
}

type dexSummary struct {
	ID              string          `json:"id"`
	Name            string          `json:"name"`
	DisplayName     string          `json:"displayName,omitempty"`
	Slug            string          `json:"slug,omitempty"`
	URL             string          `json:"url,omitempty"`
	Description     string          `json:"description,omitempty"`
	Symbol          string          `json:"symbol,omitempty"`
	Address         string          `json:"address,omitempty"`
	GeckoID         string          `json:"gecko_id,omitempty"`
	CmcID           string          `json:"cmcId,omitempty"`
	Chains          []string        `json:"chains,omitempty"`
	Twitter         string          `json:"twitter,omitempty"`
	Treasury        string          `json:"treasury,omitempty"`
	GovernanceID    []string        `json:"governanceID,omitempty"`
	Github          []string        `json:"github,omitempty"`
	ChildProtocols  []string        `json:"childProtocols,omitempty"`
	LinkedProtocols []string        `json:"linkedProtocols,omitempty"`
	ParentProtocol  string          `json:"parentProtocol,omitempty"`
	PreviousNames   []string        `json:"previousNames,omitempty"`
	ForkedFrom      []string        `json:"forkedFrom,omitempty"`
	Disabled        *bool           `json:"disabled,omitempty"`
	Module          string          `json:"module,omitempty"`
	Category        string          `json:"category,omitempty"`
	ProtocolType    string          `json:"protocolType,omitempty"`
	MethodologyURL  string          `json:"methodologyURL,omitempty"`
	Methodology     json.RawMessage `json:"methodology,omitempty"`
	Audits          string          `json:"audits,omitempty"`
	AuditLinks      []string        `json:"audit_links,omitempty"`
	LatestFetchIsOk *bool           `json:"latestFetchIsOk,omitempty"`
	Total24h        *float64        `json:"total24h,omitempty"`
	Total48hto24h   *float64        `json:"total48hto24h,omitempty"`
	Total7d         *float64        `json:"total7d,omitempty"`
	Total30d        *float64        `json:"total30d,omitempty"`
	Total1y         *float64        `json:"total1y,omitempty"`
	TotalAllTime    *float64        `json:"totalAllTime,omitempty"`
	Change1d        *float64        `json:"change_1d,omitempty"`
}

var fetchDexSummary = newTool(tool.Spec{
	Name:        "defillama_fetch_dex_summary",
	Title:       "Fetch DEX Summary",
	Description: "Fetch summary data for a specific DEX protocol via DefiLlama.",
}, func(ctx context.Context, in dexSummaryInput) (tool.Result, error) {
	slug, err := slugOf(in.Protocol)
	if err != nil {
		return tool.Result{}, err
	}
	type raw struct {
		dexSummary
		// Child protocols are objects upstream; only their names are kept.
		ChildProtocols []struct {
			Name string `json:"name"`
		} `json:"childProtocols"`
	}
	return fetchShared(ctx, apiBaseURL+"/summary/dexs/"+url.PathEscape(slug), volumeQuery("dailyVolume"), func(r raw) any {
		s := r.dexSummary
		for _, c := range r.ChildProtocols {
			s.ChildProtocols = append(s.ChildProtocols, c.Name)
		}
		if string(s.Methodology) == "null" {
			s.Methodology = nil
		}
		return s
	})
})
