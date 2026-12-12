package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/crestalnetwork/intentkit/server/mcp/mcptest"
	"github.com/crestalnetwork/intentkit/server/tool"
	"github.com/crestalnetwork/intentkit/server/tool/tooltest"
)

func echoTool() mcptest.Tool {
	return mcptest.Tool{
		Name: "echo", Description: "Echo the text.", ReadOnly: true,
		Schema: `{"type":"object","properties":{"text":{"type":"string"},"times":{"type":"integer"}},"required":["text"]}`,
		Run: func(args map[string]any) (string, bool) {
			return fmt.Sprintf("echo:%v", args["text"]), false
		},
	}
}

func failTool() mcptest.Tool {
	return mcptest.Tool{Name: "fail", Description: "Always fails.",
		Run: func(map[string]any) (string, bool) { return "quota exceeded", true }}
}

func newClient(t *testing.T, o Options) *Client {
	t.Helper()
	c := NewClient(o)
	t.Cleanup(c.Close)
	return c
}

func (c *Client) pooled() int {
	c.pool.mu.Lock()
	defer c.pool.mu.Unlock()
	return len(c.pool.sessions)
}

func TestListAndCallBothTransports(t *testing.T) {
	for _, o := range []mcptest.Options{{}, {SSE: true}, {Modern: true}} {
		t.Run(fmt.Sprintf("%+v", o), func(t *testing.T) {
			srv := mcptest.New(t, o, echoTool(), failTool())
			c := newClient(t, Options{})
			tr := StreamableHTTP
			if o.SSE {
				tr = SSE
			}
			ep := Endpoint{URL: srv.URL, Transport: tr, Headers: map[string]string{"X-Api-Key": "k1"}}
			ctx := context.Background()

			infos, err := c.ListTools(ctx, ep)
			require.NoError(t, err)
			require.Len(t, infos, 2)
			assert.Equal(t, "echo", infos[0].Name)
			assert.True(t, infos[0].ReadOnly)
			assert.Equal(t, []any{"text"}, infos[0].InputSchema["required"])

			out, err := c.CallTool(ctx, ep, "echo", map[string]json.RawMessage{"text": json.RawMessage(`"hi"`)})
			require.NoError(t, err)
			assert.Equal(t, "echo:hi", out)

			_, err = c.CallTool(ctx, ep, "fail", nil)
			var te *ToolError
			require.ErrorAs(t, err, &te)
			assert.Equal(t, "MCP tool 'fail' returned error: quota exceeded", err.Error())

			// One session served everything; every request carried the key.
			if !o.Modern {
				assert.EqualValues(t, 1, srv.Sessions.Load())
			}
			assert.Equal(t, 1, c.pooled())
			for _, h := range srv.Headers() {
				assert.Equal(t, "k1", h.Get("X-Api-Key"))
			}
		})
	}
}

func TestHeadersOnlyReachTheEndpointHost(t *testing.T) {
	var got []string
	base := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		got = append(got, r.URL.Host+"="+r.Header.Get("X-Api-Key"))
		return &http.Response{StatusCode: http.StatusNoContent, Body: http.NoBody, Request: r}, nil
	})
	ht := &headerTransport{base: base, host: "mcp.example.com", headers: map[string]string{"X-Api-Key": "secret"}}
	for _, u := range []string{"https://mcp.example.com/sse", "https://evil.example.net/messages"} {
		req, _ := http.NewRequest(http.MethodPost, u, nil)
		resp, err := ht.RoundTrip(req)
		require.NoError(t, err)
		_ = resp.Body.Close()
		assert.Empty(t, req.Header.Get("X-Api-Key"), "the caller's request is not modified")
	}
	assert.Equal(t, []string{"mcp.example.com=secret", "evil.example.net="}, got)
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestConcurrentCallsShareOneHandshake(t *testing.T) {
	srv := mcptest.New(t, mcptest.Options{}, echoTool())
	c := newClient(t, Options{})
	ep := Endpoint{URL: srv.URL, Transport: StreamableHTTP}
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			out, err := c.CallTool(context.Background(), ep, "echo", map[string]json.RawMessage{"text": json.RawMessage(fmt.Sprint(i))})
			assert.NoError(t, err)
			assert.Equal(t, fmt.Sprintf("echo:%d", i), out)
		})
	}
	wg.Wait()
	assert.EqualValues(t, 1, srv.Sessions.Load())
}

