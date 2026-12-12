package dune

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/crestalnetwork/intentkit/server/tool"
	"github.com/crestalnetwork/intentkit/server/tool/tooltest"
)

const resultsFixture = `{"execution_id":"ex1","execution_ended_at":"2026-10-10T00:00:00Z","result":{
 "metadata":{"column_names":["block","hash","value"],"total_row_count":2},
 "rows":[{"block":1,"hash":"0xa","value":1.5},{"block":2,"hash":"0xb","value":null}]}}`

// fakeDune serves the execution flow; the status endpoint reports
// "pending" once before completing. finalState overrides the end state.
type fakeDune struct {
	t          *testing.T
	statusHits atomic.Int32
	finalState string
	execBody   string
}

func (f *fakeDune) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	assert.Equal(f.t, "k", r.Header.Get("x-dune-api-key"))
	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/query":
		body, _ := io.ReadAll(r.Body)
		assert.JSONEq(f.t, `{"name":"IntentKit ad-hoc query","query_sql":"select 1","is_private":true}`, string(body))
		_, _ = w.Write([]byte(`{"query_id":7}`))
	case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/execute"):
		body, _ := io.ReadAll(r.Body)
		f.execBody = string(body)
		_, _ = w.Write([]byte(`{"execution_id":"ex1","state":"QUERY_STATE_PENDING"}`))
	case r.URL.Path == "/execution/ex1/status":
		state := "QUERY_STATE_EXECUTING"
		if f.statusHits.Add(1) > 1 {
			state = f.finalState
		}
		_, _ = fmt.Fprintf(w, `{"execution_id":"ex1","state":%q}`, state)
	case r.URL.Path == "/execution/ex1/results":
		assert.Equal(f.t, "5", r.URL.Query().Get("limit"))
		_, _ = w.Write([]byte(resultsFixture))
	case r.URL.Path == "/query/42/results":
		assert.Equal(f.t, "100", r.URL.Query().Get("limit"))
		assert.Equal(f.t, "10", r.URL.Query().Get("offset"))
		_, _ = w.Write([]byte(resultsFixture))
	default:
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":"not found"}`))
	}
}

func setup(t *testing.T, finalState string) (*tool.Env, *fakeDune) {
	f := &fakeDune{t: t, finalState: finalState}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	oldURL, oldStart, oldStep, oldCap, oldMax := baseURL, pollStart, pollStep, pollCap, pollMax
	baseURL, pollStart, pollStep, pollCap, pollMax = srv.URL, time.Millisecond, time.Millisecond, 2*time.Millisecond, 5*time.Second
	t.Cleanup(func() { baseURL, pollStart, pollStep, pollCap, pollMax = oldURL, oldStart, oldStep, oldCap, oldMax })
	env := tooltest.Env(t)
	env.Config.Tools.Dune = "k"
	return env, f
}

func run(t *testing.T, env *tool.Env, tl *tool.Tool, in any) string {
	t.Helper()
	text, isErr, err := tooltest.Call(tooltest.Context(env), tl, in)
	require.NoError(t, err)
	require.False(t, isErr, text)
	return text
}

func TestRegistered(t *testing.T) {
	ts, ok := tool.Get("dune")
	require.True(t, ok)
	prices := map[string]string{}
	for _, tl := range ts.Tools {
		prices[tl.Name] = tl.Price.String()
	}
	assert.Equal(t, map[string]string{"dune_execute_query": "20", "dune_get_query_results": "5", "dune_run_sql": "30"}, prices)
	assert.NotEmpty(t, ts.IconData)
	assert.False(t, ts.IsAvailable(tooltest.Env(t)))
}

func TestExecuteQuery(t *testing.T) {
	env, f := setup(t, "QUERY_STATE_COMPLETED")
	text := run(t, env, executeQuery, map[string]any{"query_id": 42, "limit": 5,
		"parameters": json.RawMessage(`{"chain":"base","min_wei":1234567890123456789}`)})
	assert.JSONEq(t, `{"query_parameters":{"chain":"base","min_wei":"1234567890123456789"}}`, f.execBody,
		"values are sent as text and big integers stay exact")
	assert.Equal(t, "Query 42 results (2 rows, executed at 2026-10-10T00:00:00Z)\n\n"+
		"block | hash | value\n"+
		"--------------------\n"+
		"1 | 0xa | 1.5\n"+
		"2 | 0xb | null", text)
	assert.EqualValues(t, 2, f.statusHits.Load())
}

func TestRunSQL(t *testing.T) {
	env, f := setup(t, "QUERY_STATE_COMPLETED")
	text := run(t, env, runSQL, map[string]any{"sql": "select 1", "limit": 5})
	assert.True(t, strings.HasPrefix(text, "Query 7 results"), text)
	assert.Empty(t, f.execBody)
}

func TestGetQueryResults(t *testing.T) {
	env, _ := setup(t, "QUERY_STATE_COMPLETED")
	text := run(t, env, getQueryResults, map[string]any{"query_id": 42, "offset": 10})
	assert.Contains(t, text, "Query 42 results (2 rows")
}

func TestFormatTruncates(t *testing.T) {
	var r results
	r.Result.Metadata.ColumnNames = []string{"v"}
	for range 1000 {
		r.Result.Rows = append(r.Result.Rows, json.RawMessage(`{"v":"0123456789"}`))
	}
	out := r.format(1)
	assert.LessOrEqual(t, len(out), maxResultChars+100)
	assert.True(t, strings.HasSuffix(out, "... truncated (1000 total rows)"))
	assert.Equal(t, "Query 1 results (0 rows, executed at N/A)\n\nNo rows returned.", (&results{}).format(1))

	// Without column names the first row's keys are used, sorted.
	var bare results
	bare.Result.Rows = []json.RawMessage{json.RawMessage(`{"b":2,"a":"x"}`)}
	assert.Equal(t, "Query 2 results (1 rows, executed at N/A)\n\na | b\n-----\nx | 2", bare.format(2))
}

func TestParametersSchema(t *testing.T) {
	params := executeQuery.Info().Parameters["parameters"].(map[string]any)
	assert.Equal(t, "object", params["type"])
	assert.Empty(t, params["properties"])
	assert.NotContains(t, executeQuery.Info().Required, "parameters")
}

func TestErrors(t *testing.T) {
	env, _ := setup(t, "QUERY_STATE_FAILED")
	ctx := tooltest.Context(env)
	text, isErr, err := tooltest.Call(ctx, executeQuery, map[string]any{"query_id": 42})
	require.NoError(t, err)
	assert.True(t, isErr)
	assert.Contains(t, text, "dune query QUERY_STATE_FAILED")

	text, isErr, err = tooltest.Call(ctx, getQueryResults, map[string]any{"query_id": 9})
	require.NoError(t, err)
	assert.True(t, isErr)
	assert.Contains(t, text, "dune API error: upstream returned HTTP 404")

	text, isErr, err = tooltest.Call(ctx, executeQuery, map[string]any{"query_id": 42, "parameters": "x=1"})
	require.NoError(t, err)
	assert.True(t, isErr)
	assert.Contains(t, text, "parameters must be an object")
}

func TestPollTimeout(t *testing.T) {
	env, _ := setup(t, "QUERY_STATE_EXECUTING")
	pollMax = 20 * time.Millisecond
	text, isErr, err := tooltest.Call(tooltest.Context(env), executeQuery, map[string]any{"query_id": 42})
	require.NoError(t, err)
	assert.True(t, isErr)
	assert.Contains(t, text, "timed out")
}
