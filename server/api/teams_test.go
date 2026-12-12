package api

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"gorm.io/gorm"

	"github.com/crestalnetwork/intentkit/server/config"
	"github.com/crestalnetwork/intentkit/server/credit"
	"github.com/crestalnetwork/intentkit/server/engine"
	"github.com/crestalnetwork/intentkit/server/internal/fakellm"
	"github.com/crestalnetwork/intentkit/server/internal/testdb"
	"github.com/crestalnetwork/intentkit/server/llm"
	"github.com/crestalnetwork/intentkit/server/models"
	"github.com/crestalnetwork/intentkit/server/skills"
	"github.com/crestalnetwork/intentkit/server/tool"
)

const testJWTSecret = "test-secret-with-enough-length-for-hs256"

// teamServer is a team-mode API with Supabase HS256 tokens.
type teamServer struct {
	t    *testing.T
	base string
	db   *gorm.DB
	env  *tool.Env
}

func newTeamServer(t *testing.T) *teamServer {
	return newTeamServerHTTP(t, http.DefaultClient)
}

// newTeamServerHTTP serves model providers (BYOK clients, key checks)
// through hc.
func newTeamServerHTTP(t *testing.T, hc *http.Client) *teamServer {
	t.Helper()
	db := testdb.New(t)
	info := &llm.ModelInfo{ID: "fake", Name: "Fake", Provider: llm.ProviderOpenRouter,
		ContextLength: 100_000, OutputLength: 1000, Enabled: true, TimeoutSeconds: 60}
	reg, err := llm.NewRegistry(&config.LLM{}, llm.NewCatalog([]*llm.ModelInfo{info}), hc)
	require.NoError(t, err)
	reg.Override(info, &fakellm.Model{})
	env := &tool.Env{
		Config: &config.Config{MaxConcurrentRuns: 4, MaxSteps: 5, AppBaseURL: "https://app.test/",
			Auth: config.Auth{SupabaseJWTSecret: testJWTSecret}},
		DB:       db,
		HTTP:     hc,
		Guarded:  http.DefaultClient,
		LLM:      reg,
		Settings: models.NewSettings(db),
		Log:      zap.NewNop(),
	}
	eng := engine.New(engine.Options{Env: env, Billing: credit.New(env)})
	h, err := New(Options{Env: env, Engine: eng, Mode: ModeTeam})
	require.NoError(t, err)
	srv := httptest.NewServer(h)
	t.Cleanup(func() { srv.Close(); eng.Wait() })
	return &teamServer{t: t, base: srv.URL, db: db, env: env}
}

func token(t *testing.T, sub string) string {
	t.Helper()
	tok, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.RegisteredClaims{
		Subject:   sub,
		Audience:  jwt.ClaimStrings{"authenticated"},
		ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour)),
	}).SignedString([]byte(testJWTSecret))
	require.NoError(t, err)
	return tok
}

// as sends a JSON request as user (anonymous when ""), decoding the
// response into out; it returns the status code.
func (ts *teamServer) as(user, method, path string, body, out any) int {
	ts.t.Helper()
	var r io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		require.NoError(ts.t, err)
		r = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, ts.base+path, r)
	require.NoError(ts.t, err)
	req.Header.Set("Content-Type", "application/json")
	if user != "" {
		req.Header.Set("Authorization", "Bearer "+token(ts.t, user))
	}
	resp, err := http.DefaultClient.Do(req)
	require.NoError(ts.t, err)
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(resp.Body)
	require.NoError(ts.t, err)
	if out != nil && len(data) > 0 {
		require.NoError(ts.t, json.Unmarshal(data, out), string(data))
	}
	return resp.StatusCode
}

func (ts *teamServer) setPlan(team, plan string) {
	require.NoError(ts.t, ts.db.Exec("UPDATE teams SET plan = ? WHERE id = ?", plan, team).Error)
}

// join creates an invite as inviter and joins it as user.
func (ts *teamServer) join(inviter, team, user, role string) {
	ts.t.Helper()
	var inv models.TeamInvite
	require.Equal(ts.t, http.StatusCreated, ts.as(inviter, http.MethodPost, "/teams/"+team+"/invite", map[string]any{"role": role}, &inv))
	require.Equal(ts.t, http.StatusOK, ts.as(user, http.MethodPost, "/teams/join", map[string]string{"code": inv.Code}, nil))
}

