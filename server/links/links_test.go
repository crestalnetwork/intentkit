package links

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/hack-fan/x/xerr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/crestalnetwork/intentkit/server/internal/testdb"
	"github.com/crestalnetwork/intentkit/server/mcp"
	"github.com/crestalnetwork/intentkit/server/mcp/mcptest"
	"github.com/crestalnetwork/intentkit/server/models"
	"github.com/crestalnetwork/intentkit/server/tool"
	"github.com/crestalnetwork/intentkit/server/tool/tooltest"
)

// stub fakes the Composio v3.1 API.
type stub struct {
	t   *testing.T
	srv *httptest.Server
	// mcpURL is returned as every session's MCP endpoint.
	mcpURL string

	mu sync.Mutex
	// accounts maps connected account ids to their status/state JSON.
	accounts map[string]map[string]any
	// authConfigs lists the configs per toolkit; managed the managed
	// schemes per toolkit; createdScheme the scheme a created config gets.
	authConfigs   map[string][]map[string]any
	managed       map[string][]string
	createdScheme string
	next          int
	requests      []string // "METHOD path"
	sessions      []map[string]any
}

func newStub(t *testing.T) *stub {
	s := &stub{t: t, accounts: map[string]map[string]any{}, createdScheme: "OAUTH2",
		authConfigs: map[string][]map[string]any{
			"gmail": {{"id": "ac_disabled", "status": "DISABLED", "auth_scheme": "OAUTH2"}, {"id": "ac_gmail", "auth_scheme": "OAUTH2"}},
		},
		managed: map[string][]string{"notion": {"OAUTH2"}, "github": {"OAUTH2"}, "linear": {"OAUTH2"}, "outlook": {"OAUTH2"}, "twitter": {"API_KEY"}},
	}
	s.srv = httptest.NewServer(http.HandlerFunc(s.serve))
	t.Cleanup(s.srv.Close)
	return s
}

func (s *stub) serve(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	assert.Equal(s.t, "ck", r.Header.Get("x-api-key"))
	path := strings.TrimPrefix(r.URL.Path, "/api/v3.1")
	s.requests = append(s.requests, r.Method+" "+path)
	var body map[string]any
	_ = json.NewDecoder(r.Body).Decode(&body)
	reply := func(v any) { _ = json.NewEncoder(w).Encode(v) }
	switch {
	case r.Method == http.MethodGet && path == "/auth_configs":
		reply(map[string]any{"items": s.authConfigs[r.URL.Query().Get("toolkit_slug")]})
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/toolkits/"):
		reply(map[string]any{"composio_managed_auth_schemes": s.managed[strings.TrimPrefix(path, "/toolkits/")]})
	case r.Method == http.MethodPost && path == "/auth_configs":
		tk := body["toolkit"].(map[string]any)["slug"].(string)
		reply(map[string]any{"auth_config": map[string]any{"id": "ac_" + tk, "auth_scheme": s.createdScheme}})
	case r.Method == http.MethodDelete && strings.HasPrefix(path, "/auth_configs/"):
		reply(map[string]any{})
	case r.Method == http.MethodPost && path == "/connected_accounts/link":
		assert.Equal(s.t, "https://app.example/oauth/callback", body["callback_url"])
		s.next++
		id := fmt.Sprintf("ca_%d", s.next)
		s.accounts[id] = map[string]any{"id": id, "status": "INITIATED", "user_id": body["user_id"]}
		reply(map[string]any{"connected_account_id": id, "redirect_url": "https://composio.example/auth/" + id})
	case r.Method == http.MethodGet && path == "/connected_accounts":
		var items []map[string]any
		for _, a := range s.accounts {
			if a["user_id"] == r.URL.Query().Get("user_ids") {
				items = append(items, a)
			}
		}
		reply(map[string]any{"items": items})
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/connected_accounts/"):
		a, ok := s.accounts[strings.TrimPrefix(path, "/connected_accounts/")]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			reply(map[string]any{"error": "not found"})
			return
		}
		reply(a)
	case r.Method == http.MethodDelete && strings.HasPrefix(path, "/connected_accounts/"):
		delete(s.accounts, strings.TrimPrefix(path, "/connected_accounts/"))
		reply(map[string]any{})
	case r.Method == http.MethodPost && path == "/tool_router/session":
		s.sessions = append(s.sessions, body)
		reply(map[string]any{"session_id": fmt.Sprintf("trs_%d", len(s.sessions)), "mcp": map[string]any{"url": s.mcpURL}})
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

// set updates an account at the fake Composio.
func (s *stub) set(id string, fields map[string]any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for k, v := range fields {
		s.accounts[id][k] = v
	}
}

func (s *stub) count(req string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, r := range s.requests {
		if r == req {
			n++
		}
	}
	return n
}

func (s *stub) sessionCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.sessions)
}

