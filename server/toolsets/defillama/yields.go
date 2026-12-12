package defillama

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"

	"github.com/crestalnetwork/intentkit/server/tool"
)

type pool struct {
	Pool        string          `json:"pool,omitempty"`
	Chain       string          `json:"chain"`
	Project     string          `json:"project"`
	Symbol      string          `json:"symbol"`
	PoolMeta    string          `json:"poolMeta,omitempty"`
	TVLUsd      float64         `json:"tvlUsd"`
	APY         *float64        `json:"apy,omitempty"`
	APYBase     *float64        `json:"apyBase,omitempty"`
	APYReward   *float64        `json:"apyReward,omitempty"`
	APYPct1D    *float64        `json:"apyPct1D,omitempty"`
	APYPct7D    *float64        `json:"apyPct7D,omitempty"`
	APYPct30D   *float64        `json:"apyPct30D,omitempty"`
	APYMean30d  *float64        `json:"apyMean30d,omitempty"`
	APYBase7d   *float64        `json:"apyBase7d,omitempty"`
	IL7d        *float64        `json:"il7d,omitempty"`
	Stablecoin  bool            `json:"stablecoin"`
	ILRisk      string          `json:"ilRisk,omitempty"`
	Exposure    string          `json:"exposure,omitempty"`
	Outlier     bool            `json:"outlier,omitempty"`
	Predictions json.RawMessage `json:"predictions,omitempty"`
	VolumeUsd1d *float64        `json:"volumeUsd1d,omitempty"`
	VolumeUsd7d *float64        `json:"volumeUsd7d,omitempty"`
}

var fetchPools = newTool(tool.Spec{
	Name:        "defillama_fetch_pools",
	Title:       "Fetch Pools",
	Description: "Fetch all yield pools from DefiLlama with TVL, APY, and risk data.",
}, func(ctx context.Context, _ tool.NoInput) (tool.Result, error) {
	type raw struct {
		Status string `json:"status"`
		Data   []pool `json:"data"`
	}
	return fetchShared(ctx, yieldsBaseURL+"/pools", nil, func(r raw) any {
		listed := top(r.Data, func(p pool) float64 { return p.TVLUsd })
		return map[string]any{
			"status": cmp.Or(r.Status, "success"),
			"data":   listed,
			"total":  len(r.Data),
			"note":   fmt.Sprintf("Top %d of %d pools by TVL.", len(listed), len(r.Data)),
		}
	})
})

type poolInput struct {
	PoolID string `json:"pool_id" description:"Pool ID"`
}

type poolPoint struct {
	Timestamp string   `json:"timestamp"`
	TVLUsd    float64  `json:"tvlUsd"`
	APY       *float64 `json:"apy,omitempty"`
	APYBase   *float64 `json:"apyBase,omitempty"`
	APYReward *float64 `json:"apyReward,omitempty"`
	IL7d      *float64 `json:"il7d,omitempty"`
	APYBase7d *float64 `json:"apyBase7d,omitempty"`
}

var fetchPoolChart = newTool(tool.Spec{
	Name:        "defillama_fetch_pool_chart",
	Title:       "Fetch Pool Chart",
	Description: "Fetch historical TVL and APY chart data for a yield pool via DefiLlama.",
}, func(ctx context.Context, in poolInput) (tool.Result, error) {
	id := strings.TrimSpace(in.PoolID)
	if id == "" {
		return tool.Result{}, fmt.Errorf("pool_id is required")
	}
	type raw struct {
		Status string      `json:"status"`
		Data   []poolPoint `json:"data"`
	}
	return fetchShared(ctx, yieldsBaseURL+"/chart/"+url.PathEscape(id), nil, func(r raw) any {
		return struct {
			Status string `json:"status"`
			history[poolPoint]
		}{cmp.Or(r.Status, "success"), sampleHistory(r.Data)}
	})
})