func TestTeamMembership(t *testing.T) {
	ts := newTeamServer(t)
	var e apiError

	assert.Equal(t, http.StatusUnauthorized, ts.as("", http.MethodPost, "/teams", map[string]string{"id": "acme", "name": "Acme"}, nil))
	assert.Equal(t, http.StatusUnprocessableEntity, ts.as("alice", http.MethodPost, "/teams", map[string]string{"id": "Ac", "name": "Acme"}, &e))

	var team map[string]any
	require.Equal(t, http.StatusCreated, ts.as("alice", http.MethodPost, "/teams", map[string]string{"id": "acme", "name": "Acme"}, &team))
	assert.Equal(t, "acme", team["id"])
	assert.Equal(t, "none", team["plan"])
	assert.Equal(t, "No Plan", team["plan_name"])
	assert.EqualValues(t, 1, team["plan_seats"])
	assert.Nil(t, team["role"])
	assert.NotContains(t, team, "lead_agent")

	assert.Equal(t, http.StatusBadRequest, ts.as("bob", http.MethodPost, "/teams", map[string]string{"id": "acme", "name": "Again"}, &e))
	assert.Equal(t, apiError{Error: "TeamCreateFailed", Msg: "Team ID is already taken"}, e)

	var mine []map[string]any
	require.Equal(t, http.StatusOK, ts.as("alice", http.MethodGet, "/user/teams", nil, &mine))
	require.Len(t, mine, 1)
	assert.Equal(t, "owner", mine[0]["role"])

	// Outsiders and members are refused by role.
	assert.Equal(t, http.StatusForbidden, ts.as("bob", http.MethodGet, "/teams/acme/members", nil, &e))
	assert.Equal(t, "NotTeamMember", e.Error)

	var inv models.TeamInvite
	require.Equal(t, http.StatusCreated, ts.as("alice", http.MethodPost, "/teams/acme/invite", map[string]any{"max_uses": 5}, &inv))
	assert.Len(t, inv.Code, 12)
	assert.Equal(t, models.RoleMember, inv.Role)
	assert.Equal(t, http.StatusBadRequest, ts.as("alice", http.MethodPost, "/teams/acme/invite", map[string]any{"role": "owner"}, &e))
	assert.Equal(t, "InviteCreateFailed", e.Error)
	assert.Equal(t, http.StatusUnprocessableEntity, ts.as("alice", http.MethodPost, "/teams/acme/invite", map[string]any{"role": "boss"}, &e))

	// No plan means one seat.
	assert.Equal(t, http.StatusBadRequest, ts.as("bob", http.MethodPost, "/teams/join", map[string]string{"code": inv.Code}, &e))
	assert.Equal(t, "JoinTeamFailed", e.Error)
	assert.Contains(t, e.Msg, "maximum number of seats (1)")
	ts.setPlan("acme", models.PlanPro)

	require.Equal(t, http.StatusOK, ts.as("bob", http.MethodPost, "/teams/join", map[string]string{"code": inv.Code}, &team))
	assert.Equal(t, "acme", team["id"])
	assert.Equal(t, http.StatusBadRequest, ts.as("bob", http.MethodPost, "/teams/join", map[string]string{"code": inv.Code}, &e))
	assert.Equal(t, "User is already a member of this team", e.Msg)
	assert.Equal(t, http.StatusBadRequest, ts.as("bob", http.MethodPost, "/teams/join", map[string]string{"code": "nope"}, &e))
	assert.Equal(t, "Invalid invite code", e.Msg)

	var members []map[string]any
	require.Equal(t, http.StatusOK, ts.as("bob", http.MethodGet, "/teams/acme/members", nil, &members))
	require.Len(t, members, 2)
	assert.Equal(t, "alice", members[0]["user_id"])
	assert.Equal(t, "owner", members[0]["role"])

	// Members can't administer.
	assert.Equal(t, http.StatusForbidden, ts.as("bob", http.MethodPost, "/teams/acme/invite", map[string]any{}, &e))
	assert.Equal(t, "NotTeamAdmin", e.Error)
	assert.Equal(t, http.StatusForbidden, ts.as("bob", http.MethodPatch, "/teams/acme", map[string]any{"name": "X"}, nil))

	require.Equal(t, http.StatusOK, ts.as("alice", http.MethodPatch, "/teams/acme", map[string]any{"name": "Acme Inc"}, &team))
	assert.Equal(t, "Acme Inc", team["name"])
	assert.Equal(t, http.StatusBadRequest, ts.as("alice", http.MethodPatch, "/teams/acme", map[string]any{}, &e))
	assert.Equal(t, "TeamUpdateFailed", e.Error)

	// Admins can't remove admins; owners can.
	ts.join("alice", "acme", "carol", models.RoleAdmin)
	ts.setPlan("acme", models.PlanMax)
	ts.join("alice", "acme", "dave", models.RoleAdmin)
	assert.Equal(t, http.StatusForbidden, ts.as("carol", http.MethodDelete, "/teams/acme/members/dave", nil, &e))
	assert.Equal(t, "InsufficientRole", e.Error)
	assert.Equal(t, http.StatusForbidden, ts.as("carol", http.MethodDelete, "/teams/acme/members/alice", nil, &e))
	require.Equal(t, http.StatusOK, ts.as("carol", http.MethodDelete, "/teams/acme/members/bob", nil, nil))
	assert.Equal(t, http.StatusForbidden, ts.as("bob", http.MethodGet, "/teams/acme/members", nil, nil), "removed member lost access")
	require.Equal(t, http.StatusOK, ts.as("alice", http.MethodDelete, "/teams/acme/members/dave", nil, nil))
	assert.Equal(t, http.StatusBadRequest, ts.as("alice", http.MethodDelete, "/teams/acme/members/alice", nil, &e))
	assert.Equal(t, "RemoveMemberFailed", e.Error)
	assert.Equal(t, http.StatusBadRequest, ts.as("alice", http.MethodDelete, "/teams/acme/members/ghost", nil, &e))
	assert.Equal(t, "Member not found", e.Msg)

	// The owner can't leave until ownership is transferred.
	assert.Equal(t, http.StatusBadRequest, ts.as("alice", http.MethodPost, "/teams/acme/leave", nil, &e))
	assert.Equal(t, "OwnerCannotLeave", e.Error)
	assert.Equal(t, http.StatusForbidden, ts.as("carol", http.MethodPost, "/teams/acme/transfer-ownership", map[string]string{"user_id": "alice"}, &e))
	assert.Equal(t, apiError{Error: "InsufficientRole", Msg: "Only the team owner can transfer ownership"}, e)
	assert.Equal(t, http.StatusBadRequest, ts.as("alice", http.MethodPost, "/teams/acme/transfer-ownership", map[string]string{"user_id": "ghost"}, &e))
	assert.Equal(t, "TransferOwnershipFailed", e.Error)
	require.Equal(t, http.StatusOK, ts.as("alice", http.MethodPost, "/teams/acme/transfer-ownership", map[string]string{"user_id": "carol"}, nil))
	roles := map[string]string{}
	require.Equal(t, http.StatusOK, ts.as("carol", http.MethodGet, "/teams/acme/members", nil, &members))
	for _, m := range members {
		roles[m["user_id"].(string)] = m["role"].(string)
	}
	assert.Equal(t, map[string]string{"alice": "admin", "carol": "owner"}, roles)
	require.Equal(t, http.StatusOK, ts.as("alice", http.MethodPost, "/teams/acme/leave", nil, nil))
	require.Equal(t, http.StatusOK, ts.as("alice", http.MethodGet, "/user/teams", nil, &mine))
	assert.Empty(t, mine)

	// Default channel.
	var ch map[string]any
	require.Equal(t, http.StatusOK, ts.as("carol", http.MethodGet, "/teams/acme/channel/default", nil, &ch))
	assert.Nil(t, ch["default_channel"])
	assert.Equal(t, http.StatusBadRequest, ts.as("carol", http.MethodPut, "/teams/acme/channel/default", map[string]string{"channel_type": "telegram"}, &e))
	assert.Equal(t, "InvalidDefaultChannel", e.Error)
}