const (
	team   = "t1"
	admin  = "u_admin"
	member = "u_member"
	other  = "u_other"
)

func setup(t *testing.T, configured bool) (*Service, *stub, *gorm.DB) {
	t.Helper()
	db := testdb.New(t)
	for _, m := range []models.TeamMember{{TeamID: team, UserID: admin, Role: models.RoleAdmin},
		{TeamID: team, UserID: member, Role: models.RoleMember}, {TeamID: team, UserID: other, Role: models.RoleMember}} {
		require.NoError(t, db.Create(&m).Error)
	}
	st := newStub(t)
	env := tooltest.Env(t)
	env.DB = db
	env.Config.AppBaseURL = "https://app.example/"
	if configured {
		env.Config.Tools.Composio = "ck"
		env.Config.Tools.ComposioURL = st.srv.URL
	}
	t.Cleanup(mcp.For(env).Close)
	return For(env), st, db
}

func linkOf(t *testing.T, db *gorm.DB, account string) *models.TeamLink {
	t.Helper()
	l, err := models.GetTeamLinkByAccount(context.Background(), db, account)
	require.NoError(t, err)
	return l
}

func accountOf(url string) string { return url[strings.LastIndex(url, "/")+1:] }

func TestConnectAndComplete(t *testing.T) {
	s, st, db := setup(t, true)
	ctx := context.Background()

	_, err := s.Connect(ctx, team, "github", member, true)
	requireKey(t, err, http.StatusForbidden, "LinkForbidden") // team-level apps need an admin
	_, err = s.Connect(ctx, team, "myspace", admin, true)
	requireKey(t, err, http.StatusBadRequest, "InvalidLinkApp")
	_, err = s.Connect(ctx, team, "gmail", "stranger", true)
	requireKey(t, err, http.StatusForbidden, "LinkForbidden") // non-members cannot link

	// User-level: any member, owned by them; the enabled OAuth2 config is
	// found and kept.
	url1, err := s.Connect(ctx, team, "gmail", member, true)
	require.NoError(t, err)
	acc1 := accountOf(url1)
	l := linkOf(t, db, acc1)
	require.NotNil(t, l)
	assert.Equal(t, models.LinkStatusPending, l.Status)
	assert.Equal(t, models.LinkLevelUser, l.Level)
	assert.Equal(t, member, *l.UserID)

	// A new attempt supersedes the pending one, here and at Composio; it
	// never touches another member's attempt.
	otherURL, err := s.Connect(ctx, team, "gmail", other, true)
	require.NoError(t, err)
	url2, err := s.Connect(ctx, team, "gmail", member, true)
	require.NoError(t, err)
	assert.Nil(t, linkOf(t, db, acc1))
	assert.Equal(t, 1, st.count("DELETE /connected_accounts/"+acc1))
	assert.NotNil(t, linkOf(t, db, accountOf(otherURL)))
	assert.Equal(t, 1, st.count("GET /auth_configs"), "the auth config id is cached")
	acc2 := accountOf(url2)

	// Completion: only by the initiator, only once ACTIVE at Composio.
	_, err = s.Complete(ctx, other, acc2, true)
	requireKey(t, err, http.StatusBadRequest, "InvalidLink")
	_, err = s.Complete(ctx, member, acc2, true)
	requireKey(t, err, http.StatusBadRequest, "InvalidLink") // still INITIATED
	st.set(acc2, map[string]any{"status": "ACTIVE", "state": map[string]any{"val": map[string]any{"access_token": "tok", "email": "me@example.com"}}})
	done, err := s.Complete(ctx, member, acc2, true)
	require.NoError(t, err)
	assert.Equal(t, models.LinkStatusActive, done.Status)
	assert.Equal(t, "me@example.com", *done.AccountLabel)
	again, err := s.Complete(ctx, member, acc2, true)
	require.NoError(t, err, "a reloaded callback page succeeds")
	assert.Equal(t, done.ID, again.ID)

	// A terminally failed attempt is dropped everywhere.
	st.set(accountOf(otherURL), map[string]any{"status": "FAILED"})
	_, err = s.Complete(ctx, other, accountOf(otherURL), true)
	requireKey(t, err, http.StatusBadRequest, "InvalidLink")
	assert.Nil(t, linkOf(t, db, accountOf(otherURL)))
	assert.Equal(t, 1, st.count("DELETE /connected_accounts/"+accountOf(otherURL)))
	_, err = s.Complete(ctx, member, "ca_unknown", true)
	requireKey(t, err, http.StatusBadRequest, "InvalidLink")
}

