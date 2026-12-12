// Package cookiefun reads Twitter/X account analytics (details, feeds,
// smart followers, sectors) from the CookieFun API.
package cookiefun

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/shopspring/decimal"

	"github.com/crestalnetwork/intentkit/server/tool"
)

//go:embed cookiefun.png
var icon []byte

// baseURL is the CookieFun API root; a variable so tests can point it at a
// fake.
var baseURL = "https://api.staging.cookie.fun/v3"

// price is the credit price of every CookieFun call.
var price = decimal.RequireFromString("70")

func init() {
	tool.Register(&tool.Toolset{
		Name:  "cookiefun",
		Title: "CookieFun Tools",
		Description: "Access Twitter/X analytics and insights using CookieFun API. Get data about accounts, " +
			"tweets, followers, and trends across different industry sectors.",
		Tags:      []string{"Analytics", "Social"},
		Web3:      true,
		Icon:      "cookiefun.png",
		IconData:  icon,
		Available: func(env *tool.Env) bool { return env.Config.Tools.CookieFun != "" },
		Tools:     []*tool.Tool{getSectors, getAccountDetails, getAccountSmartFollowers, searchAccounts, getAccountFeed},
	})
}

// accountInput names an account; it is also the request body.
type accountInput struct {
	Username string `json:"username,omitempty" description:"Twitter username"`
	UserID   string `json:"userId,omitempty" description:"Twitter user ID"`
}

var errNoAccount = errors.New("either username or userId must be provided")

// feedInput is also the request body; nil pointers are left out.
type feedInput struct {
	Username  string `json:"username,omitempty" description:"Twitter username"`
	UserID    string `json:"userId,omitempty" description:"Twitter user ID"`
	StartDate string `json:"startDate,omitempty" description:"Start date (dd/mm/yyyy)"`
	EndDate   string `json:"endDate,omitempty" description:"End date (dd/mm/yyyy)"`
	Type      *int   `json:"type,omitempty" description:"Tweet type: 0=Original, 1=Reply, 2=Quote"`
	HasMedia  *bool  `json:"hasMedia,omitempty" description:"Filter tweets with media"`
	SortBy    *int   `json:"sortBy,omitempty" description:"0=CreatedDate, 1=Impressions"`
	SortOrder *int   `json:"sortOrder,omitempty" description:"0=Ascending, 1=Descending"`
}

// searchInput is also the request body; nil pointers are left out.
type searchInput struct {
	SearchQuery string `json:"searchQuery" description:"Search query for tweet content"`
	Type        *int   `json:"type,omitempty" description:"Tweet type: 0=Original, 1=Reply, 2=Quote"`
	SortBy      *int   `json:"sortBy,omitempty" description:"0=SmartEngagementPoints, 1=Impressions, 2=MatchingTweetsCount"`
	SortOrder   *int   `json:"sortOrder,omitempty" description:"0=Ascending, 1=Descending"`
}

var getSectors = tool.New(tool.Spec{
	Name:        "cookiefun_get_sectors",
	Title:       "Get Sectors",
	Description: "Returns a list of all available sectors in the CookieFun system.",
	Price:       price,
	Parallel:    true,
}, func(ctx context.Context, _ tool.NoInput) (tool.Result, error) {
	return fetchList(ctx, http.MethodGet, "/sectors", nil, "error fetching sectors", "entries", "sectors")
})

var getAccountDetails = tool.New(tool.Spec{
	Name:        "cookiefun_get_account_details",
	Title:       "Get Account Details",
	Description: "Get detailed Twitter account info including followers, metrics, and engagement data.",
	Price:       price,
	Parallel:    true,
}, func(ctx context.Context, in accountInput) (tool.Result, error) {
	if in.Username == "" && in.UserID == "" {
		return tool.Result{}, errNoAccount
	}
	data, err := call(ctx, http.MethodPost, "/account/", in)
	if err != nil {
		return tool.Result{}, err
	}
	account, ok := findAccount(data)
	if !ok {
		return tool.Result{}, fmt.Errorf("error fetching account details: %s", apiError(data))
	}
	return tool.JSON(account)
})