func TestExpiredSessionIsReplaced(t *testing.T) {
	srv := mcptest.New(t, mcptest.Options{}, echoTool())
	c := newClient(t, Options{})
	ep := Endpoint{URL: srv.URL, Transport: StreamableHTTP}
	ctx := context.Background()
	_, err := c.CallTool(ctx, ep, "echo", map[string]json.RawMessage{"text": json.RawMessage(`"a"`)})
	require.NoError(t, err)

	// The server forgets its sessions: the call is refused (404) before it
	// runs, so it is retried once on a new session.
	srv.Reset()
	out, err := c.CallTool(ctx, ep, "echo", map[string]json.RawMessage{"text": json.RawMessage(`"b"`)})
	require.NoError(t, err)
	assert.Equal(t, "echo:b", out)
	assert.Len(t, srv.Calls(), 2, "no call ran twice")
	assert.Equal(t, 1, c.pooled())
}

func TestDroppedSSEStreamIsReplaced(t *testing.T) {
	srv := mcptest.New(t, mcptest.Options{SSE: true}, echoTool())
	c := newClient(t, Options{})
	ep := Endpoint{URL: srv.URL, Transport: SSE}
	ctx := context.Background()
	_, err := c.ListTools(ctx, ep)
	require.NoError(t, err)

	// A proxy cuts the stream: the session leaves the pool by itself.
	srv.HTTP.CloseClientConnections()
	require.Eventually(t, func() bool { return c.pooled() == 0 }, 5*time.Second, 10*time.Millisecond)
	out, err := c.CallTool(ctx, ep, "echo", map[string]json.RawMessage{"text": json.RawMessage(`"x"`)})
	require.NoError(t, err)
	assert.Equal(t, "echo:x", out)
	assert.EqualValues(t, 2, srv.Sessions.Load())
}

func TestIdleSessionsAreClosed(t *testing.T) {
	srv := mcptest.New(t, mcptest.Options{}, echoTool())
	c := newClient(t, Options{IdleTimeout: 50 * time.Millisecond})
	_, err := c.ListTools(context.Background(), Endpoint{URL: srv.URL, Transport: StreamableHTTP})
	require.NoError(t, err)
	assert.Equal(t, 1, c.pooled())
	require.Eventually(t, func() bool { return c.pooled() == 0 }, 2*time.Second, 10*time.Millisecond)
}

func TestFullPoolUsesOneOffSessions(t *testing.T) {
	a := mcptest.New(t, mcptest.Options{}, echoTool())
	b := mcptest.New(t, mcptest.Options{}, echoTool())
	c := newClient(t, Options{MaxSessions: 1})
	ctx := context.Background()
	_, err := c.ListTools(ctx, Endpoint{URL: a.URL})
	require.NoError(t, err)
	// The idle session of a makes room for b.
	_, err = c.ListTools(ctx, Endpoint{URL: b.URL})
	require.NoError(t, err)
	assert.Equal(t, 1, c.pooled())

	// Pin the pooled session as busy: a call to a then runs on a one-off.
	s, _, err := c.pool.acquire(ctx, Endpoint{URL: b.URL})
	require.NoError(t, err)
	out, err := c.CallTool(ctx, Endpoint{URL: a.URL}, "echo", map[string]json.RawMessage{"text": json.RawMessage(`"z"`)})
	require.NoError(t, err)
	assert.Equal(t, "echo:z", out)
	c.pool.release(s, false)
	assert.Equal(t, 1, c.pooled())
}

