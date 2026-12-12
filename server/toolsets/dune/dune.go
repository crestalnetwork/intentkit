// Package dune runs saved and ad-hoc DuneSQL queries against blockchain
// data through the Dune API.
package dune

import (
	"cmp"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/shopspring/decimal"

	"github.com/crestalnetwork/intentkit/server/tool"
)

//go:embed dune.png
var icon []byte

// baseURL is the Dune API root; a variable so tests can point it at a fake.
var baseURL = "https://api.dune.com/api/v1"

// Executions are polled with a linear backoff (2s, 4s, ... capped at 10s)
// for at most two minutes; variables so tests run fast.
var (
	pollStart = 2 * time.Second
	pollStep  = 2 * time.Second
	pollCap   = 10 * time.Second
	pollMax   = 120 * time.Second
)

// maxResultChars caps the formatted result table.
const maxResultChars = 4000

func init() {
	tool.Register(&tool.Toolset{
		Name:        "dune",
		Title:       "Dune",
		Description: "Dune tools for querying blockchain analytics data via the Dune API.",
		Tags:        []string{"Analytics", "Crypto", "Knowledge Base"},
		Web3:        true,
		Icon:        "dune.png",
		IconData:    icon,
		Available:   func(env *tool.Env) bool { return env.Config.Tools.Dune != "" },
		Tools:       []*tool.Tool{executeQuery, getQueryResults, runSQL},
	})
}

// request performs an authenticated Dune API call and decodes the JSON
// response into out.
func request(ctx context.Context, method, path string, query url.Values, body, out any) error {
	err := tool.DoJSON(ctx, tool.Request{
		Method:  method,
		URL:     baseURL + path,
		Query:   query,
		Body:    body,
		Headers: map[string]string{"x-dune-api-key": tool.ScopeFrom(ctx).Env.Config.Tools.Dune},
	}, out)
	if err != nil {
		return fmt.Errorf("dune API error: %w", err)
	}
	return nil
}

// execute starts a query execution, waits for it and returns the formatted
// results.
func execute(ctx context.Context, queryID int64, body any, limit int) (string, error) {
	var exec struct {
		ExecutionID string `json:"execution_id"`
	}
	if err := request(ctx, http.MethodPost, fmt.Sprintf("/query/%d/execute", queryID), nil, body, &exec); err != nil {
		return "", err
	}
	if exec.ExecutionID == "" {
		return "", fmt.Errorf("failed to execute query %d: no execution_id returned", queryID)
	}
	if err := poll(ctx, exec.ExecutionID); err != nil {
		return "", err
	}
	var res results
	path := "/execution/" + url.PathEscape(exec.ExecutionID) + "/results"
	if err := request(ctx, http.MethodGet, path, limitQuery(limit), nil, &res); err != nil {
		return "", err
	}
	return res.format(queryID), nil
}

// poll waits until an execution completes.
func poll(ctx context.Context, executionID string) error {
	deadline := time.Now().Add(pollMax)
	interval := pollStart
	path := "/execution/" + url.PathEscape(executionID) + "/status"
	for time.Now().Before(deadline) {
		var raw json.RawMessage
		if err := request(ctx, http.MethodGet, path, nil, nil, &raw); err != nil {
			return err
		}
		var status struct {
			State string `json:"state"`
		}
		_ = json.Unmarshal(raw, &status)
		switch status.State {
		case "QUERY_STATE_COMPLETED":
			return nil
		case "QUERY_STATE_FAILED", "QUERY_STATE_CANCELLED", "QUERY_STATE_EXPIRED":
			return fmt.Errorf("dune query %s: %s", status.State, tool.Truncate(string(raw), 1000))
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(interval):
		}
		interval = min(interval+pollStep, pollCap)
	}
	return fmt.Errorf("dune query timed out after %ds (execution: %s)", int(pollMax.Seconds()), executionID)
}

// limitQuery applies the default row limit of 100 and the 1-1000 range.
func limitQuery(limit int) url.Values {
	if limit <= 0 {
		limit = 100
	}
	return url.Values{"limit": {strconv.Itoa(min(limit, 1000))}}
}

type results struct {
	ExecutionEndedAt string `json:"execution_ended_at"`
	Result           struct {
		Metadata struct {
			ColumnNames   []string `json:"column_names"`
			ExecutedAt    string   `json:"executed_at"`
			TotalRowCount *int64   `json:"total_row_count"`
		} `json:"metadata"`
		// Rows stay raw: only those that fit maxResultChars are decoded.
		Rows []json.RawMessage `json:"rows"`
	} `json:"result"`
}