var getAccountSmartFollowers = tool.New(tool.Spec{
	Name:        "cookiefun_get_account_smart_followers",
	Title:       "Get Account Smart Followers",
	Description: "Get top smart followers for a Twitter account with detailed metrics.",
	Price:       price,
	Parallel:    true,
}, func(ctx context.Context, in accountInput) (tool.Result, error) {
	if in.Username == "" && in.UserID == "" {
		return tool.Result{}, errNoAccount
	}
	return fetchList(ctx, http.MethodPost, "/account/smart-followers", in, "error fetching smart followers",
		"entries", "accounts", "followers")
})

var searchAccounts = tool.New(tool.Spec{
	Name:        "cookiefun_search_accounts",
	Title:       "Search Accounts",
	Description: "Search Twitter accounts by tweet content with engagement metrics.",
	Price:       price,
	Parallel:    true,
}, func(ctx context.Context, in searchInput) (tool.Result, error) {
	if in.SearchQuery == "" {
		return tool.Result{}, errors.New("searchQuery is required")
	}
	return fetchList(ctx, http.MethodPost, "/account/query", in, "error searching accounts",
		"entries", "accounts", "results")
})

var getAccountFeed = tool.New(tool.Spec{
	Name:        "cookiefun_get_account_feed",
	Title:       "Get Account Feed",
	Description: "Get tweets for a Twitter account with filtering and sorting options.",
	Price:       price,
	Parallel:    true,
}, func(ctx context.Context, in feedInput) (tool.Result, error) {
	if in.Username == "" && in.UserID == "" {
		return tool.Result{}, errNoAccount
	}
	return fetchList(ctx, http.MethodPost, "/account/feed", in, "error fetching account feed",
		"entries", "tweets", "posts", "feed")
})

// call performs a CookieFun request and decodes its JSON object response.
func call(ctx context.Context, method, path string, body any) (map[string]any, error) {
	env := tool.ScopeFrom(ctx).Env
	var data map[string]any
	err := tool.DoJSON(ctx, tool.Request{
		Method:  method,
		URL:     baseURL + path,
		Headers: map[string]string{"x-api-key": env.Config.Tools.CookieFun},
		Body:    body,
	}, &data)
	return data, err
}

// fetchList calls an endpoint returning a list and extracts it from the
// response envelope; failMsg prefixes the error when no list is found.
func fetchList(ctx context.Context, method, path string, body any, failMsg string, keys ...string) (tool.Result, error) {
	data, err := call(ctx, method, path, body)
	if err != nil {
		return tool.Result{}, err
	}
	list, ok := findList(data, keys...)
	if !ok {
		return tool.Result{}, fmt.Errorf("%s: %s", failMsg, apiError(data))
	}
	return tool.JSON(list)
}

// findList locates the result list in a CookieFun response. The API has
// used several envelopes over time: {success, ok: {<key>: [...]}},
// {success, ok: [...]} and a bare top-level {<key>: [...]}.
func findList(data map[string]any, keys ...string) (any, bool) {
	if success(data) {
		switch ok := data["ok"].(type) {
		case map[string]any:
			for _, k := range keys {
				if v, has := ok[k]; has {
					return v, true
				}
			}
		case []any:
			return ok, true
		}
	}
	for _, k := range keys {
		if v, isList := data[k].([]any); isList {
			return v, true
		}
	}
	return nil, false
}

// findAccount locates a single account: the "ok" object of a successful
// response, a top-level "account" or "entry" object, or the first of
// "entries".
func findAccount(data map[string]any) (any, bool) {
	if ok, isMap := data["ok"].(map[string]any); isMap && success(data) {
		return ok, true
	}
	for _, k := range []string{"account", "entry"} {
		if v, isMap := data[k].(map[string]any); isMap {
			return v, true
		}
	}
	if entries, isList := data["entries"].([]any); isList && len(entries) > 0 {
		return entries[0], true
	}
	return nil, false
}

func success(data map[string]any) bool {
	ok, _ := data["success"].(bool)
	return ok
}

// apiError renders the "error" field of a response for an error message.
func apiError(data map[string]any) string {
	switch v := data["error"].(type) {
	case nil:
		return "Unknown error - check API response format"
	case string:
		return v
	default:
		b, _ := json.Marshal(v)
		return string(b)
	}
}
