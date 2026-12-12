// Package elfa reads social (X/Twitter) mention data, trending tokens and
// account stats from the Elfa AI API.
package elfa

import (
	"bytes"
	"cmp"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"

	"github.com/shopspring/decimal"

	"github.com/crestalnetwork/intentkit/server/tool"
)

//go:embed elfa.jpg
var icon []byte

// baseURL is the Elfa API root; a variable so tests can point it at a fake.
var baseURL = "https://api.elfa.ai/v2"

// price is the credit price shared by every Elfa tool.
var price = decimal.NewFromInt(15)

func init() {
	tool.Register(&tool.Toolset{
		Name:  "elfa",
		Title: "Elfa",
		Description: "Integration with Elfa AI API providing data analysis and processing capabilities with " +
			"secure authentication for advanced data operations",
		Tags:      []string{"AI", "Analytics"},
		Web3:      true,
		Icon:      "elfa.jpg",
		IconData:  icon,
		Available: func(env *tool.Env) bool { return env.Config.Tools.Elfa != "" },
		Tools:     []*tool.Tool{getTopMentions, searchMentions, getTrendingTokens, getSmartStats},
	})
}

// response is the Elfa v2 envelope the tools return.
type response struct {
	Success  bool `json:"success"`
	Data     any  `json:"data"`
	Metadata any  `json:"metadata"`
}

// get calls an Elfa endpoint. Numbers are kept as json.Number so ids and
// counts pass through unchanged.
func get(ctx context.Context, endpoint string, q url.Values) (*response, error) {
	env := tool.ScopeFrom(ctx).Env
	body, err := tool.Do(ctx, env.HTTP, tool.Request{
		URL:     baseURL + "/" + endpoint,
		Query:   q,
		Headers: map[string]string{"x-elfa-api-key": env.Config.Tools.Elfa},
	})
	if err != nil {
		return nil, fmt.Errorf("error from Elfa API: %w", err)
	}
	var v any
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	if err := dec.Decode(&v); err != nil {
		return nil, fmt.Errorf("error from Elfa API: decode response: %w", err)
	}
	m, ok := v.(map[string]any)
	if !ok || m["success"] == nil {
		return &response{Success: true, Data: v, Metadata: map[string]any{}}, nil
	}
	success, _ := m["success"].(bool)
	metadata := m["metadata"]
	if metadata == nil {
		metadata = map[string]any{}
	}
	return &response{Success: success, Data: m["data"], Metadata: metadata}, nil
}

// pick keeps the named non-null fields of an object; other values yield
// nil.
func pick(v any, keys ...string) map[string]any {
	m, ok := v.(map[string]any)
	if !ok {
		return nil
	}
	out := make(map[string]any, len(keys))
	for _, k := range keys {
		if x := m[k]; x != nil {
			out[k] = x
		}
	}
	return out
}

// mentions projects mention objects onto the fields the model needs.
func mentions(data any) []map[string]any {
	list, _ := data.([]any)
	out := make([]map[string]any, 0, len(list))
	for _, item := range list {
		src, ok := item.(map[string]any)
		if !ok {
			continue
		}
		m := pick(src, "tweetId", "link", "likeCount", "repostCount", "viewCount", "quoteCount",
			"replyCount", "bookmarkCount", "mentionedAt", "type")
		if a := pick(src["account"], "username", "isVerified"); a != nil {
			m["account"] = a
		}
		if r := pick(src["repostBreakdown"], "smart", "ct"); r != nil {
			m["repostBreakdown"] = r
		}
		out = append(out, m)
	}
	return out
}

func intOr(n, def int) string {
	if n <= 0 {
		n = def
	}
	return strconv.Itoa(n)
}

type topMentionsInput struct {
	Ticker     string `json:"ticker" description:"Ticker symbol (e.g., ETH, BTC)"`
	TimeWindow string `json:"timeWindow,omitempty" description:"Time window (e.g., '1h', '24h', '7d')"`
	Page       int    `json:"page,omitempty" description:"Page number"`
	PageSize   int    `json:"pageSize,omitempty" description:"Items per page"`
}

var getTopMentions = tool.New(tool.Spec{
	Name:        "elfa_get_top_mentions",
	Title:       "Get Top Mentions",
	Description: "Get top mentions for a ticker ranked by view count. Updated hourly with engagement metrics.",
	Price:       price,
	Parallel:    true,
}, func(ctx context.Context, in topMentionsInput) (tool.Result, error) {
	resp, err := get(ctx, "data/top-mentions", url.Values{
		"ticker":     {in.Ticker},
		"timeWindow": {cmp.Or(in.TimeWindow, "1h")},
		"page":       {intOr(in.Page, 1)},
		"pageSize":   {intOr(in.PageSize, 10)},
	})
	if err != nil {
		return tool.Result{}, err
	}
	resp.Data = mentions(resp.Data)
	return tool.JSON(resp)
})

