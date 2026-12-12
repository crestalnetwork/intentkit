// Package mcptest runs in-process MCP servers (the official SDK's) over
// httptest for tests.
package mcptest

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"sync/atomic"
	"testing"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// Tool is a tool the test server offers.
type Tool struct {
	Name        string
	Description string
	// Schema is the raw input schema (default: an empty object schema).
	Schema   string
	ReadOnly bool
	// Run returns the text result, or an error result when isError.
	Run func(args map[string]any) (text string, isError bool)
}

// Call is a recorded tools/call.
type Call struct {
	Name string
	Args map[string]any
}

// Server is a running MCP server.
type Server struct {
	// URL is the MCP endpoint.
	URL  string
	HTTP *httptest.Server

	tools   []Tool
	opts    Options
	handler atomic.Pointer[http.Handler]
	// Sessions counts the legacy sessions initialized.
	Sessions atomic.Int32

	mu      sync.Mutex
	calls   []Call
	headers []http.Header
}

// Options configure a server.
type Options struct {
	// SSE serves the legacy HTTP+SSE transport instead of streamable HTTP.
	SSE bool
	// Modern also speaks the stateless 2026-07-28 protocol; by default the
	// server is legacy-only (initialize handshake), like most deployed
	// servers.
	Modern bool
}

// New starts a server.
func New(t testing.TB, o Options, tools ...Tool) *Server {
	t.Helper()
	s := &Server{tools: tools, opts: o}
	s.Reset()
	s.HTTP = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.headers = append(s.headers, r.Header.Clone())
		s.mu.Unlock()
		(*s.handler.Load()).ServeHTTP(w, r)
	}))
	t.Cleanup(s.HTTP.Close)
	s.URL = s.HTTP.URL + "/mcp"
	return s
}

// Reset replaces the handler, dropping every server-side session (like a
// server restart).
func (s *Server) Reset() {
	// One server for every session, as a deployed server would have.
	srv := s.newMCPServer()
	get := func(*http.Request) *mcpsdk.Server { return srv }
	var h http.Handler
	if s.opts.SSE {
		h = mcpsdk.NewSSEHandler(get, nil)
	} else {
		h = mcpsdk.NewStreamableHTTPHandler(get, nil)
	}
	s.handler.Store(&h)
}

func (s *Server) newMCPServer() *mcpsdk.Server {
	opts := &mcpsdk.ServerOptions{
		InitializedHandler: func(context.Context, *mcpsdk.InitializedRequest) { s.Sessions.Add(1) },
	}
	if !s.opts.Modern {
		opts.SupportedProtocolVersions = slices.DeleteFunc(mcpsdk.SupportedProtocolVersions(),
			func(v string) bool { return v >= "2026-07-28" })
	}
	srv := mcpsdk.NewServer(&mcpsdk.Implementation{Name: "mcptest", Version: "1"}, opts)
	for _, t := range s.tools {
		schema := t.Schema
		if schema == "" {
			schema = `{"type":"object","properties":{}}`
		}
		def := &mcpsdk.Tool{Name: t.Name, Description: t.Description, InputSchema: json.RawMessage(schema)}
		if t.ReadOnly {
			def.Annotations = &mcpsdk.ToolAnnotations{ReadOnlyHint: true}
		}
		run := t.Run
		srv.AddTool(def, func(_ context.Context, req *mcpsdk.CallToolRequest) (*mcpsdk.CallToolResult, error) {
			args := map[string]any{}
			_ = json.Unmarshal(req.Params.Arguments, &args)
			s.mu.Lock()
			s.calls = append(s.calls, Call{Name: req.Params.Name, Args: args})
			s.mu.Unlock()
			text, isError := run(args)
			return &mcpsdk.CallToolResult{Content: []mcpsdk.Content{&mcpsdk.TextContent{Text: text}}, IsError: isError}, nil
		})
	}
	return srv
}

// Calls returns the recorded tool calls.
func (s *Server) Calls() []Call {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.calls)
}

// Headers returns the headers of every HTTP request received.
func (s *Server) Headers() []http.Header {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.headers)
}