func TestAuthConfigs(t *testing.T) {
	s, st, _ := setup(t, true)
	ctx := context.Background()

	// No config yet: a Composio-managed OAuth2 one is created and cached.
	_, err := s.Connect(ctx, team, "notion", admin, true)
	require.NoError(t, err)
	_, err = s.Connect(ctx, team, "notion", admin, true)
	require.NoError(t, err)
	assert.Equal(t, 1, st.count("POST /auth_configs"))

	// No managed OAuth2: the operator must create a config.
	_, err = s.Connect(ctx, team, "twitter", admin, true)
	require.ErrorIs(t, err, ErrNoAuthConfig)

	// A managed config that is not OAuth2 is deleted again.
	st.createdScheme = "API_KEY"
	_, err = s.Connect(ctx, team, "github", admin, true)
	require.ErrorIs(t, err, ErrNoAuthConfig)
	assert.Equal(t, 1, st.count("DELETE /auth_configs/ac_github"))
}

func TestListSyncAndDelete(t *testing.T) {
	s, st, db := setup(t, true)
	ctx := context.Background()
	activate := func(user, app string) string {
		u, err := s.Connect(ctx, team, app, user, true)
		require.NoError(t, err)
		acc := accountOf(u)
		st.set(acc, map[string]any{"status": "ACTIVE", "word_id": app + "-" + user})
		_, err = s.Complete(ctx, user, acc, true)
		require.NoError(t, err)
		return acc
	}
	mine := activate(member, "gmail")
	theirs := activate(other, "gmail")
	shared := activate(admin, "github")
	// The callback never came back, but the account is ACTIVE at Composio.
	u, err := s.Connect(ctx, team, "notion", admin, true)
	require.NoError(t, err)
	healed := accountOf(u)
	st.set(healed, map[string]any{"status": "ACTIVE"})
	// A personal attempt someone else may have consented to: only its
	// initiator's Complete binds it.
	u, err = s.Connect(ctx, team, "outlook", member, true)
	require.NoError(t, err)
	unbound := accountOf(u)
	st.set(unbound, map[string]any{"status": "ACTIVE"})
	// Abandoned and failed: dropped by the sync.
	u, err = s.Connect(ctx, team, "linear", admin, true)
	require.NoError(t, err)
	failed := accountOf(u)
	st.set(failed, map[string]any{"status": "FAILED"})
	// Revoked at the provider.
	st.set(theirs, map[string]any{"status": "REVOKED"})

	page, err := s.List(ctx, team, member)
	require.NoError(t, err)
	assert.True(t, page.Enabled)
	assert.Len(t, page.Apps, len(apps))
	assert.Equal(t, "gmail", page.Apps[0].App, "user-level apps first")
	assert.Contains(t, page.Categories, "Social Media")
	visible := map[string]string{}
	for _, a := range page.Apps {
		assert.NotNil(t, a.Links)
		for _, l := range a.Links {
			visible[l.ConnectedAccountID] = l.Status
		}
	}
	assert.Equal(t, map[string]string{mine: "active", shared: "active", healed: "active"}, visible,
		"other members' personal accounts stay hidden")
	assert.Nil(t, linkOf(t, db, failed))
	assert.Equal(t, models.LinkStatusPending, linkOf(t, db, unbound).Status)
	assert.Equal(t, "revoked", linkOf(t, db, theirs).Status, "the sync heals everyone's statuses")

	active, err := s.ActiveLinks(ctx, team, member)
	require.NoError(t, err)
	assert.Len(t, active, 3)

	// Unlinking: team-level needs an admin; personal ones their owner.
	requireKey(t, s.Delete(ctx, team, linkOf(t, db, shared).ID, member, true), http.StatusForbidden, "LinkForbidden")
	requireKey(t, s.Delete(ctx, team, linkOf(t, db, theirs).ID, member, true), http.StatusForbidden, "LinkForbidden")
	require.NoError(t, s.Delete(ctx, team, linkOf(t, db, mine).ID, member, true))
	require.NoError(t, s.Delete(ctx, team, linkOf(t, db, theirs).ID, admin, true))
	requireKey(t, s.Delete(ctx, "t2", linkOf(t, db, shared).ID, admin, true), http.StatusNotFound, "LinkNotFound")
	assert.Equal(t, 1, st.count("DELETE /connected_accounts/"+mine))

	active, err = s.ActiveLinks(ctx, team, member)
	require.NoError(t, err)
	assert.Len(t, active, 2, "local changes invalidate the active links cache")
}

