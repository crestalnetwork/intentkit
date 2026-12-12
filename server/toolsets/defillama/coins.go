package defillama

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"strconv"
	"time"

	"github.com/crestalnetwork/intentkit/server/tool"
)

// coinsResponse is the {"coins": {token id: data}} shape every coins
// endpoint returns; the per-token data is passed through as is.
type coinsResponse struct {
	Coins map[string]json.RawMessage `json:"coins"`
}

func passCoins(r coinsResponse) any {
	if r.Coins == nil {
		r.Coins = map[string]json.RawMessage{}
	}
	return r
}

var errNoCoins = errors.New("at least one token ID is required")

type pricesInput struct {
	Coins []string `json:"coins" description:"Token IDs, e.g. 'ethereum:0x...' or 'coingecko:bitcoin'"`
}

var fetchCurrentPrices = newTool(tool.Spec{
	Name:        "defillama_fetch_current_prices",
	Title:       "Fetch Current Prices",
	Description: "Fetch current token prices via DefiLlama. Token format: 'chain:address' or 'coingecko:id'.",
}, func(ctx context.Context, in pricesInput) (tool.Result, error) {
	if len(in.Coins) == 0 {
		return tool.Result{}, errNoCoins
	}
	return fetch(ctx, coinsBaseURL+"/prices/current/"+pathList(in.Coins),
		url.Values{"searchWidth": {"4h"}}, passCoins)
})

type historicalPricesInput struct {
	Timestamp int64    `json:"timestamp" description:"Unix timestamp to query"`
	Coins     []string `json:"coins" description:"Token IDs, e.g. 'ethereum:0x...' or 'coingecko:bitcoin'"`
}

var fetchHistoricalPrices = newTool(tool.Spec{
	Name:        "defillama_fetch_historical_prices",
	Title:       "Fetch Historical Prices",
	Description: "Fetch token prices at a specific timestamp via DefiLlama. Token format: 'chain:address' or 'coingecko:id'.",
}, func(ctx context.Context, in historicalPricesInput) (tool.Result, error) {
	if len(in.Coins) == 0 {
		return tool.Result{}, errNoCoins
	}
	return fetch(ctx, coinsBaseURL+"/prices/historical/"+strconv.FormatInt(in.Timestamp, 10)+"/"+pathList(in.Coins),
		url.Values{"searchWidth": {"4h"}}, passCoins)
})

// timestampsByCoin is a token ID -> unix timestamps input object. A struct type
// keeps its generated schema a plain object: map fields get a "*" property
// some providers reject.
type timestampsByCoin struct {
	m map[string][]int64
}

func (t *timestampsByCoin) UnmarshalJSON(b []byte) error {
	return json.Unmarshal(b, &t.m)
}

type batchPricesInput struct {
	CoinsTimestamps timestampsByCoin `json:"coins_timestamps" description:"Map of token ID to list of unix timestamps"`
}

var fetchBatchHistoricalPrices = newTool(tool.Spec{
	Name:  "defillama_fetch_batch_historical_prices",
	Title: "Fetch Batch Historical Prices",
	Description: "Fetch historical prices for multiple tokens at multiple timestamps via DefiLlama. " +
		"Token format: 'chain:address' or 'coingecko:id'.",
}, func(ctx context.Context, in batchPricesInput) (tool.Result, error) {
	if len(in.CoinsTimestamps.m) == 0 {
		return tool.Result{}, errNoCoins
	}
	coins, err := json.Marshal(in.CoinsTimestamps.m)
	if err != nil {
		return tool.Result{}, err
	}
	return fetch(ctx, coinsBaseURL+"/batchHistorical",
		url.Values{"coins": {string(coins)}, "searchWidth": {"600"}}, passCoins)
})

type coinsInput struct {
	Coins []string `json:"coins" description:"Token IDs to query"`
}

var fetchPriceChart = newTool(tool.Spec{
	Name:        "defillama_fetch_price_chart",
	Title:       "Fetch Price Chart",
	Description: "Fetch 24h price chart data for tokens via DefiLlama. Token format: 'chain:address' or 'coingecko:id'.",
}, func(ctx context.Context, in coinsInput) (tool.Result, error) {
	if len(in.Coins) == 0 {
		return tool.Result{}, errNoCoins
	}
	// 12 points at 2h intervals span exactly the past day; a longer span
	// would ask for future points and the API then returns nothing.
	start := time.Now().Unix() - 86400
	return fetch(ctx, coinsBaseURL+"/chart/"+pathList(in.Coins), url.Values{
		"start": {strconv.FormatInt(start, 10)}, "span": {"12"}, "period": {"2h"}, "searchWidth": {"600"},
	}, passCoins)
})

var fetchPricePercentage = newTool(tool.Spec{
	Name:        "defillama_fetch_price_percentage",
	Title:       "Fetch Price Percentage",
	Description: "Fetch 24h price percentage changes for tokens via DefiLlama. Token format: 'chain:address' or 'coingecko:id'.",
}, func(ctx context.Context, in coinsInput) (tool.Result, error) {
	if len(in.Coins) == 0 {
		return tool.Result{}, errNoCoins
	}
	return fetch(ctx, coinsBaseURL+"/percentage/"+pathList(in.Coins), url.Values{
		"timestamp": {strconv.FormatInt(time.Now().Unix(), 10)}, "lookForward": {"false"}, "period": {"24h"},
	}, passCoins)
})

var fetchFirstPrice = newTool(tool.Spec{
	Name:        "defillama_fetch_first_price",
	Title:       "Fetch First Price",
	Description: "Fetch the earliest recorded price for tokens via DefiLlama. Token format: 'chain:address' or 'coingecko:id'.",
}, func(ctx context.Context, in coinsInput) (tool.Result, error) {
	if len(in.Coins) == 0 {
		return tool.Result{}, errNoCoins
	}
	return fetchShared(ctx, coinsBaseURL+"/prices/first/"+pathList(in.Coins), nil, passCoins)
})

var fetchBlock = newTool(tool.Spec{
	Name:        "defillama_fetch_block",
	Title:       "Fetch Block",
	Description: "Fetch current block height and timestamp for a chain via DefiLlama.",
}, func(ctx context.Context, in chainInput) (tool.Result, error) {
	chain, err := chainOf(in.Chain)
	if err != nil {
		return tool.Result{}, err
	}
	type block struct {
		Height    *int64 `json:"height"`
		Timestamp *int64 `json:"timestamp"`
	}
	now := strconv.FormatInt(time.Now().Unix(), 10)
	return fetch(ctx, coinsBaseURL+"/block/"+url.PathEscape(chain)+"/"+now, nil, func(b block) any {
		return struct {
			Chain string `json:"chain"`
			block
		}{chain, b}
	})
})
