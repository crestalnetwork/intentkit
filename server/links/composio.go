package links

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/crestalnetwork/intentkit/server/mcp"
	"github.com/crestalnetwork/intentkit/server/tool"
)

// Composio errors.
var (
	// ErrNotConfigured: COMPOSIO_API_KEY is unset; links are dormant.
	ErrNotConfigured = errors.New("COMPOSIO_API_KEY is not configured")
	// ErrNoAuthConfig: no usable OAuth2 auth config exists for a toolkit
	// (e.g. Twitter, which has no Composio-managed OAuth2): the operator
	// must create one in the Composio dashboard.
	ErrNoAuthConfig = errors.New("no OAuth2 auth config for toolkit")
)

const composioTimeout = 30 * time.Second

// composio is a thin client of the Composio v3.1 REST API: auth configs,
// connected-account link flows and Tool Router sessions (each exposing a
// hosted MCP endpoint). The raw API is used rather than an SDK: these few
// endpoints are stable.
type composio struct {
	http    *http.Client
	key     string
	baseURL string

	// authConfigs maps toolkits to auth config ids, which are stable within
	// a Composio project; a stale one is dropped when a link attempt using
	// it fails. Lookups are shared per toolkit, so concurrent first links
	// never create duplicate managed configs.
	authConfigs mcp.Cache[string]
}

func newComposio(hc *http.Client, key, baseURL string) *composio {
	return &composio{http: hc, key: key, baseURL: strings.TrimRight(baseURL, "/"),
		authConfigs: mcp.Cache[string]{TTL: 24 * time.Hour, ErrorTTL: time.Second}}
}

// mcpHeaders authenticate requests to a session's hosted MCP endpoint.
func (c *composio) mcpHeaders() map[string]string {
	return map[string]string{"x-api-key": c.key}
}

// request calls one API endpoint. Errors carry the method, path, status and
// a truncated body, never the key.
func (c *composio) request(ctx context.Context, method, path string, query url.Values, body, out any) error {
	err := tool.DoJSONWith(ctx, c.http, tool.Request{
		Method:  method,
		URL:     c.baseURL + "/api/v3.1" + path,
		Query:   query,
		Headers: map[string]string{"x-api-key": c.key},
		Body:    body,
		Timeout: composioTimeout,
	}, out)
	if err != nil {
		return fmt.Errorf("composio API %s %s failed: %w", method, path, err)
	}
	return nil
}

type authConfig struct {
	ID         string `json:"id"`
	Status     string `json:"status"`
	AuthScheme string `json:"auth_scheme"`
}

// authConfig returns an OAuth2 auth config id for a toolkit, creating a
// Composio-managed one when none exists.
//
// OAuth2 only, by policy: users authorize on the provider's consent page
// and never type API keys, even for toolkits that also support a key
// scheme. The managed-auth API cannot request a scheme, so the toolkit's
// managed schemes are checked first and a created config that did not come
// out as OAuth2 is deleted again.
func (c *composio) authConfig(ctx context.Context, toolkit string) (string, error) {
	return c.authConfigs.Get(ctx, toolkit, func(ctx context.Context) (string, error) {
		return c.findAuthConfig(ctx, toolkit)
	})
}

// findAuthConfig looks up an enabled OAuth2 config, else creates one.
func (c *composio) findAuthConfig(ctx context.Context, toolkit string) (string, error) {
	var list struct {
		Items []authConfig `json:"items"`
	}
	if err := c.request(ctx, http.MethodGet, "/auth_configs", url.Values{"toolkit_slug": {toolkit}}, nil, &list); err != nil {
		return "", err
	}
	for _, it := range list.Items {
		if (it.Status == "" || it.Status == "ENABLED") && it.AuthScheme == "OAUTH2" && it.ID != "" {
			return it.ID, nil
		}
	}

	var info struct {
		ManagedSchemes []string `json:"composio_managed_auth_schemes"`
	}
	if err := c.request(ctx, http.MethodGet, "/toolkits/"+url.PathEscape(toolkit), nil, nil, &info); err != nil {
		return "", err
	}
	if !slices.Contains(info.ManagedSchemes, "OAUTH2") {
		return "", fmt.Errorf("%w: toolkit '%s' has no OAuth2 auth config and Composio does not offer managed OAuth2 for it; "+
			"create an OAuth2 auth config for it in the Composio dashboard", ErrNoAuthConfig, toolkit)
	}
	var created struct {
		AuthConfig authConfig `json:"auth_config"`
	}
	body := map[string]any{
		"toolkit":     map[string]string{"slug": toolkit},
		"auth_config": map[string]string{"type": "use_composio_managed_auth", "name": "intentkit-" + toolkit},
	}
	if err := c.request(ctx, http.MethodPost, "/auth_configs", nil, body, &created); err != nil {
		return "", fmt.Errorf("%w: toolkit '%s' has no OAuth2 auth config and Composio-managed auth could not be created; "+
			"create an OAuth2 auth config for it in the Composio dashboard (%w)", ErrNoAuthConfig, toolkit, err)
	}
	ac := created.AuthConfig
	if ac.AuthScheme != "" && ac.AuthScheme != "OAUTH2" {
		// Never expose a type-your-key flow: drop the config and ask the
		// operator to set one up explicitly.
		_ = c.request(ctx, http.MethodDelete, "/auth_configs/"+url.PathEscape(ac.ID), nil, nil, nil)
		return "", fmt.Errorf("%w: Composio-managed auth for toolkit '%s' uses %s, not OAuth2; "+
			"create an OAuth2 auth config for it in the Composio dashboard", ErrNoAuthConfig, toolkit, ac.AuthScheme)
	}
	if ac.ID == "" {
		return "", fmt.Errorf("composio API POST /auth_configs: no auth config id in response")
	}
	return ac.ID, nil
}

