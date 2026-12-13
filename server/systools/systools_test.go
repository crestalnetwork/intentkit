package systools

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/crestalnetwork/intentkit/server/internal/testdb"
	"github.com/crestalnetwork/intentkit/server/models"
	"github.com/crestalnetwork/intentkit/server/tool"
	"github.com/crestalnetwork/intentkit/server/tool/tooltest"
)

// scopeCtx returns a web-chat context for agent in team1.
func scopeCtx(env *tool.Env, agent *models.Agent, ownTeam bool) (context.Context, *tool.Scope) {
	s := &tool.Scope{Agent: agent, TeamID: "team1", UserID: "user1", ChatID: "chat1",
		Entrypoint: models.AuthorWeb, IsOwnTeam: ownTeam, Env: env, RunStartedAt: time.Now()}
	return tool.WithScope(context.Background(), s), s
}

func teamAgent(id string) *models.Agent {
	team := "team1"
	return &models.Agent{ID: id, Model: "fake", TeamID: &team}
}

func TestSystemSkillsEmbedded(t *testing.T) {
	sk, ok := SystemSkills()["intentkit-help"]
	require.True(t, ok)
	assert.NotEmpty(t, sk.Description)
	assert.NotEmpty(t, sk.Sections)
	top, err := renderSkill(sk.Name, sk.Content, sk.Sections, "")
	require.NoError(t, err)
	assert.Contains(t, top, "## Sections")
	_, err = renderSkill(sk.Name, sk.Content, sk.Sections, "nope")
	assert.ErrorContains(t, err, "has no section `nope`")
}

func TestLoadSkill(t *testing.T) {
	env := tooltest.Env(t)
	env.DB = testdb.New(t)
	require.NoError(t, env.DB.Create(&models.TeamSkill{ID: "s1", TeamID: "team1", Name: "style", Description: "House style", Content: "Write tersely."}).Error)
	a := teamAgent("a1")
	a.Skills = models.NewJSONB([]string{"style", "intentkit-help"})
	ctx, s := scopeCtx(env, a, true)

	text, isErr, err := tooltest.Call(ctx, loadSkill, map[string]any{"name": "style"})
	require.NoError(t, err)
	assert.False(t, isErr)
	assert.Contains(t, text, `<skill name="style">`)
	assert.Contains(t, text, "Write tersely.")

	text, isErr, err = tooltest.Call(ctx, loadSkill, map[string]any{"name": "intentkit-help", "section": "agents"})
	require.NoError(t, err)
	assert.False(t, isErr)
	assert.Contains(t, text, `section="agents"`)

	text, isErr, err = tooltest.Call(ctx, loadSkill, map[string]any{"name": "other"})
	require.NoError(t, err)
	assert.True(t, isErr)
	assert.Contains(t, text, "Available skills: `style`, `intentkit-help`")

	section, err := skillsSection(ctx, s)
	require.NoError(t, err)
	assert.Contains(t, section, "- `style`: House style")
}

func TestTodos(t *testing.T) {
	env := tooltest.Env(t)
	env.DB = testdb.New(t)
	ctx, s := scopeCtx(env, teamAgent("a1"), true)

	text, isErr, err := tooltest.Call(ctx, writeTodos, map[string]any{"todos": []map[string]string{
		{"content": "first", "status": "in_progress"}, {"content": "second", "status": "bogus"},
	}})
	require.NoError(t, err)
	require.False(t, isErr)
	assert.Contains(t, text, "- [~] first\n- [ ] second")

	// The engine loads the list into the scope at run start.
	loadTodos := func() {
		st, err := models.GetThreadState(ctx, env.DB, "a1", "chat1")
		require.NoError(t, err)
		s.Todos = st.Todos.Data
	}
	loadTodos()
	section, err := todosSection(ctx, s)
	require.NoError(t, err)
	assert.Contains(t, section, "## Current Todo List")

	_, _, err = tooltest.Call(ctx, writeTodos, map[string]any{"todos": []map[string]string{{"content": "first", "status": "completed"}}})
	require.NoError(t, err)
	loadTodos()
	section, err = todosSection(ctx, s)
	require.NoError(t, err)
	assert.NotContains(t, section, "Current Todo List", "a finished list is dropped")
	st, err := models.GetThreadState(ctx, env.DB, "a1", "chat1")
	require.NoError(t, err)
	assert.Empty(t, st.Todos.Data)

	s.Entrypoint = models.AuthorTrigger
	section, err = todosSection(ctx, s)
	require.NoError(t, err)
	assert.Empty(t, section, "non-interactive runs get no todo guidance")
}

