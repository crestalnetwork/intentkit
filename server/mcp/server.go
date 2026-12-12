package mcp

import (
	"context"
	"time"

	"go.uber.org/zap"

	"github.com/crestalnetwork/intentkit/server/config"
	"github.com/crestalnetwork/intentkit/server/tool"
)

// Server is a remote MCP server exposed as a toolset. Agents enable the
// whole server: every tool it lists at run time is bound, so there is no
// per-tool snapshot that could go stale when the server changes its tools.
type Server struct {
	// Toolset carries the catalog entry (Name, Title, Tags, Icon ...);
	// Register sets its Available and Resolve. Name prefixes the tool
	// names ("mcp_coingecko" -> "mcp_coingecko_get_simple_price").
	tool.Toolset

	URL       string
	Transport Transport
	// APIKey returns the platform key. When set, an empty key makes the
	// toolset unavailable.
	APIKey func(cfg *config.Config) string
	// KeyHeader carries the key.
	KeyHeader string
	// Spec is the template of the server's tools (price, policy flags).
	Spec tool.Spec
}

// Tool lists of registered servers are fresh for serverToolsTTL; past it
// the cached tools keep serving while a reload runs or fails.
const serverToolsTTL = 10 * time.Minute

// Register registers srv as a toolset.
func Register(srv *Server) {
	srv.Available = func(env *tool.Env) bool {
		return srv.APIKey == nil || srv.APIKey(env.Config) != ""
	}
	srv.Resolve = srv.resolve
	tool.Register(&srv.Toolset)
}

// endpoint returns how to reach srv with cfg's credentials.
func (srv *Server) endpoint(cfg *config.Config) Endpoint {
	ep := Endpoint{URL: srv.URL, Transport: srv.Transport}
	if srv.APIKey != nil && srv.KeyHeader != "" {
		if key := srv.APIKey(cfg); key != "" {
			ep.Headers = map[string]string{srv.KeyHeader: key}
		}
	}
	return ep
}

// resolve returns the server's tools from the client's cache. The cache is
// keyed by the credentials too: a server may list different tools per key.
func (srv *Server) resolve(ctx context.Context, s *tool.Scope) ([]*tool.Tool, error) {
	c := For(s.Env)
	ep := srv.endpoint(s.Env.Config)
	log := s.Env.Log // the load may outlive the run: keep no reference to it
	return c.serverTools.Get(ctx, srv.Name+"\x00"+ep.key(), func(ctx context.Context) ([]*tool.Tool, error) {
		infos, err := c.ListTools(ctx, ep)
		if err != nil {
			return nil, err
		}
		if log != nil {
			log.Info("discovered MCP tools", zap.String("server", srv.Name), zap.Int("tools", len(infos)))
		}
		return c.BuildTools(ep, infos, ToolOptions{Prefix: srv.Name + "_", Spec: srv.Spec}), nil
	})
}