func TestConnectFailure(t *testing.T) {
	c := newClient(t, Options{ConnectTimeout: time.Second})
	_, err := c.ListTools(context.Background(), Endpoint{URL: "http://127.0.0.1:1/mcp"})
	require.Error(t, err)
	assert.Equal(t, 0, c.pooled())
	_, err = c.ListTools(context.Background(), Endpoint{URL: "not a url"})
	require.Error(t, err)
}

func TestBuildToolsCallsThroughTheClient(t *testing.T) {
	srv := mcptest.New(t, mcptest.Options{}, echoTool(), failTool(),
		mcptest.Tool{Name: "dotted.name", Description: "", Run: func(map[string]any) (string, bool) { return "ok", false }})
	c := newClient(t, Options{})
	ep := Endpoint{URL: srv.URL, Transport: StreamableHTTP}
	infos, err := c.ListTools(context.Background(), ep)
	require.NoError(t, err)
	var failures []error
	tools := c.BuildTools(ep, infos, ToolOptions{Prefix: "mcp_test_", OnFailure: func(err error) { failures = append(failures, err) }})
	require.Len(t, tools, 3)
	byName := map[string]*tool.Tool{}
	for _, tl := range tools {
		byName[tl.Name] = tl
	}
	echo := byName["mcp_test_echo"]
	require.NotNil(t, echo)
	assert.True(t, echo.Parallel, "read-only tools run in parallel")
	info := echo.Info()
	assert.Equal(t, []string{"text", tool.DisplayMessageArg}, info.Required)
	assert.Contains(t, info.Parameters, "times")
	assert.Contains(t, info.Parameters, tool.DisplayMessageArg)
	dotted := byName["mcp_test_dotted_name"]
	require.NotNil(t, dotted, "names are made provider-safe")
	assert.Equal(t, "MCP tool: mcp_test_dotted_name", dotted.Description)

	ctx := tooltest.Context(tooltest.Env(t))
	text, isErr, err := tooltest.Call(ctx, echo, map[string]any{"text": "hi", "times": nil, "display_message": "Echoing"})
	require.NoError(t, err)
	assert.False(t, isErr)
	assert.Equal(t, "echo:hi", text)
	calls := srv.Calls()
	require.Len(t, calls, 1)
	assert.Equal(t, map[string]any{"text": "hi"}, calls[0].Args, "display_message and nulls are not forwarded")

	text, isErr, err = tooltest.Call(ctx, byName["mcp_test_fail"], map[string]any{})
	require.NoError(t, err)
	assert.True(t, isErr)
	assert.Contains(t, text, "quota exceeded")
	assert.Empty(t, failures, "a tool's own error is not a session failure")

	_, isErr, err = tooltest.Call(ctx, echo, []int{1})
	require.NoError(t, err)
	assert.True(t, isErr, "non-object arguments are refused")

	srv.HTTP.Close()
	text, isErr, err = tooltest.Call(ctx, echo, map[string]any{"text": "down"})
	require.NoError(t, err)
	assert.True(t, isErr)
	assert.Len(t, failures, 1, text)
}