type searchMentionsInput struct {
	Keywords    string `json:"keywords,omitempty" description:"Up to 5 comma-separated keywords"`
	AccountName string `json:"accountName,omitempty" description:"Account username filter"`
	TimeWindow  string `json:"timeWindow,omitempty" description:"Time window (e.g., '7d')"`
	Limit       int    `json:"limit,omitempty" description:"Results to return (max 30)"`
	SearchType  string `json:"searchType,omitempty" description:"Search type: 'and' or 'or'"`
	Cursor      string `json:"cursor,omitempty" description:"Pagination cursor"`
}

var searchMentions = tool.New(tool.Spec{
	Name:        "elfa_search_mentions",
	Title:       "Search Mentions",
	Description: "Search tweets by keywords or account name with engagement and sentiment data. Updated every 5 minutes.",
	Price:       price,
	Parallel:    true,
}, func(ctx context.Context, in searchMentionsInput) (tool.Result, error) {
	if in.Keywords == "" && in.AccountName == "" {
		return tool.Result{}, errors.New("either keywords or accountName must be provided")
	}
	limit := in.Limit
	if limit <= 0 {
		limit = 20
	}
	q := url.Values{
		"timeWindow": {cmp.Or(in.TimeWindow, "7d")},
		"limit":      {strconv.Itoa(min(limit, 30))},
		"searchType": {cmp.Or(in.SearchType, "or")},
	}
	for k, v := range map[string]string{"keywords": in.Keywords, "accountName": in.AccountName, "cursor": in.Cursor} {
		if v != "" {
			q.Set(k, v)
		}
	}
	resp, err := get(ctx, "data/keyword-mentions", q)
	if err != nil {
		return tool.Result{}, err
	}
	resp.Data = mentions(resp.Data)
	return tool.JSON(resp)
})

type trendingInput struct {
	TimeWindow  string `json:"timeWindow,omitempty" description:"Time window (e.g., '1h', '7d', '30d')"`
	Page        int    `json:"page,omitempty" description:"Page number"`
	PageSize    int    `json:"pageSize,omitempty" description:"Items per page"`
	MinMentions int    `json:"minMentions,omitempty" description:"Minimum mentions required"`
}

var getTrendingTokens = tool.New(tool.Spec{
	Name:        "elfa_get_trending_tokens",
	Title:       "Get Trending Tokens",
	Description: "Get trending tokens ranked by smart mentions count. Updated every 5 minutes.",
	Price:       price,
	Parallel:    true,
}, func(ctx context.Context, in trendingInput) (tool.Result, error) {
	resp, err := get(ctx, "aggregations/trending-tokens", url.Values{
		"timeWindow":  {cmp.Or(in.TimeWindow, "7d")},
		"page":        {intOr(in.Page, 1)},
		"pageSize":    {intOr(in.PageSize, 50)},
		"minMentions": {intOr(in.MinMentions, 5)},
	})
	if err != nil {
		return tool.Result{}, err
	}
	// The token list may come nested as {"data": [...]}.
	list := resp.Data
	if m, ok := list.(map[string]any); ok {
		list = m["data"]
	}
	items, _ := list.([]any)
	tokens := make([]map[string]any, 0, len(items))
	for _, item := range items {
		if t := pick(item, "token", "current_count", "previous_count", "change_percent"); t != nil {
			tokens = append(tokens, t)
		}
	}
	resp.Data = tokens
	return tool.JSON(resp)
})

type smartStatsInput struct {
	Username string `json:"username" description:"Account username to get stats for"`
}

var getSmartStats = tool.New(tool.Spec{
	Name:        "elfa_get_smart_stats",
	Title:       "Get Smart Stats",
	Description: "Get social media metrics for a username: smart followers, engagement, and reach.",
	Price:       price,
	Parallel:    true,
}, func(ctx context.Context, in smartStatsInput) (tool.Result, error) {
	resp, err := get(ctx, "account/smart-stats", url.Values{"username": {in.Username}})
	if err != nil {
		return tool.Result{}, err
	}
	resp.Data = pick(resp.Data, "smartFollowingCount", "averageEngagement", "averageReach",
		"smartFollowerCount", "followerCount")
	return tool.JSON(resp)
})