func TestInviteLimits(t *testing.T) {
	ts := newTeamServer(t)
	require.Equal(t, http.StatusCreated, ts.as("alice", http.MethodPost, "/teams", map[string]string{"id": "lim", "name": "Lim"}, nil))
	ts.setPlan("lim", models.PlanMax)
	var inv models.TeamInvite
	require.Equal(t, http.StatusCreated, ts.as("alice", http.MethodPost, "/teams/lim/invite", map[string]any{"max_uses": 1}, &inv))
	require.Equal(t, http.StatusOK, ts.as("bob", http.MethodPost, "/teams/join", map[string]string{"code": inv.Code}, nil))
	var e apiError
	assert.Equal(t, http.StatusBadRequest, ts.as("carol", http.MethodPost, "/teams/join", map[string]string{"code": inv.Code}, &e))
	assert.Equal(t, "Invite has reached maximum uses", e.Msg)

	past := time.Now().Add(-time.Hour).UTC().Format("2006-01-02T15:04:05")
	require.Equal(t, http.StatusCreated, ts.as("alice", http.MethodPost, "/teams/lim/invite", map[string]any{"expires_at": past}, &inv))
	assert.Equal(t, http.StatusBadRequest, ts.as("carol", http.MethodPost, "/teams/join", map[string]string{"code": inv.Code}, &e))
	assert.Equal(t, "Invite has expired", e.Msg)
}

func TestUserProfile(t *testing.T) {
	ts := newTeamServer(t)
	var u models.User
	require.Equal(t, http.StatusOK, ts.as("alice", http.MethodGet, "/user", nil, &u))
	assert.Equal(t, "alice", u.ID)
	require.Equal(t, http.StatusOK, ts.as("alice", http.MethodPatch, "/user/profile", map[string]string{"name": "Alice", "avatar": "a.png"}, &u))
	assert.Equal(t, "Alice", *u.Name)
	require.Equal(t, http.StatusOK, ts.as("alice", http.MethodPatch, "/user/profile", map[string]string{"avatar": ""}, &u))
	assert.Nil(t, u.Avatar)
	assert.Equal(t, "Alice", *u.Name)
	var e apiError
	assert.Equal(t, http.StatusBadRequest, ts.as("alice", http.MethodPatch, "/user/profile", map[string]string{}, &e))
	assert.Equal(t, "NoFieldsToUpdate", e.Error)
	var linked map[string]any
	require.Equal(t, http.StatusOK, ts.as("alice", http.MethodGet, "/user/linked-accounts", nil, &linked))
	assert.Equal(t, map[string]any{"google": nil, "evm": nil}, linked)
}