func TestConvertSchema(t *testing.T) {
	var in map[string]any
	require.NoError(t, json.Unmarshal([]byte(`{
		"type": "object",
		"$defs": {
			"Filter": {"type": "object", "properties": {"field": {"type": "string"}, "next": {"$ref": "#/$defs/Filter"}}},
			"Mode": {"type": "string", "enum": ["a", "b"]}
		},
		"properties": {
			"filter": {"$ref": "#/$defs/Filter", "description": "The filter"},
			"mode": {"anyOf": [{"$ref": "#/$defs/Mode"}, {"type": "null"}], "default": null},
			"tags": {"type": "array"},
			"limit": {"type": ["integer", "null"]},
			"$schema": {"type": "string", "description": "a property, not a keyword"},
			"missing": {"$ref": "#/$defs/Nope"}
		},
		"required": ["filter", "ghost"]
	}`), &in))
	props, required := convertSchema(in)
	assert.Equal(t, []string{"filter"}, required, "unknown required names are dropped")

	filter := props["filter"].(map[string]any)
	assert.Equal(t, "object", filter["type"])
	assert.Equal(t, "The filter", filter["description"])
	next := filter["properties"].(map[string]any)["next"].(map[string]any)
	assert.Equal(t, "object", next["type"], "recursive refs are inlined to a bounded depth")

	mode := props["mode"].(map[string]any)
	assert.Equal(t, "string", mode["type"])
	assert.Equal(t, []any{"a", "b"}, mode["enum"])
	assert.NotContains(t, mode, "anyOf")

	assert.Equal(t, map[string]any{"type": "string"}, props["tags"].(map[string]any)["items"])
	assert.Equal(t, "integer", props["limit"].(map[string]any)["type"])
	assert.Contains(t, props, "$schema")
	assert.Equal(t, map[string]any{"type": "object"}, props["missing"])

	// The input is not modified (it is shared with the cache).
	_, ok := in["properties"].(map[string]any)["tags"].(map[string]any)["items"]
	assert.False(t, ok)
}

func TestToolName(t *testing.T) {
	assert.Equal(t, "a_b-c_d", toolName("a.b-c d"))
	assert.Len(t, toolName(string(make([]byte, 100))), maxToolName)
}

func TestCacheSharesLoadsAndServesStale(t *testing.T) {
	c := &Cache[int]{TTL: 50 * time.Millisecond, ErrorTTL: 50 * time.Millisecond}
	var mu sync.Mutex
	loads := 0
	release := make(chan struct{})
	load := func(context.Context) (int, error) {
		<-release
		mu.Lock()
		defer mu.Unlock()
		loads++
		return loads, nil
	}
	var wg sync.WaitGroup
	for range 5 {
		wg.Go(func() {
			v, err := c.Get(context.Background(), "k", load)
			assert.NoError(t, err)
			assert.Equal(t, 1, v)
		})
	}
	time.Sleep(20 * time.Millisecond)
	close(release)
	wg.Wait()
	assert.Equal(t, 1, loads, "concurrent misses share one load")

	time.Sleep(60 * time.Millisecond)
	v, err := c.Get(context.Background(), "k", load)
	require.NoError(t, err)
	assert.Equal(t, 1, v, "an expired value is served while it reloads")
	require.Eventually(t, func() bool {
		v, _ := c.Get(context.Background(), "k", load)
		return v == 2
	}, time.Second, 5*time.Millisecond)
}

