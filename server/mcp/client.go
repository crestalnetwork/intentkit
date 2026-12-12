// Package mcp calls tools on remote MCP (Model Context Protocol) servers and
// exposes them as agent tools.
//
// One Client serves the whole process. Sessions are pooled per endpoint
// (URL, transport and credentials) and closed after a short idle time, so a
// busy server costs one handshake per idle period instead of one per call,
// and nothing is kept per agent. Tool lists are cached with a TTL (Cache);
// a server's agent tools are rebuilt only when its list is fetched again.
package mcp

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/crestalnetwork/intentkit/server/tool"
)

// Transport is the wire protocol of a server.
type Transport string

// Transports.
const (
	// StreamableHTTP is the current MCP HTTP transport.
	StreamableHTTP Transport = "streamable_http"
	// SSE is the legacy HTTP+SSE transport.
	SSE Transport = "sse"
)

// Endpoint is a remote MCP server.
type Endpoint struct {
	URL       string
	Transport Transport
	// Headers authenticate the client (API keys). They are sent only to
	// the endpoint's own host and never logged.
	Headers map[string]string

	id string // memoized key
}

// key identifies the endpoint's pooled session. It is a digest, so the
// credentials are not kept in map keys or shown in dumps.
func (ep Endpoint) key() string {
	if ep.id != "" {
		return ep.id
	}
	h := sha256.New()
	h.Write([]byte(string(ep.Transport) + "\x00" + ep.URL))
	for _, k := range slices.Sorted(maps.Keys(ep.Headers)) {
		h.Write([]byte("\x00" + strings.ToLower(k) + "\x00" + ep.Headers[k]))
	}
	return hex.EncodeToString(h.Sum(nil))
}

// ToolInfo is a tool discovered on a server.
type ToolInfo struct {
	Name        string
	Description string
	// InputSchema is the tool's JSON Schema (an object schema).
	InputSchema map[string]any
	// ReadOnly is the server's hint that the tool has no side effects.
	ReadOnly bool
}

// ToolError is a failure reported by the remote tool itself (isError), as
// opposed to a protocol or transport failure.
type ToolError struct {
	Tool string
	Text string
}

func (e *ToolError) Error() string {
	text := e.Text
	if text == "" {
		text = "unknown error"
	}
	return fmt.Sprintf("MCP tool '%s' returned error: %s", e.Tool, text)
}

// Options configure a Client.
type Options struct {
	// HTTP provides the shared transport (connection pool); nil uses
	// http.DefaultTransport. Its Timeout is ignored: SSE streams are long.
	HTTP *http.Client
	// Version is reported to servers as the client version.
	Version string
	// IdleTimeout closes pooled sessions unused for this long (default 2m).
	IdleTimeout time.Duration
	// MaxSessions bounds the pool (default 256); calls beyond it use a
	// one-off session.
	MaxSessions int
	// ConnectTimeout bounds a session handshake (default 20s).
	ConnectTimeout time.Duration
	// CallTimeout bounds one tool call or listing (default 2m).
	CallTimeout time.Duration
}

const (
	// maxTools caps the tools taken from one server: every tool costs
	// prompt tokens on every model call.
	maxTools = 128
	// maxResultBytes caps the text a tool call returns to the model.
	maxResultBytes = 100_000
)

// Client calls remote MCP servers.
type Client struct {
	sdk  *mcpsdk.Client
	base http.RoundTripper
	opts Options
	pool *pool
	// serverTools caches the agent tools of registered servers.
	serverTools Cache[[]*tool.Tool]
}

// NewClient returns a client. It starts nothing until first used.
func NewClient(o Options) *Client {
	if o.IdleTimeout <= 0 {
		o.IdleTimeout = 2 * time.Minute
	}
	if o.MaxSessions <= 0 {
		o.MaxSessions = 256
	}
	if o.ConnectTimeout <= 0 {
		o.ConnectTimeout = 20 * time.Second
	}
	if o.CallTimeout <= 0 {
		o.CallTimeout = 2 * time.Minute
	}
	if o.Version == "" {
		o.Version = "local"
	}
	base := http.DefaultTransport
	if o.HTTP != nil && o.HTTP.Transport != nil {
		base = o.HTTP.Transport
	}
	c := &Client{
		// No capabilities: we never serve roots, sampling or elicitation.
		sdk: mcpsdk.NewClient(&mcpsdk.Implementation{Name: "intentkit", Version: o.Version},
			&mcpsdk.ClientOptions{Capabilities: &mcpsdk.ClientCapabilities{}}),
		base:        base,
		opts:        o,
		serverTools: Cache[[]*tool.Tool]{TTL: serverToolsTTL, ErrorTTL: time.Minute},
	}
	c.pool = &pool{c: c, sessions: map[string]*session{}}
	return c
}