func TestUnconfigured(t *testing.T) {
	s, _, _ := setup(t, false)
	ctx := context.Background()
	_, err := s.Connect(ctx, team, "gmail", member, true)
	requireKey(t, err, http.StatusBadRequest, "ComposioNotConfigured")
	_, err = s.Complete(ctx, member, "ca_x", true)
	requireKey(t, err, http.StatusBadRequest, "InvalidLink")
	page, err := s.List(ctx, team, member)
	require.NoError(t, err)
	assert.False(t, page.Enabled)
	assert.Len(t, page.Apps, len(apps))
	assert.False(t, s.toolset.IsAvailable(s.env))
	sc := leadScope(s.env, member)
	text, err := s.PromptSection(ctx, sc)
	require.NoError(t, err)
	assert.Empty(t, text)
}

func leadScope(env *tool.Env, user string) *tool.Scope {
	tm := team
	return &tool.Scope{Agent: &models.Agent{ID: "team-" + tm, TeamID: &tm}, TeamID: tm, UserID: user,
		ChatID: "c1", Entrypoint: models.AuthorWeb, IsOwnTeam: true, Env: env}
}

func TestLeadToolsAndPrompt(t *testing.T) {
	s, st, _ := setup(t, true)
	ctx := context.Background()
	remote := mcptestServer(t)
	st.mcpURL = remote.URL

	activate := func(user, app string, label string) string {
		u, err := s.Connect(ctx, team, app, user, true)
		require.NoError(t, err)
		acc := accountOf(u)
		st.set(acc, map[string]any{"status": "ACTIVE", "state": map[string]any{"val": map[string]any{"login": label}}})
		_, err = s.Complete(ctx, user, acc, true)
		require.NoError(t, err)
		return acc
	}

	// Nothing linked: no tools, but the prompt tells how to link.
	tools, err := s.resolve(ctx, leadScope(s.env, member))
	require.NoError(t, err)
	assert.Empty(t, tools)
	text, err := s.PromptSection(ctx, leadScope(s.env, member))
	require.NoError(t, err)
	assert.Contains(t, text, "### Links")
	assert.Contains(t, text, "https://app.example/t/t1/links")
	assert.Contains(t, text, "- (none yet)")

	gh := activate(admin, "github", "octocat")
	gm := activate(member, "gmail", "member@example.com")

	sc := leadScope(s.env, member)
	text, err = s.PromptSection(ctx, sc)
	require.NoError(t, err)
	assert.Contains(t, text, "- GitHub (team account): octocat")
	assert.Contains(t, text, "- Gmail (current user's account): member@example.com")
	assert.NotContains(t, text, "(none yet)")

	tools, err = s.resolve(ctx, sc)
	require.NoError(t, err)
	require.Len(t, tools, 1)
	assert.Equal(t, "COMPOSIO_SEARCH_TOOLS", tools[0].Name)
	assert.True(t, tools[0].TeamOnly)
	require.Equal(t, 1, st.sessionCount())
	body := st.sessions[0]
	assert.Equal(t, "team-t1", body["user_id"])
	assert.Equal(t, map[string]any{"enable": false}, body["manage_connections"])
	assert.Equal(t, map[string]any{"github": []any{gh}, "gmail": []any{gm}}, body["connected_accounts"])

	callCtx := tool.WithScope(ctx, sc)
	out, isErr, err := tooltest.Call(callCtx, tools[0], map[string]any{"query": "star a repo"})
	require.NoError(t, err)
	assert.False(t, isErr)
	assert.Equal(t, "found: star a repo", out)
	for _, h := range remote.Headers() {
		assert.Equal(t, "ck", h.Get("x-api-key"))
	}

	// Cached per pinned account set: the same user reuses the session; a
	// member without personal links gets a session of team accounts only,
	// and the admin (same visible set) shares it.
	_, err = s.resolve(ctx, sc)
	require.NoError(t, err)
	assert.Equal(t, 1, st.sessionCount())
	_, err = s.resolve(ctx, leadScope(s.env, other))
	require.NoError(t, err)
	_, err = s.resolve(ctx, leadScope(s.env, admin))
	require.NoError(t, err)
	assert.Equal(t, 2, st.sessionCount())
	assert.Equal(t, map[string]any{"github": []any{gh}}, st.sessions[1]["connected_accounts"])

	// Only the lead gets them.
	tm := team
	notLead := &tool.Scope{Agent: &models.Agent{ID: "agent1", TeamID: &tm}, TeamID: tm, UserID: member, Env: s.env}
	tools, err = s.resolve(ctx, notLead)
	require.NoError(t, err)
	assert.Empty(t, tools)
	text, err = s.PromptSection(ctx, notLead)
	require.NoError(t, err)
	assert.Empty(t, text)
}