// createAgent inserts a team agent; public makes it published.
func (ts *teamServer) createAgent(owner, team, id string, public bool) {
	ts.t.Helper()
	require.Equal(ts.t, http.StatusCreated, ts.as(owner, http.MethodPost, "/teams/"+team+"/agents",
		map[string]any{"id": id, "name": strings.ToUpper(id)}, nil))
	if public {
		require.NoError(ts.t, ts.db.Model(&models.Agent{}).Where("id = ?", id).Update("visibility", models.VisibilityPublic).Error)
	}
}

func TestFeedsAndSubscriptions(t *testing.T) {
	ts := newTeamServer(t)
	ctx := context.Background()
	for _, team := range []string{"alpha", "beta"} {
		require.Equal(t, http.StatusCreated, ts.as(team+"-owner", http.MethodPost, "/teams", map[string]string{"id": team, "name": team}, nil))
	}
	ts.createAgent("alpha-owner", "alpha", "pub", true)
	ts.createAgent("alpha-owner", "alpha", "priv", false)

	var e apiError
	// Beta can follow alpha's public agent only.
	assert.Equal(t, http.StatusForbidden, ts.as("beta-owner", http.MethodPost, "/teams/beta/subscriptions/priv", nil, &e))
	assert.Equal(t, http.StatusNotFound, ts.as("beta-owner", http.MethodPost, "/teams/beta/subscriptions/ghost", nil, &e))
	var sub models.TeamSubscription
	require.Equal(t, http.StatusCreated, ts.as("beta-owner", http.MethodPost, "/teams/beta/subscriptions/pub", nil, &sub))
	assert.Equal(t, "pub", sub.AgentID)
	require.Equal(t, http.StatusCreated, ts.as("beta-owner", http.MethodPost, "/teams/beta/subscriptions/pub", nil, &sub), "idempotent")
	var subs []models.TeamSubscription
	require.Equal(t, http.StatusOK, ts.as("beta-owner", http.MethodGet, "/teams/beta/subscriptions", nil, &subs))
	require.Len(t, subs, 1)

	base := time.Now().UTC().Truncate(time.Second)
	for i := range 5 {
		_, err := models.CreateActivity(ctx, ts.db, &models.AgentActivity{AgentID: "pub", Text: "act", CreatedAt: base.Add(time.Duration(i) * time.Second)})
		require.NoError(t, err)
	}
	require.NoError(t, models.CreatePost(ctx, ts.db, &models.AgentPost{AgentID: "pub", Title: "Hello", Markdown: strings.Repeat("x", 600), Slug: new("hello")}))
	_, err := models.CreateActivity(ctx, ts.db, &models.AgentActivity{AgentID: "priv", Text: "secret"})
	require.NoError(t, err)

	// Paging through the feed with the cursor.
	type actPage struct {
		Items []struct {
			ID        string  `json:"id"`
			AgentID   string  `json:"agent_id"`
			AgentName *string `json:"agent_name"`
		} `json:"items"`
		NextCursor *string `json:"next_cursor"`
	}
	var page actPage
	require.Equal(t, http.StatusOK, ts.as("beta-owner", http.MethodGet, "/teams/beta/feed/activities?limit=3", nil, &page))
	require.Len(t, page.Items, 3)
	require.NotNil(t, page.NextCursor)
	assert.Equal(t, "PUB", *page.Items[0].AgentName)
	seen := map[string]bool{}
	for _, it := range page.Items {
		seen[it.ID] = true
	}
	require.Equal(t, http.StatusOK, ts.as("beta-owner", http.MethodGet, "/teams/beta/feed/activities?limit=3&cursor="+url.QueryEscape(*page.NextCursor), nil, &page))
	require.Len(t, page.Items, 2)
	assert.Nil(t, page.NextCursor)
	for _, it := range page.Items {
		assert.False(t, seen[it.ID])
	}
	assert.Equal(t, http.StatusBadRequest, ts.as("beta-owner", http.MethodGet, "/teams/beta/feed/activities?cursor=bad", nil, &e))
	assert.Equal(t, "InvalidCursor", e.Error)

	var posts struct {
		Items []map[string]any `json:"items"`
	}
	require.Equal(t, http.StatusOK, ts.as("beta-owner", http.MethodGet, "/teams/beta/feed/posts", nil, &posts))
	require.Len(t, posts.Items, 1)
	assert.Len(t, posts.Items[0]["excerpt"], 500, "excerpt falls back to the markdown head")
	assert.Equal(t, []any{}, posts.Items[0]["tags"])
	assert.NotContains(t, posts.Items[0], "markdown")
	postID := posts.Items[0]["id"].(string)

	// The public feed has the public agent's content only.
	require.Equal(t, http.StatusOK, ts.as("", http.MethodGet, "/public/timeline?limit=100", nil, &page))
	assert.Len(t, page.Items, 5)
	var post map[string]any
	require.Equal(t, http.StatusOK, ts.as("", http.MethodGet, "/public/posts/"+postID, nil, &post))
	assert.Equal(t, "PUB", post["agent_name"])

	// Agent content lists: own and public agents only.
	var acts []map[string]any
	require.Equal(t, http.StatusOK, ts.as("beta-owner", http.MethodGet, "/teams/beta/agents/pub/activities", nil, &acts))
	assert.Len(t, acts, 5)
	assert.Equal(t, http.StatusNotFound, ts.as("beta-owner", http.MethodGet, "/teams/beta/agents/priv/activities", nil, &e))
	require.Equal(t, http.StatusOK, ts.as("alpha-owner", http.MethodGet, "/teams/alpha/agents/priv/activities", nil, &acts))
	assert.Len(t, acts, 1)
	require.Equal(t, http.StatusOK, ts.as("beta-owner", http.MethodGet, "/teams/beta/posts/"+postID, nil, &post))
	assert.Equal(t, strings.Repeat("x", 600), post["markdown"])
	assert.Equal(t, http.StatusOK, ts.as("beta-owner", http.MethodGet, "/teams/beta/posts/"+postID+"/pdf", nil, nil))

	// Unpublishing hides the agent's content from other teams and the
	// public feed.
	require.NoError(t, ts.db.Model(&models.Agent{}).Where("id = ?", "pub").Update("visibility", models.VisibilityPrivate).Error)
	require.Equal(t, http.StatusOK, ts.as("beta-owner", http.MethodGet, "/teams/beta/feed/activities", nil, &page))
	assert.Empty(t, page.Items)
	assert.Equal(t, http.StatusNotFound, ts.as("beta-owner", http.MethodGet, "/teams/beta/posts/"+postID, nil, nil))
	assert.Equal(t, http.StatusNotFound, ts.as("", http.MethodGet, "/public/posts/"+postID, nil, nil))
	require.Equal(t, http.StatusOK, ts.as("", http.MethodGet, "/public/timeline", nil, &page))
	assert.Empty(t, page.Items)
	require.NoError(t, ts.db.Model(&models.Agent{}).Where("id = ?", "pub").Update("visibility", models.VisibilityPublic).Error)

	var pubAgents []map[string]any
	require.Equal(t, http.StatusOK, ts.as("", http.MethodGet, "/public/agents", nil, &pubAgents))
	require.Len(t, pubAgents, 1)
	assert.NotContains(t, pubAgents[0], "system_prompt")

	// Unsubscribing clears the agent from the feed.
	require.Equal(t, http.StatusNoContent, ts.as("beta-owner", http.MethodDelete, "/teams/beta/subscriptions/pub", nil, nil))
	require.Equal(t, http.StatusOK, ts.as("beta-owner", http.MethodGet, "/teams/beta/feed/activities", nil, &page))
	assert.Empty(t, page.Items)
}