func TestPostsAndActivities(t *testing.T) {
	env := tooltest.Env(t)
	env.DB = testdb.New(t)
	env.Config.AppBaseURL = "https://app.example/"
	agent := teamAgent("a1")
	require.NoError(t, env.DB.Create(agent).Error)
	ctx, s := scopeCtx(env, agent, true)

	res, err := tooltest.Result(ctx, createPost, map[string]any{
		"title": "Hello", "markdown": "## Body", "excerpt": "Short", "tags": []string{" a ", "b", "", "c", "d"},
		"slug": strings.Repeat("word-", 20),
	})
	require.NoError(t, err)
	require.False(t, res.IsError, res.Content)
	var meta tool.Metadata
	require.NoError(t, json.Unmarshal([]byte(res.Metadata), &meta))
	require.Len(t, meta.Attachments, 1)
	assert.True(t, strings.HasPrefix(*meta.Attachments[0].URL, "https://app.example/post/"))

	posts, err := models.RecentPosts(ctx, env.DB, "a1", 10)
	require.NoError(t, err)
	require.Len(t, posts, 1)
	assert.Equal(t, []string{"a", "b", "c"}, []string(posts[0].Tags))
	assert.LessOrEqual(t, len(*posts[0].Slug), models.PostSlugMaxLength)
	assert.False(t, strings.HasSuffix(*posts[0].Slug, "-"))

	text, _, err := tooltest.Call(ctx, recentActivities, map[string]any{})
	require.NoError(t, err)
	assert.Contains(t, text, "Published a new post: Hello")
	assert.Contains(t, text, "Related Post ID: "+posts[0].ID)

	text, _, err = tooltest.Call(ctx, getPost, map[string]any{"post_id": posts[0].ID})
	require.NoError(t, err)
	assert.Contains(t, text, "## Body")

	// Another team's agent cannot read a private post.
	other := "team2"
	octx, _ := scopeCtx(env, &models.Agent{ID: "a2", Model: "fake", TeamID: &other}, true)
	text, _, err = tooltest.Call(octx, getPost, map[string]any{"post_id": posts[0].ID})
	require.NoError(t, err)
	assert.Contains(t, text, "not found")

	_, isErr, err := tooltest.Call(ctx, createActivity, map[string]any{"text": strings.Repeat("x", 281)})
	require.NoError(t, err)
	assert.True(t, isErr)

	guide, err := toolsGuideSection(ctx, s)
	require.NoError(t, err)
	assert.Contains(t, guide, "NEVER use create_post or create_activity")

	// Guests may read but not publish.
	gctx, gs := scopeCtx(env, teamAgent("a1"), false)
	text, isErr, err = tooltest.Call(gctx, createPost, map[string]any{"title": "x", "markdown": "x", "slug": "x", "excerpt": "x", "tags": []string{}})
	require.NoError(t, err)
	assert.True(t, isErr)
	assert.Contains(t, text, "own team")
	guide, err = toolsGuideSection(gctx, gs)
	require.NoError(t, err)
	assert.NotContains(t, guide, "create_post")
}

func TestTruncateSlug(t *testing.T) {
	assert.Equal(t, "short", truncateSlug("short"))
	long := strings.Repeat("abcdefghij-", 8)
	got := truncateSlug(long)
	assert.LessOrEqual(t, len(got), models.PostSlugMaxLength)
	assert.False(t, strings.HasSuffix(got, "-"))
	assert.Len(t, truncateSlug(strings.Repeat("a", 100)), models.PostSlugMaxLength)
}

func TestCallAgentChecks(t *testing.T) {
	env := tooltest.Env(t)
	env.DB = testdb.New(t)
	ctx, s := scopeCtx(env, teamAgent("caller"), true)

	_, err := CallAgent(ctx, "target", "hi", nil, "")
	assert.ErrorContains(t, err, "not available")

	var got tool.CallRequest
	s.Caller = callerFunc(func(_ context.Context, r tool.CallRequest) ([]models.ChatMessage, error) {
		got = r
		u := "https://img"
		return []models.ChatMessage{{AuthorType: models.AuthorAgent, Message: "done",
			Attachments: models.NewJSONB([]models.Attachment{{Type: models.AttachmentImage, URL: &u}})}}, nil
	})
	s.StartAttachments = []models.Attachment{{Type: models.AttachmentImage}}
	res, err := CallAgent(ctx, "target", "hi", nil, "")
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(got.ChatID, models.CallChatPrefix))
	assert.Len(t, got.Attachments, 1, "a fresh call forwards inbound media")
	assert.Contains(t, res.Text, "already been sent to the user")
	assert.Contains(t, res.Text, "1. [image] url=https://img")
	assert.Contains(t, res.Text, "[chat_id: "+got.ChatID+"]")

	// Resuming a thread this agent did not open is refused.
	_, err = CallAgent(ctx, "target", "again", nil, models.CallChatPrefix+"unknown")
	assert.ErrorContains(t, err, "is not a conversation you started")

	uid := "user1"
	require.NoError(t, models.InsertChatMessage(ctx, env.DB, &models.ChatMessage{AgentID: "target", ChatID: got.ChatID,
		UserID: &uid, AuthorID: "caller", AuthorType: models.AuthorInternal, Message: "hi"}))
	_, err = CallAgent(ctx, "target", "again", nil, got.ChatID)
	require.NoError(t, err)
	assert.Empty(t, got.Attachments, "a resumed call does not re-forward media")

	s.CallDepth = MaxCallDepth
	_, err = CallAgent(ctx, "target", "deep", nil, "")
	assert.ErrorContains(t, err, "recursion depth")
}