var clients sync.Map // *tool.Env -> *Client

// For returns the client shared by everything running with env, created on
// first use.
func For(env *tool.Env) *Client {
	if c, ok := clients.Load(env); ok {
		return c.(*Client)
	}
	c, _ := clients.LoadOrStore(env, NewClient(Options{HTTP: env.HTTP, Version: env.Config.Release}))
	return c.(*Client)
}

// Close closes every pooled session.
func (c *Client) Close() {
	c.pool.closeAll()
}

// ListTools lists the tools of a server (every page, up to maxTools).
func (c *Client) ListTools(ctx context.Context, ep Endpoint) ([]ToolInfo, error) {
	ctx, cancel := context.WithTimeout(ctx, c.opts.CallTimeout)
	defer cancel()
	var out []ToolInfo
	err := c.do(ctx, ep, true, func(ctx context.Context, cs *mcpsdk.ClientSession) error {
		out = out[:0]
		for t, err := range cs.Tools(ctx, nil) {
			if err != nil {
				return err
			}
			if len(out) == maxTools {
				break
			}
			out = append(out, toolInfo(t))
		}
		return nil
	})
	return out, err
}

func toolInfo(t *mcpsdk.Tool) ToolInfo {
	info := ToolInfo{Name: t.Name, Description: t.Description}
	if t.Annotations != nil {
		info.ReadOnly = t.Annotations.ReadOnlyHint
	}
	// The client side decodes schemas into their default JSON form.
	if m, ok := t.InputSchema.(map[string]any); ok {
		info.InputSchema = m
	}
	return info
}

// CallTool invokes a tool and returns its text output. A failure reported
// by the tool is a *ToolError.
func (c *Client) CallTool(ctx context.Context, ep Endpoint, name string, args map[string]json.RawMessage) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, c.opts.CallTimeout)
	defer cancel()
	var res *mcpsdk.CallToolResult
	err := c.do(ctx, ep, false, func(ctx context.Context, cs *mcpsdk.ClientSession) error {
		var err error
		res, err = cs.CallTool(ctx, &mcpsdk.CallToolParams{Name: name, Arguments: args})
		return err
	})
	if err != nil {
		return "", err
	}
	text := renderContent(res)
	if res.IsError {
		return "", &ToolError{Tool: name, Text: text}
	}
	return text, nil
}

// renderContent flattens a result for the model, capped at maxResultBytes:
// text as is, other content as a short marker, structured content when
// there is no text.
func renderContent(res *mcpsdk.CallToolResult) string {
	var b strings.Builder
	add := func(part string) {
		if b.Len() > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(part)
	}
	for _, item := range res.Content {
		if b.Len() > maxResultBytes {
			break
		}
		switch v := item.(type) {
		case *mcpsdk.TextContent:
			add(v.Text)
		case *mcpsdk.ImageContent:
			add(fmt.Sprintf("[image %s, %d bytes]", v.MIMEType, len(v.Data)))
		case *mcpsdk.AudioContent:
			add(fmt.Sprintf("[audio %s, %d bytes]", v.MIMEType, len(v.Data)))
		case *mcpsdk.ResourceLink:
			add(fmt.Sprintf("[resource %s]", v.URI))
		case *mcpsdk.EmbeddedResource:
			switch {
			case v.Resource == nil:
			case v.Resource.Text != "":
				add(v.Resource.Text)
			default:
				add(fmt.Sprintf("[resource %s]", v.Resource.URI))
			}
		default:
			if raw, err := item.MarshalJSON(); err == nil {
				add(string(raw))
			}
		}
	}
	if b.Len() == 0 && res.StructuredContent != nil {
		if raw, err := json.Marshal(res.StructuredContent); err == nil {
			add(string(raw))
		}
	}
	return tool.Truncate(b.String(), maxResultBytes)
}