func TestShareLinks(t *testing.T) {
	ts := newTeamServer(t)
	ctx := context.Background()
	require.Equal(t, http.StatusCreated, ts.as("alice", http.MethodPost, "/teams", map[string]string{"id": "acme", "name": "Acme"}, nil))
	ts.setPlan("acme", models.PlanPro)
	ts.join("alice", "acme", "bob", models.RoleMember)
	ts.createAgent("alice", "acme", "writer", false)

	post := &models.AgentPost{AgentID: "writer", Title: "T", Markdown: "body"}
	require.NoError(t, models.CreatePost(ctx, ts.db, post))

	type shareResp struct {
		ID         string    `json:"id"`
		URL        string    `json:"url"`
		TargetType string    `json:"target_type"`
		ExpiresAt  time.Time `json:"expires_at"`
	}
	var link shareResp
	require.Equal(t, http.StatusCreated, ts.as("bob", http.MethodPost, "/teams/acme/share-links",
		map[string]string{"target_type": "post", "target_id": post.ID}, &link))
	assert.Equal(t, "https://app.test/share/"+link.ID, link.URL)
	assert.WithinDuration(t, time.Now().Add(72*time.Hour), link.ExpiresAt, time.Minute)
	var again shareResp
	require.Equal(t, http.StatusCreated, ts.as("alice", http.MethodPost, "/teams/acme/share-links",
		map[string]string{"target_type": "post", "target_id": post.ID}, &again))
	assert.Equal(t, link.ID, again.ID, "a fresh link is reused")

	var view map[string]any
	require.Equal(t, http.StatusOK, ts.as("", http.MethodGet, "/public/share-links/"+link.ID, nil, &view))
	assert.Equal(t, "post", view["target_type"])
	assert.Equal(t, "body", view["post"].(map[string]any)["post"].(map[string]any)["markdown"])
	var views int
	require.NoError(t, ts.db.Raw("SELECT view_count FROM share_links WHERE id = ?", link.ID).Scan(&views).Error)
	assert.Equal(t, 1, views)
	assert.Equal(t, http.StatusOK, ts.as("", http.MethodGet, "/public/share-links/"+link.ID+"/pdf", nil, nil))

	// Chats: only the chat's owner may share it.
	var chat models.Chat
	require.Equal(t, http.StatusOK, ts.as("alice", http.MethodPost, "/teams/acme/agents/writer/chats", nil, &chat))
	uid := "alice"
	for _, m := range []models.ChatMessage{
		{AgentID: "writer", ChatID: chat.ID, UserID: &uid, AuthorID: uid, AuthorType: models.AuthorWeb, Message: "hi"},
		{AgentID: "writer", ChatID: chat.ID, AuthorID: "writer", AuthorType: models.AuthorTool, Message: "tool output"},
		{AgentID: "writer", ChatID: chat.ID, AuthorID: "writer", AuthorType: models.AuthorAgent, Message: "hello", Thinking: new("hmm")},
	} {
		require.NoError(t, models.InsertChatMessage(ctx, ts.db, &m))
	}
	var e apiError
	assert.Equal(t, http.StatusNotFound, ts.as("bob", http.MethodPost, "/teams/acme/share-links",
		map[string]string{"target_type": "chat", "target_id": chat.ID}, &e))
	assert.Equal(t, "Chat not found", e.Msg)
	assert.Equal(t, http.StatusUnprocessableEntity, ts.as("bob", http.MethodPost, "/teams/acme/share-links",
		map[string]string{"target_type": "agent", "target_id": chat.ID}, nil))
	require.Equal(t, http.StatusCreated, ts.as("alice", http.MethodPost, "/teams/acme/share-links",
		map[string]string{"target_type": "chat", "target_id": chat.ID}, &link))
	var shared struct {
		Post *any `json:"post"`
		Chat struct {
			Chat     map[string]any       `json:"chat"`
			Messages []models.ChatMessage `json:"messages"`
		} `json:"chat"`
	}
	require.Equal(t, http.StatusOK, ts.as("", http.MethodGet, "/public/share-links/"+link.ID, nil, &shared))
	assert.Nil(t, shared.Post)
	assert.Equal(t, chat.ID, shared.Chat.Chat["id"])
	assert.NotContains(t, shared.Chat.Chat, "user_id")
	require.Len(t, shared.Chat.Messages, 2)
	assert.Equal(t, "hi", shared.Chat.Messages[0].Message)
	assert.Nil(t, shared.Chat.Messages[1].Thinking)
	assert.Equal(t, http.StatusNotFound, ts.as("", http.MethodGet, "/public/share-links/"+link.ID+"/pdf", nil, nil))

	// Expired links are gone.
	require.NoError(t, ts.db.Exec("UPDATE share_links SET expires_at = now() - interval '1 minute'").Error)
	assert.Equal(t, http.StatusNotFound, ts.as("", http.MethodGet, "/public/share-links/"+link.ID, nil, &e))
	assert.Equal(t, "Share link not found or expired", e.Msg)
}