type callerFunc func(context.Context, tool.CallRequest) ([]models.ChatMessage, error)

func (f callerFunc) CallAgent(ctx context.Context, r tool.CallRequest) ([]models.ChatMessage, error) {
	return f(ctx, r)
}

func TestWebSearchFallsBackOnQuota(t *testing.T) {
	var tavilyHits, jinaHits atomic.Int32
	tavily := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		tavilyHits.Add(1)
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer tavily.Close()
	jina := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		jinaHits.Add(1)
		assert.Equal(t, "Bearer jk", r.Header.Get("Authorization"))
		_, _ = w.Write([]byte(`{"data":[{"title":"Go","url":"https://go.dev","description":"The Go language"},{"title":"x","url":""}]}`))
	}))
	defer jina.Close()
	oldT, oldJ := tavilyURL, jinaURL
	tavilyURL, jinaURL = tavily.URL, jina.URL
	defer func() { tavilyURL, jinaURL = oldT, oldJ }()

	env := tooltest.Env(t)
	env.Config.Tools.Tavily, env.Config.Tools.Jina = "tk", "jk"
	ctx, _ := scopeCtx(env, teamAgent("a1"), true)
	for range 3 {
		text, isErr, err := tooltest.Call(ctx, webSearch, map[string]any{"query": "golang"})
		require.NoError(t, err)
		require.False(t, isErr, text)
		assert.Equal(t, "Web search results for: 'golang'\n\n1. Go\nThe Go language\nSource: https://go.dev", text)
	}
	assert.EqualValues(t, 3, jinaHits.Load())
}

func TestReadWebpageDirectJSON(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()
	env := tooltest.Env(t)
	ctx, _ := scopeCtx(env, teamAgent("a1"), true)
	text, isErr, err := tooltest.Call(ctx, newWebpageReader(), map[string]any{"url": srv.URL})
	require.NoError(t, err)
	assert.False(t, isErr)
	assert.Equal(t, `{"ok":true}`, text)
}

func TestCurrentTime(t *testing.T) {
	env := tooltest.Env(t)
	ctx, _ := scopeCtx(env, teamAgent("a1"), true)
	text, isErr, err := tooltest.Call(ctx, currentTime, map[string]any{"timezone": "Asia/Shanghai"})
	require.NoError(t, err)
	assert.False(t, isErr)
	assert.Contains(t, text, "CST")
	_, isErr, err = tooltest.Call(ctx, currentTime, map[string]any{"timezone": "Mars/Base"})
	require.NoError(t, err)
	assert.True(t, isErr)
}

func TestCallAgentRejectsForeignPrivateAgent(t *testing.T) {
	env := tooltest.Env(t)
	env.DB = testdb.New(t)
	other := "team2"
	require.NoError(t, env.DB.Create(&models.Agent{ID: "foreign", Model: "fake", TeamID: &other}).Error)
	caller := teamAgent("caller")
	caller.SubAgents = models.NewJSONB([]string{"foreign"})
	ctx, s := scopeCtx(env, caller, true)
	s.Caller = callerFunc(func(context.Context, tool.CallRequest) ([]models.ChatMessage, error) {
		t.Fatal("must not call")
		return nil, nil
	})
	text, isErr, err := tooltest.Call(ctx, callAgent, map[string]any{"agent_id": "foreign", "message": "hi"})
	require.NoError(t, err)
	assert.True(t, isErr)
	assert.Contains(t, text, "not found")
}

func TestDropTeamSkills(t *testing.T) {
	put := func(team string) {
		teamCatalog.mu.Lock()
		teamCatalog.items[team] = teamCatalogItem{at: time.Now()}
		teamCatalog.mu.Unlock()
	}
	has := func(team string) bool {
		teamCatalog.mu.Lock()
		defer teamCatalog.mu.Unlock()
		_, ok := teamCatalog.items[team]
		return ok
	}
	put("drop-a")
	put("drop-b")
	InvalidateTeamSkills("drop-a") // no bus: local only
	assert.False(t, has("drop-a"))
	assert.True(t, has("drop-b"))
	dropTeamSkills("")
	assert.False(t, has("drop-b"), "a (re)subscription drops every team")
}