func TestCacheErrorsAndDetachedLoads(t *testing.T) {
	c := &Cache[string]{TTL: time.Minute, ErrorTTL: 50 * time.Millisecond}
	boom := errors.New("down")
	calls := 0
	failing := func(context.Context) (string, error) { calls++; return "", boom }
	_, err := c.Get(context.Background(), "k", failing)
	require.ErrorIs(t, err, boom)
	_, err = c.Get(context.Background(), "k", failing)
	require.ErrorIs(t, err, boom)
	assert.Equal(t, 1, calls, "a recent failure is remembered")
	time.Sleep(60 * time.Millisecond)
	_, _ = c.Get(context.Background(), "k", failing)
	assert.Equal(t, 2, calls)

	// A caller that gives up leaves the load running for the next one.
	gate := make(chan struct{})
	slow := func(ctx context.Context) (string, error) {
		select {
		case <-gate:
			return "warm", nil
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	_, err = c.Get(ctx, "slow", slow)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	close(gate)
	require.Eventually(t, func() bool {
		v, err := c.Get(context.Background(), "slow", slow)
		return err == nil && v == "warm"
	}, time.Second, 5*time.Millisecond)

	// A bounded cache stays bounded.
	small := &Cache[int]{TTL: time.Minute, Max: 2}
	for i := range 5 {
		_, err := small.Get(context.Background(), fmt.Sprint(i), func(context.Context) (int, error) { return i, nil })
		require.NoError(t, err)
	}
	assert.LessOrEqual(t, len(small.items), 2)
}

func TestCacheFailedReloadKeepsValueAndBacksOff(t *testing.T) {
	c := &Cache[int]{TTL: 20 * time.Millisecond, MaxStale: 20 * time.Millisecond, ErrorTTL: time.Minute}
	var mu sync.Mutex
	loads := 0
	fail := false
	load := func(context.Context) (int, error) {
		mu.Lock()
		defer mu.Unlock()
		loads++
		if fail {
			return 0, errors.New("down")
		}
		return loads, nil
	}
	v, err := c.Get(context.Background(), "k", load)
	require.NoError(t, err)
	require.Equal(t, 1, v)
	mu.Lock()
	fail = true
	mu.Unlock()
	time.Sleep(25 * time.Millisecond)
	v, err = c.Get(context.Background(), "k", load) // stale: served, reload fails
	require.NoError(t, err)
	assert.Equal(t, 1, v)
	time.Sleep(30 * time.Millisecond) // now past MaxStale too
	for range 5 {
		v, err = c.Get(context.Background(), "k", load)
		require.NoError(t, err)
		assert.Equal(t, 1, v, "the last value beats an error")
	}
	mu.Lock()
	defer mu.Unlock()
	assert.Equal(t, 2, loads, "no reload while the failure is recent")
}

func TestInFlightCallIsNotRetriedWhenTheSessionDies(t *testing.T) {
	var sends sync.WaitGroup
	sends.Add(1)
	started := make(chan struct{}, 4)
	release := make(chan struct{})
	var mu sync.Mutex
	runs := 0
	srv := mcptest.New(t, mcptest.Options{}, echoTool(), mcptest.Tool{
		Name: "send", Description: "Side effect.",
		Run: func(map[string]any) (string, bool) {
			mu.Lock()
			runs++
			mu.Unlock()
			started <- struct{}{}
			<-release
			return "sent", false
		},
	})
	c := newClient(t, Options{})
	ep := Endpoint{URL: srv.URL}
	ctx := context.Background()
	_, err := c.CallTool(ctx, ep, "echo", map[string]json.RawMessage{"text": json.RawMessage(`"a"`)})
	require.NoError(t, err)

	var sendErr error
	go func() {
		defer sends.Done()
		_, sendErr = c.CallTool(ctx, ep, "send", nil)
	}()
	<-started
	// The server forgets the session while send runs: the next request is
	// refused, which fails the whole connection, send included.
	srv.Reset()
	out, err := c.CallTool(ctx, ep, "echo", map[string]json.RawMessage{"text": json.RawMessage(`"b"`)})
	require.NoError(t, err, "a refused request is retried")
	assert.Equal(t, "echo:b", out)
	close(release)
	sends.Wait()
	mu.Lock()
	defer mu.Unlock()
	assert.Equal(t, 1, runs, "a call that may have run is never sent again")
	t.Logf("send result: %v", sendErr)
}

func TestSessionFailureClassification(t *testing.T) {
	rejected := &jsonrpc.Error{Code: rejectedCode, Message: "rejected by transport"}
	server := &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: "bad params"}
	assert.True(t, isSessionFailure(fmt.Errorf("sending: %w: dial tcp: refused", rejected)))
	assert.True(t, isSessionFailure(errors.New("connection closed")))
	assert.False(t, isSessionFailure(fmt.Errorf("calling: %w", server)))
	assert.False(t, isSessionFailure(fmt.Errorf("sending: %w: %w: Bad Request", server, rejected)))
}