// format renders the results as a pipe-separated table capped at
// maxResultChars.
func (r *results) format(queryID int64) string {
	meta, rows := r.Result.Metadata, r.Result.Rows
	executedAt := cmp.Or(meta.ExecutedAt, r.ExecutionEndedAt, "N/A")
	rowCount := int64(len(rows))
	if meta.TotalRowCount != nil {
		rowCount = *meta.TotalRowCount
	}
	header := fmt.Sprintf("Query %d results (%d rows, executed at %s)", queryID, rowCount, executedAt)
	if len(rows) == 0 {
		return header + "\n\nNo rows returned."
	}
	cols := meta.ColumnNames
	if len(cols) == 0 {
		var first map[string]json.RawMessage
		_ = json.Unmarshal(rows[0], &first)
		cols = slices.Sorted(maps.Keys(first))
	}
	colHeader := strings.Join(cols, " | ")
	lines := []string{header, "", colHeader, strings.Repeat("-", min(len(colHeader), 80))}
	chars := 0
	for _, l := range lines {
		chars += len(l)
	}
	cells := make([]string, len(cols))
	for _, raw := range rows {
		var row map[string]json.RawMessage
		_ = json.Unmarshal(raw, &row)
		for i, c := range cols {
			cells[i] = cell(row[c])
		}
		line := strings.Join(cells, " | ")
		chars += len(line) + 1
		if chars > maxResultChars {
			lines = append(lines, fmt.Sprintf("... truncated (%d total rows)", rowCount))
			break
		}
		lines = append(lines, line)
	}
	return strings.Join(lines, "\n")
}

// cell renders one JSON value: strings unquoted, everything else verbatim.
func cell(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if raw[0] == '"' && json.Unmarshal(raw, &s) == nil {
		return s
	}
	return string(raw)
}

type executeInput struct {
	QueryID    int64       `json:"query_id" description:"The Dune query ID to execute."`
	Parameters queryParams `json:"parameters,omitempty" description:"Optional query parameters as key-value pairs."`
	Limit      int         `json:"limit,omitempty" description:"Maximum number of result rows (1-1000)."`
}

// queryParams holds query parameters as text, the form Dune takes them in.
// Values keep their literal JSON text, so block numbers and wei amounts
// beyond float64 stay exact. Having no exported fields, its schema is a
// plain object; a Go map would get a bogus "*" property.
type queryParams struct {
	values map[string]string
}

func (p *queryParams) UnmarshalJSON(b []byte) error {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(b, &raw); err != nil {
		return errors.New("parameters must be an object of key-value pairs")
	}
	p.values = make(map[string]string, len(raw))
	for k, v := range raw {
		if string(v) != "null" {
			p.values[k] = cell(v)
		}
	}
	return nil
}

var executeQuery = tool.New(tool.Spec{
	Name:  "dune_execute_query",
	Title: "Execute Query",
	Description: "Execute a saved Dune Analytics query by ID and return fresh results. " +
		"Use this when you need up-to-date blockchain data from a known query.",
	Price:    decimal.NewFromInt(20),
	Parallel: true,
}, func(ctx context.Context, in executeInput) (tool.Result, error) {
	var body any
	if len(in.Parameters.values) > 0 {
		body = map[string]map[string]string{"query_parameters": in.Parameters.values}
	}
	text, err := execute(ctx, in.QueryID, body, in.Limit)
	if err != nil {
		return tool.Result{}, err
	}
	return tool.Text(text), nil
})

type resultsInput struct {
	QueryID int64 `json:"query_id" description:"The Dune query ID to fetch results for."`
	Limit   int   `json:"limit,omitempty" description:"Maximum number of result rows (1-1000)."`
	Offset  int   `json:"offset,omitempty" description:"Number of rows to skip for pagination."`
}

var getQueryResults = tool.New(tool.Spec{
	Name:  "dune_get_query_results",
	Title: "Get Query Results",
	Description: "Get cached results for a Dune Analytics query without executing it. " +
		"Use this when recent results are acceptable and you don't need fresh data.",
	Price:    decimal.NewFromInt(5),
	Parallel: true,
}, func(ctx context.Context, in resultsInput) (tool.Result, error) {
	q := limitQuery(in.Limit)
	q.Set("offset", strconv.Itoa(max(in.Offset, 0)))
	var res results
	if err := request(ctx, http.MethodGet, fmt.Sprintf("/query/%d/results", in.QueryID), q, nil, &res); err != nil {
		return tool.Result{}, err
	}
	return tool.Text(res.format(in.QueryID)), nil
})

type sqlInput struct {
	SQL   string `json:"sql" description:"The DuneSQL query to execute."`
	Limit int    `json:"limit,omitempty" description:"Maximum number of result rows (1-1000)."`
}

var runSQL = tool.New(tool.Spec{
	Name:  "dune_run_sql",
	Title: "Run SQL",
	Description: "Execute a raw DuneSQL query against blockchain data. " +
		"Use this for custom analytics when no saved query exists.",
	Price:    decimal.NewFromInt(30),
	Parallel: true,
}, func(ctx context.Context, in sqlInput) (tool.Result, error) {
	var created struct {
		QueryID int64 `json:"query_id"`
	}
	err := request(ctx, http.MethodPost, "/query", nil, map[string]any{
		"name": "IntentKit ad-hoc query", "query_sql": in.SQL, "is_private": true,
	}, &created)
	if err != nil {
		return tool.Result{}, err
	}
	if created.QueryID == 0 {
		return tool.Result{}, errors.New("failed to create query: no query_id returned")
	}
	text, err := execute(ctx, created.QueryID, nil, in.Limit)
	if err != nil {
		return tool.Result{}, err
	}
	return tool.Text(text), nil
})