func TestTeamSkills(t *testing.T) {
	ts := newTeamServer(t)
	ctx := context.Background()
	require.Equal(t, http.StatusCreated, ts.as("alice", http.MethodPost, "/teams", map[string]string{"id": "acme", "name": "Acme"}, nil))
	ts.setPlan("acme", models.PlanPro)
	ts.join("alice", "acme", "bob", models.RoleMember)
	ts.join("alice", "acme", "carol", models.RoleMember)

	in := skills.Input{Description: "Weekly report", Content: "Do the report"}
	_, err := skills.Create(ctx, ts.db, "acme", "bob", "weekly-report", in)
	require.NoError(t, err)
	_, err = skills.Create(ctx, ts.db, "acme", "bob", "weekly-report", in)
	assert.ErrorContains(t, err, "already has a skill")
	_, err = skills.Create(ctx, ts.db, "acme", "bob", "Bad Name", in)
	assert.ErrorContains(t, err, "kebab-case")
	_, err = skills.Create(ctx, ts.db, "acme", "bob", "intentkit-help", in)
	assert.ErrorContains(t, err, "built-in system skill")
	_, err = skills.Create(ctx, ts.db, "acme", "bob", "standup", in)
	require.NoError(t, err)
	_, err = skills.Update(ctx, ts.db, "acme", "standup", "carol", skills.Patch{Description: new("Daily standup")})
	require.NoError(t, err)

	ts.createAgent("alice", "acme", "reporter", false)
	require.Equal(t, http.StatusOK, ts.as("alice", http.MethodPatch, "/teams/acme/agents/reporter",
		map[string]any{"skills": []string{"weekly-report"}}, nil))

	var list []map[string]any
	require.Equal(t, http.StatusOK, ts.as("carol", http.MethodGet, "/teams/acme/skills", nil, &list))
	require.Len(t, list, 2)
	assert.Equal(t, "standup", list[0]["name"])
	assert.Equal(t, "Daily standup", list[0]["description"])
	assert.NotContains(t, list[0], "content")
	assert.Equal(t, []any{}, list[0]["used_by"])
	assert.Equal(t, "reporter", list[1]["used_by"].([]any)[0].(map[string]any)["id"])

	var detail map[string]any
	require.Equal(t, http.StatusOK, ts.as("carol", http.MethodGet, "/teams/acme/skills/weekly-report", nil, &detail))
	assert.Equal(t, "Do the report", detail["content"])
	var e apiError
	assert.Equal(t, http.StatusNotFound, ts.as("carol", http.MethodGet, "/teams/acme/skills/ghost", nil, &e))
	assert.Equal(t, "SkillNotFound", e.Error)

	// Only the author or an admin deletes, and only unused skills.
	assert.Equal(t, http.StatusForbidden, ts.as("carol", http.MethodDelete, "/teams/acme/skills/standup", nil, &e))
	assert.Equal(t, "SkillDeleteForbidden", e.Error)
	assert.Equal(t, http.StatusConflict, ts.as("bob", http.MethodDelete, "/teams/acme/skills/weekly-report", nil, &e))
	assert.Equal(t, "SkillInUse", e.Error)
	assert.Contains(t, e.Msg, "REPORTER (reporter)")
	require.Equal(t, http.StatusNoContent, ts.as("bob", http.MethodDelete, "/teams/acme/skills/standup", nil, nil))
	require.Equal(t, http.StatusNoContent, ts.as("alice", http.MethodPut, "/teams/acme/agents/reporter/archive", nil, nil))
	require.Equal(t, http.StatusNoContent, ts.as("alice", http.MethodDelete, "/teams/acme/skills/weekly-report", nil, nil),
		"admins delete others' skills; archived agents don't count as users")
	require.Equal(t, http.StatusOK, ts.as("carol", http.MethodGet, "/teams/acme/skills", nil, &list))
	assert.Empty(t, list)
}