// linkRequest is an initiated connected-account link the user completes
// via OAuth at RedirectURL.
type linkRequest struct {
	ConnectedAccountID string `json:"connected_account_id"`
	RedirectURL        string `json:"redirect_url"`
}

func (c *composio) initiateLink(ctx context.Context, userID, authConfigID, callbackURL string) (*linkRequest, error) {
	var out linkRequest
	body := map[string]string{"user_id": userID, "auth_config_id": authConfigID, "callback_url": callbackURL}
	if err := c.request(ctx, http.MethodPost, "/connected_accounts/link", nil, body, &out); err != nil {
		return nil, err
	}
	if out.ConnectedAccountID == "" || out.RedirectURL == "" {
		return nil, fmt.Errorf("composio API POST /connected_accounts/link: incomplete response")
	}
	return &out, nil
}

// account is a connected account as Composio reports it. State and WordID
// are decoded leniently: they only feed the display label.
type account struct {
	ID     string          `json:"id"`
	Status string          `json:"status"`
	State  json.RawMessage `json:"state"`
	WordID any             `json:"word_id"`
}

func (c *composio) getAccount(ctx context.Context, id string) (*account, error) {
	var out account
	if err := c.request(ctx, http.MethodGet, "/connected_accounts/"+url.PathEscape(id), nil, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// listAccounts lists the first 100 connected accounts of a Composio user;
// one team maps to one user, so one page covers any realistic team.
func (c *composio) listAccounts(ctx context.Context, userID string) ([]account, error) {
	var out struct {
		Items []account `json:"items"`
	}
	q := url.Values{"user_ids": {userID}, "limit": {"100"}}
	if err := c.request(ctx, http.MethodGet, "/connected_accounts", q, nil, &out); err != nil {
		return nil, err
	}
	return out.Items, nil
}

func (c *composio) deleteAccount(ctx context.Context, id string) error {
	return c.request(ctx, http.MethodDelete, "/connected_accounts/"+url.PathEscape(id), nil, nil, nil)
}

// toolSession is a Tool Router session with its hosted MCP endpoint.
type toolSession struct {
	ID     string
	MCPURL string
}

// createSession creates a Tool Router session for toolkits, pinned to the
// given accounts per toolkit so tools never act through accounts linked
// outside IntentKit. Multi-account mode allows several pinned accounts per
// toolkit; the agent-facing connection manager and the workbench are off
// (linking happens in the IntentKit UI).
func (c *composio) createSession(ctx context.Context, userID string, toolkits []string, accounts map[string][]string) (*toolSession, error) {
	body := map[string]any{
		"user_id":            userID,
		"toolkits":           map[string]any{"enable": toolkits},
		"manage_connections": map[string]any{"enable": false},
		"multi_account":      map[string]any{"enable": true},
		"workbench":          map[string]any{"enable": false},
	}
	body["connected_accounts"] = accounts
	var out struct {
		SessionID string `json:"session_id"`
		MCP       struct {
			URL string `json:"url"`
		} `json:"mcp"`
	}
	if err := c.request(ctx, http.MethodPost, "/tool_router/session", nil, body, &out); err != nil {
		return nil, err
	}
	if out.MCP.URL == "" {
		return nil, fmt.Errorf("composio API POST /tool_router/session: no MCP URL in response")
	}
	return &toolSession{ID: out.SessionID, MCPURL: out.MCP.URL}, nil
}

// labelKeys are probed in order in an account's state for a display label.
var labelKeys = []string{"email", "screen_name", "username", "user_name", "login", "workspace_name", "team_name", "account_id"}

// label returns a best-effort display label (email, handle, workspace)
// from the account's state; tokens and secrets in there are never read.
func (a *account) label() *string {
	var state struct {
		Val map[string]any `json:"val"`
	}
	if json.Unmarshal(a.State, &state) == nil {
		for _, k := range labelKeys {
			if v, ok := state.Val[k].(string); ok && v != "" {
				return &v
			}
		}
	}
	if v, ok := a.WordID.(string); ok && v != "" {
		return &v
	}
	return nil
}