func TestLabels(t *testing.T) {
	a := account{State: json.RawMessage(`{"val":{"access_token":"x","screen_name":"jack","email":""}}`)}
	assert.Equal(t, "jack", *a.label())
	a = account{State: json.RawMessage(`{"val":"opaque"}`), WordID: "bright-fox"}
	assert.Equal(t, "bright-fox", *a.label())
	assert.Nil(t, (&account{WordID: 7}).label())
}

// mcptestServer fakes a Composio session's hosted MCP endpoint.
func mcptestServer(t *testing.T) *mcptest.Server {
	return mcptest.New(t, mcptest.Options{}, mcptest.Tool{
		Name: "COMPOSIO_SEARCH_TOOLS", Description: "Search actions of the linked apps.",
		Schema: `{"type":"object","properties":{"query":{"type":"string"}},"required":["query"]}`,
		Run:    func(args map[string]any) (string, bool) { return fmt.Sprintf("found: %v", args["query"]), false },
	})
}

// requireKey asserts err is the API error status/key.
func requireKey(t *testing.T, err error, status int, key string) {
	t.Helper()
	x, ok := xerr.As(err)
	require.True(t, ok, "not an API error: %v", err)
	assert.Equal(t, status, x.StatusCode())
	assert.Equal(t, key, x.Key)
}