func TestTeamUsage(t *testing.T) {
	ts := newTeamServer(t)
	ctx := context.Background()
	require.Equal(t, http.StatusCreated, ts.as("alice", http.MethodPost, "/teams", map[string]string{"id": "acme", "name": "Acme"}, nil))

	var usage struct {
		Account    *models.CreditAccount `json:"account"`
		Events     []models.CreditEvent  `json:"events"`
		NextCursor *string               `json:"next_cursor"`
		HasMore    bool                  `json:"has_more"`
	}
	require.Equal(t, http.StatusOK, ts.as("alice", http.MethodGet, "/teams/acme/usage", nil, &usage))
	assert.Nil(t, usage.Account)
	assert.Empty(t, usage.Events)

	l := credit.NewLedger(ts.db, ts.env.Settings, true)
	for i := range 3 {
		_, err := l.Recharge(ctx, "acme", decimal.NewFromInt(100), "rc-"+string(rune('a'+i)), "test")
		require.NoError(t, err)
	}
	_, err := l.ExpenseMedia(ctx, "acme", "alice", "media-1", decimal.NewFromInt(5))
	require.NoError(t, err)

	require.Equal(t, http.StatusOK, ts.as("alice", http.MethodGet, "/teams/acme/usage?limit=2", nil, &usage))
	require.NotNil(t, usage.Account)
	assert.Equal(t, "acme", usage.Account.OwnerID)
	require.Len(t, usage.Events, 2)
	assert.True(t, usage.HasMore)
	require.NotNil(t, usage.NextCursor)
	assert.Equal(t, models.EventMedia, usage.Events[0].EventType, "newest first")
	require.Equal(t, http.StatusOK, ts.as("alice", http.MethodGet, "/teams/acme/usage?limit=2&cursor="+*usage.NextCursor, nil, &usage))
	assert.Len(t, usage.Events, 2)
	assert.False(t, usage.HasMore)

	require.Equal(t, http.StatusOK, ts.as("alice", http.MethodGet, "/teams/acme/usage?direction=expense", nil, &usage))
	assert.Len(t, usage.Events, 1)
	require.Equal(t, http.StatusOK, ts.as("alice", http.MethodGet, "/teams/acme/usage?event_type=recharge", nil, &usage))
	assert.Len(t, usage.Events, 3)
	assert.Equal(t, http.StatusUnprocessableEntity, ts.as("alice", http.MethodGet, "/teams/acme/usage?direction=up", nil, nil))
	assert.Equal(t, http.StatusForbidden, ts.as("bob", http.MethodGet, "/teams/acme/usage", nil, nil))
}

