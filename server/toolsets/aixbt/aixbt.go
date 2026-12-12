// Package aixbt searches crypto projects, scores and analysis on the AIXBT
// API.
package aixbt

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"

	"github.com/shopspring/decimal"

	"github.com/crestalnetwork/intentkit/server/tool"
)

//go:embed aixbt.jpg
var icon []byte

// baseURL is the AIXBT API root; a variable so tests can point it at a fake.
var baseURL = "https://api.aixbt.tech/v1"

func init() {
	tool.Register(&tool.Toolset{
		Name:        "aixbt",
		Title:       "AIXBT API",
		Description: "Cryptocurrency project data and analytics through the AIXBT API",
		Tags:        []string{"Analytics", "Crypto", "Knowledge Base"},
		Web3:        true,
		Icon:        "aixbt.jpg",
		IconData:    icon,
		Available:   func(env *tool.Env) bool { return env.Config.Tools.Aixbt != "" },
		Tools:       []*tool.Tool{projects},
	})
}

type projectsInput struct {
	Limit    int      `json:"limit,omitempty" description:"Max projects to return (max 50)"`
	Name     string   `json:"name,omitempty" description:"Filter by name (regex)"`
	Ticker   string   `json:"ticker,omitempty" description:"Filter by ticker symbol"`
	XHandle  string   `json:"xHandle,omitempty" description:"Filter by X/Twitter handle"`
	MinScore *float64 `json:"minScore,omitempty" description:"Minimum score threshold"`
	Chain    string   `json:"chain,omitempty" description:"Filter by blockchain"`
}

var projects = tool.New(tool.Spec{
	Name:  "aixbt_projects",
	Title: "AIXBT Projects",
	Description: "Search crypto projects via AIXBT for scores, analysis, and updates. " +
		"MUST be called when user mentions 'alpha' in any context.",
	Price:    decimal.NewFromInt(100),
	Parallel: true,
}, func(ctx context.Context, in projectsInput) (tool.Result, error) {
	limit := in.Limit
	if limit <= 0 {
		limit = 10
	}
	limit = min(limit, 50)
	q := url.Values{"limit": {strconv.Itoa(limit)}}
	for k, v := range map[string]string{"name": in.Name, "ticker": in.Ticker, "xHandle": in.XHandle, "chain": in.Chain} {
		if v != "" {
			q.Set(k, v)
		}
	}
	if in.MinScore != nil {
		q.Set("minScore", strconv.FormatFloat(*in.MinScore, 'f', -1, 64))
	}
	env := tool.ScopeFrom(ctx).Env
	body, err := tool.Do(ctx, env.HTTP, tool.Request{
		URL:     baseURL + "/projects",
		Query:   q,
		Headers: map[string]string{"x-api-key": env.Config.Tools.Aixbt},
	})
	if err != nil {
		return tool.Result{}, fmt.Errorf("error getting projects: %w", err)
	}
	// The response is passed through as compact JSON, like the Python tool.
	var buf bytes.Buffer
	buf.Grow(len(body))
	if err := json.Compact(&buf, body); err != nil {
		return tool.Result{}, fmt.Errorf("decode upstream response: %w", err)
	}
	return tool.Text(buf.String()), nil
})
