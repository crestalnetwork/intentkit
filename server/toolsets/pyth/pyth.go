// Package pyth reads oracle prices for crypto, equities, FX and metals from
// the Pyth Hermes API.
package pyth

import (
	"cmp"
	"context"
	_ "embed"
	"fmt"
	"net/url"
	"slices"
	"strings"

	"github.com/shopspring/decimal"

	"github.com/crestalnetwork/intentkit/server/tool"
)

//go:embed pyth.svg
var icon []byte

// hermesURL is the Hermes API root; a variable so tests can point it at a
// fake.
var hermesURL = "https://hermes.pyth.network/v2"

func init() {
	tool.Register(&tool.Toolset{
		Name:        "pyth",
		Title:       "Pyth",
		Description: "Pyth oracle price data for crypto, equities, forex, and metals",
		Tags:        []string{"Analytics", "Crypto", "DeFi"},
		Web3:        true,
		Icon:        "pyth.svg",
		IconData:    icon,
		Tools:       []*tool.Tool{fetchPrice, fetchPriceFeed},
	})
}

// notFound is the answer when Hermes has no matching data; it is a normal
// result, not a failure.
func notFound(msg string) (tool.Result, error) {
	return tool.JSON(map[string]any{"success": false, "error": msg})
}

type priceInput struct {
	PriceFeedID string `json:"price_feed_id" description:"Pyth price feed ID"`
}

var fetchPrice = tool.New(tool.Spec{
	Name:  "pyth_fetch_price",
	Title: "Fetch Price",
	Description: "Fetch price from a Pyth price feed by ID. " +
		"Use pyth_fetch_price_feed first to get the feed ID from a ticker symbol.",
	Parallel: true,
	// Hermes serves prices only to authenticated callers.
	Available: func(env *tool.Env) bool { return env.Config.Tools.Pyth != "" },
}, func(ctx context.Context, in priceInput) (tool.Result, error) {
	var resp struct {
		Parsed []struct {
			Price struct {
				Price string `json:"price"`
				Expo  int32  `json:"expo"`
			} `json:"price"`
		} `json:"parsed"`
	}
	err := tool.DoJSON(ctx, tool.Request{
		URL:     hermesURL + "/updates/price/latest",
		Query:   url.Values{"ids[]": {in.PriceFeedID}},
		Headers: map[string]string{"Authorization": "Bearer " + tool.ScopeFrom(ctx).Env.Config.Tools.Pyth},
	}, &resp)
	if err != nil {
		return tool.Result{}, fmt.Errorf("error fetching price from Pyth: %w", err)
	}
	if len(resp.Parsed) == 0 {
		return notFound("No price data found for " + in.PriceFeedID)
	}
	p := resp.Parsed[0].Price
	mantissa, err := decimal.NewFromString(p.Price)
	if err != nil {
		return tool.Result{}, fmt.Errorf("error fetching price from Pyth: bad price %q", p.Price)
	}
	// The price is mantissa * 10^expo; render it exactly so sub-cent
	// prices keep their digits.
	return tool.JSON(map[string]any{
		"success":     true,
		"priceFeedID": in.PriceFeedID,
		"price":       mantissa.Shift(p.Expo).String(),
	})
})

type feedInput struct {
	TokenSymbol   string `json:"token_symbol" description:"Asset ticker/symbol (e.g., BTC, AAPL)"`
	QuoteCurrency string `json:"quote_currency,omitempty" description:"Quote currency"`
	AssetType     string `json:"asset_type,omitempty" description:"Asset type: crypto, equity, fx, or metal"`
}

type feed struct {
	ID         string `json:"id"`
	Attributes struct {
		Base          string `json:"base"`
		QuoteCurrency string `json:"quote_currency"`
		Symbol        string `json:"symbol"`
		DisplaySymbol string `json:"display_symbol"`
	} `json:"attributes"`
}

// sessionSuffixes mark equity feeds for pre/post/overnight sessions.
var sessionSuffixes = []string{".PRE", ".POST", ".ON", ".EXT"}

var fetchPriceFeed = tool.New(tool.Spec{
	Name:        "pyth_fetch_price_feed",
	Title:       "Fetch Price Feed",
	Description: "Look up a Pyth price feed ID by asset symbol. Supports crypto, equities, FX, and metals.",
	Parallel:    true,
}, func(ctx context.Context, in feedInput) (tool.Result, error) {
	quote := cmp.Or(in.QuoteCurrency, "USD")
	assetType := strings.ToLower(cmp.Or(in.AssetType, "crypto"))
	var feeds []feed
	err := tool.DoJSON(ctx, tool.Request{
		URL:   hermesURL + "/price_feeds",
		Query: url.Values{"query": {in.TokenSymbol}, "asset_type": {assetType}},
	}, &feeds)
	if err != nil {
		return tool.Result{}, fmt.Errorf("error fetching price feed: %w", err)
	}
	if len(feeds) == 0 {
		return notFound("No price feed found for " + in.TokenSymbol)
	}
	var matched []feed
	for _, f := range feeds {
		if strings.EqualFold(f.base(), in.TokenSymbol) && strings.EqualFold(f.Attributes.QuoteCurrency, quote) {
			matched = append(matched, f)
		}
	}
	if len(matched) == 0 {
		return notFound(fmt.Sprintf("No price feed found for %s/%s", in.TokenSymbol, quote))
	}
	selected := matched[0]
	if assetType == "equity" {
		// Prefer the regular-hours feed over extended-session feeds.
		if i := slices.IndexFunc(matched, func(f feed) bool { return !isSessionFeed(f.Attributes.Symbol) }); i >= 0 {
			selected = matched[i]
		}
	}
	return tool.JSON(map[string]any{
		"success":       true,
		"priceFeedID":   selected.ID,
		"tokenSymbol":   in.TokenSymbol,
		"quoteCurrency": quote,
		"feedType":      selected.Attributes.DisplaySymbol,
	})
})

// base returns the feed's base asset. Hermes dropped the "base" attribute;
// it is the last dotted part before the slash of the symbol, e.g. BTC in
// "Crypto.BTC/USD" or AAPL in "Equity.US.AAPL/USD.PRE".
func (f feed) base() string {
	if f.Attributes.Base != "" {
		return f.Attributes.Base
	}
	pair, _, _ := strings.Cut(f.Attributes.Symbol, "/")
	if i := strings.LastIndexByte(pair, '.'); i >= 0 {
		return pair[i+1:]
	}
	return pair
}

func isSessionFeed(symbol string) bool {
	return slices.ContainsFunc(sessionSuffixes, func(s string) bool { return strings.Contains(symbol, s) })
}