func TestLocalContent(t *testing.T) {
	c := newLocal(t, &fakellm.Model{})
	require.Equal(t, http.StatusCreated, c.do(http.MethodPost, "/agents", map[string]any{"id": "poster", "name": "Poster", "slug": "poster-slug"}, nil))
	var agents []map[string]any
	require.Equal(t, http.StatusOK, c.do(http.MethodGet, "/agents", nil, &agents))
	require.Len(t, agents, 1)

	// New agents start followed by their team.
	var subs []models.TeamSubscription
	require.Equal(t, http.StatusOK, c.do(http.MethodGet, "/subscriptions", nil, &subs))
	require.Len(t, subs, 1)
	assert.Equal(t, models.SystemID, subs[0].TeamID)
	require.Equal(t, http.StatusNoContent, c.do(http.MethodDelete, "/subscriptions/poster", nil, nil))
	require.Equal(t, http.StatusOK, c.do(http.MethodGet, "/subscriptions", nil, &subs))
	assert.Empty(t, subs)
	require.Equal(t, http.StatusCreated, c.do(http.MethodPost, "/subscriptions/poster", nil, nil))
	require.Equal(t, http.StatusOK, c.do(http.MethodGet, "/subscriptions", nil, &subs))
	require.Len(t, subs, 1)

	var acts, posts []map[string]any
	require.Equal(t, http.StatusOK, c.do(http.MethodGet, "/activities?limit=10", nil, &acts))
	assert.Empty(t, acts)
	require.Equal(t, http.StatusOK, c.do(http.MethodGet, "/agents/poster-slug/posts", nil, &posts))
	assert.Empty(t, posts)
	var e apiError
	assert.Equal(t, http.StatusOK, c.do(http.MethodGet, "/posts?limit=0", nil, &posts), "bad limits fall back to the default")
	assert.Equal(t, http.StatusNotFound, c.do(http.MethodGet, "/posts/ghost", nil, &e))
	assert.Equal(t, apiError{Error: "NotFound", Msg: "Post not found"}, e)
	assert.Equal(t, http.StatusNotFound, c.do(http.MethodGet, "/agents/poster/posts/slug/none", nil, &e))

	var skillList, memories []map[string]any
	require.Equal(t, http.StatusOK, c.do(http.MethodGet, "/skills", nil, &skillList))
	assert.Empty(t, skillList)
	require.Equal(t, http.StatusOK, c.do(http.MethodGet, "/memories", nil, &memories))
	assert.Empty(t, memories)
	var timeline map[string]any
	require.Equal(t, http.StatusOK, c.do(http.MethodGet, "/public/timeline", nil, &timeline))
	assert.Equal(t, []any{}, timeline["items"])
}

func TestTeamMemories(t *testing.T) {
	ts := newTeamServer(t)
	require.Equal(t, http.StatusCreated, ts.as("alice", http.MethodPost, "/teams", map[string]string{"id": "acme", "name": "Acme"}, nil))
	ts.createAgent("alice", "acme", "helper", false)
	require.NoError(t, ts.db.Exec(`UPDATE teams SET lead_agent = '{"name": "Boss"}' WHERE id = 'acme'`).Error)
	for _, r := range [][4]string{
		{"helper", models.MemoryScopeTeam, "acme", "team summary"},
		{models.LeadAgentID("acme"), models.MemoryScopeTeam, "acme", "lead summary"},
		{"helper", models.MemoryScopeUser, "alice", "alice summary"},
		{"helper", models.MemoryScopeUser, "bob", "bob summary"},
		{"helper", models.MemoryScopeTeam, "other", "other team"},
	} {
		require.NoError(t, ts.db.Exec(`INSERT INTO memory_summaries (id, agent_id, scope, scope_key, topic, summary)
			VALUES (?, ?, ?, ?, 'team_profile', ?)`, models.NewID(), r[0], r[1], r[2], r[3]).Error)
	}
	var rows []map[string]any
	require.Equal(t, http.StatusOK, ts.as("alice", http.MethodGet, "/teams/acme/memories", nil, &rows))
	got := map[string]any{}
	for _, r := range rows {
		got[r["summary"].(string)] = r["agent_name"]
	}
	assert.Equal(t, map[string]any{"team summary": "HELPER", "lead summary": "Boss", "alice summary": "HELPER"}, got)
	assert.Equal(t, "Team profile", rows[0]["topic_label"])
}

func TestTeamDoesNotExposeInternalRoutes(t *testing.T) {
	ts := newTeamServer(t)
	for _, path := range []string{"/core/execute", "/core/lead/execute", "/core/lead/channel-bind", "/core/stream"} {
		assert.Equal(t, http.StatusNotFound, ts.as("", http.MethodPost, path, nil, nil))
	}
}