// do runs fn on a pooled session of ep. A session that fails below the
// JSON-RPC layer, or whose request the server refused with 404 (session
// unknown), is dropped from the pool. A reused session is retried once on
// a new one when the request cannot have run: always for idempotent
// requests, and for calls only when the server refused this very request.
// A connection-wide failure (ErrSessionMissing raised by another call on
// the session) is not enough: this call may already be running.
func (c *Client) do(ctx context.Context, ep Endpoint, idempotent bool, fn func(context.Context, *mcpsdk.ClientSession) error) error {
	for attempt := 0; ; attempt++ {
		s, fresh, err := c.pool.acquire(ctx, ep)
		if err != nil {
			return err
		}
		post := &postStatus{}
		err = fn(context.WithValue(ctx, postStatusKey{}, post), s.cs)
		refused := post.code.Load() == http.StatusNotFound
		broken := err != nil && ctx.Err() == nil && (refused || isSessionFailure(err))
		c.pool.release(s, broken)
		if !broken || fresh || attempt > 0 || !idempotent && !refused {
			return err
		}
	}
}

// postStatus records the HTTP status of the last POST a request sent, so
// do can tell whether the server refused that request itself.
type postStatus struct{ code atomic.Int32 }

type postStatusKey struct{}

// rejectedCode is the code of the SDK's own "rejected by transport" error
// (a request that never got a JSON-RPC answer: connection refused, HTTP
// 4xx/5xx), which it raises as a JSON-RPC error too.
const rejectedCode = -32005

// isSessionFailure reports errors that may leave the session unusable:
// anything but an error response from the server.
func isSessionFailure(err error) bool {
	return !serverAnswered(err)
}

// serverAnswered reports whether err carries a JSON-RPC error the server
// sent (any code but rejectedCode), searching the whole error tree.
func serverAnswered(err error) bool {
	switch e := err.(type) {
	case nil:
		return false
	case *jsonrpc.Error:
		if e.Code != rejectedCode {
			return true
		}
	}
	switch u := err.(type) {
	case interface{ Unwrap() error }:
		return serverAnswered(u.Unwrap())
	case interface{ Unwrap() []error }:
		for _, e := range u.Unwrap() {
			if serverAnswered(e) {
				return true
			}
		}
	}
	return false
}

// endpointClient returns an HTTP client that adds ep's credentials to
// requests for ep's host only (an SSE server picks its own message URL).
func (c *Client) endpointClient(ep Endpoint) (*http.Client, error) {
	u, err := url.Parse(ep.URL)
	if err != nil || u.Host == "" {
		return nil, fmt.Errorf("invalid MCP endpoint URL")
	}
	return &http.Client{Transport: &headerTransport{base: c.base, host: u.Host, headers: ep.Headers}}, nil
}

// headerTransport adds credentials to requests for one host.
type headerTransport struct {
	base    http.RoundTripper
	host    string
	headers map[string]string
}

func (t *headerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if len(t.headers) > 0 && strings.EqualFold(r.URL.Host, t.host) {
		r = r.Clone(r.Context())
		for k, v := range t.headers {
			r.Header.Set(k, v)
		}
	}
	resp, err := t.base.RoundTrip(r)
	if post, ok := r.Context().Value(postStatusKey{}).(*postStatus); ok && err == nil && r.Method == http.MethodPost {
		post.code.Store(int32(resp.StatusCode))
	}
	return resp, err
}

// connect opens a session. The handshake is bounded by ConnectTimeout; the
// returned cancel ends the session's context (an SSE stream lives on the
// context it was opened with), to be called after closing it.
func (c *Client) connect(ep Endpoint) (*mcpsdk.ClientSession, context.CancelFunc, error) {
	hc, err := c.endpointClient(ep)
	if err != nil {
		return nil, nil, err
	}
	var t mcpsdk.Transport
	switch ep.Transport {
	case SSE:
		t = &mcpsdk.SSEClientTransport{Endpoint: ep.URL, HTTPClient: hc}
	case StreamableHTTP, "":
		// No standalone stream: we only need responses to our requests.
		t = &mcpsdk.StreamableClientTransport{Endpoint: ep.URL, HTTPClient: hc, DisableStandaloneSSE: true, MaxRetries: 2}
	default:
		return nil, nil, fmt.Errorf("unknown MCP transport %q", ep.Transport)
	}
	sctx, cancel := context.WithCancel(context.Background())
	timer := time.AfterFunc(c.opts.ConnectTimeout, cancel)
	cs, err := c.sdk.Connect(sctx, t, nil)
	if !timer.Stop() {
		// The handshake hit the timeout; its context is gone.
		if cs != nil {
			_ = cs.Close()
		}
		cancel()
		return nil, nil, fmt.Errorf("connect to MCP server: timed out after %s", c.opts.ConnectTimeout)
	}
	if err != nil {
		cancel()
		return nil, nil, fmt.Errorf("connect to MCP server: %w", err)
	}
	return cs, cancel, nil
}
