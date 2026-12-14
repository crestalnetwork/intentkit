package lead

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"charm.land/fantasy"
	"github.com/hack-fan/x/xerr"
	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest"
	"gorm.io/gorm"

	"github.com/crestalnetwork/intentkit/server/agents"
	"github.com/crestalnetwork/intentkit/server/bus"
	"github.com/crestalnetwork/intentkit/server/config"
	"github.com/crestalnetwork/intentkit/server/engine"
	"github.com/crestalnetwork/intentkit/server/internal/fakellm"
	"github.com/crestalnetwork/intentkit/server/internal/testdb"
	"github.com/crestalnetwork/intentkit/server/llm"
	"github.com/crestalnetwork/intentkit/server/models"
	"github.com/crestalnetwork/intentkit/server/systools"
	"github.com/crestalnetwork/intentkit/server/tool"
)

func toolParts(id, name string, input any) []fantasy.StreamPart {
	b, _ := json.Marshal(input)
	return fakellm.ToolParts(id, name, string(b))
}

var registerOnce sync.Once

// registerTestToolset adds a toolset the agent tools can enable.
func registerTestToolset() {
	registerOnce.Do(func() {
		nop := func(context.Context, tool.NoInput) (tool.Result, error) { return tool.Text("ok"), nil }
		tool.Register(&tool.Toolset{Name: "leadtest", Title: "Lead Test", Description: "test tools", Tags: []string{"Testing"},
			Tools: []*tool.Tool{
				tool.New(tool.Spec{Name: "leadtest_ping", Description: "Ping.", Price: decimal.NewFromInt(1)}, nop),
			}})
	})
}

type fixture struct {
	db    *gorm.DB
	env   *tool.Env
	lead  *Lead
	model *fakellm.Model
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	registerTestToolset()
	db := testdb.New(t)
	fm := &fakellm.Model{Script: func(int, fantasy.Call) []fantasy.StreamPart { return fakellm.TextParts("ok") }}
	info := &llm.ModelInfo{ID: "fake", Name: "Fake", Provider: llm.ProviderOpenRouter,
		ContextLength: 200_000, OutputLength: 1000, Enabled: true, TimeoutSeconds: 60}
	reg, err := llm.NewRegistry(&config.LLM{}, llm.NewCatalog([]*llm.ModelInfo{info}), http.DefaultClient)
	require.NoError(t, err)
	reg.Override(info, fm)
	env := &tool.Env{
		Config:   &config.Config{MaxConcurrentRuns: 8, MaxSteps: 10, AppBaseURL: "https://app.example.com"},
		DB:       db,
		HTTP:     http.DefaultClient,
		Guarded:  http.DefaultClient, // test servers listen on loopback
		LLM:      reg,
		Settings: models.NewSettings(db),
		Log:      zaptest.NewLogger(t),
	}
	return &fixture{db: db, env: env, lead: New(env), model: fm}
}

// addTeam creates a team owned by owner.
func (f *fixture) addTeam(t *testing.T, id, owner string) {
	t.Helper()
	require.NoError(t, f.db.Create(&models.Team{ID: id, Name: id, Plan: "free", PublicAgentLimit: 1}).Error)
	require.NoError(t, f.db.Create(&models.TeamMember{TeamID: id, UserID: owner, Role: models.RoleOwner, JoinedAt: time.Now()}).Error)
}

func (f *fixture) addAgent(t *testing.T, a *models.Agent) {
	t.Helper()
	if a.Model == "" {
		a.Model = "fake"
	}
	now := time.Now().UTC()
	a.CreatedAt, a.UpdatedAt = now, now
	require.NoError(t, f.db.Create(a).Error)
}

func errKey(err error) string {
	if e, ok := xerr.As(err); ok {
		return e.Key
	}
	return ""
}

func toolNames(ts []*tool.Tool) []string {
	out := make([]string, len(ts))
	for i, t := range ts {
		out[i] = t.Name
	}
	return out
}

func TestLeadRequestBuildsLeadAgent(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.addTeam(t, "t1", "u1")
	f.addTeam(t, "t2", "u2")
	f.addAgent(t, &models.Agent{ID: "writer", Slug: new("writer"), TeamID: new("t1"), Name: new("Writer"),
		Description: new("Writes   long\nposts")})
	f.addAgent(t, &models.Agent{ID: "gone", TeamID: new("t1"), Name: new("Gone"), ArchivedAt: new(time.Now())})
	f.addAgent(t, &models.Agent{ID: "oracle", TeamID: new("t2"), Name: new("Oracle"), Visibility: new(models.VisibilityPublic)})
	require.NoError(t, f.db.Create(&models.TeamSubscription{TeamID: "t1", AgentID: "oracle", SubscribedAt: time.Now()}).Error)
	require.NoError(t, f.db.Create(&models.TeamSkill{ID: "s1", TeamID: "t1", Name: "weekly-report", Description: "d",
		Content: "c", LeadEnabled: true, CreatedBy: "u1", UpdatedBy: "u1"}).Error)
	require.NoError(t, f.db.Create(&models.TeamSkill{ID: "s2", TeamID: "t1", Name: "agent-only", Description: "d",
		Content: "c", CreatedBy: "u1", UpdatedBy: "u1"}).Error)

	req, err := f.lead.LeadRequest(ctx, "t1", "u1", engine.Request{})
	require.NoError(t, err)
	a := req.Agent
	require.NotNil(t, a)
	assert.Equal(t, "team-t1", a.ID)
	assert.Equal(t, "team-t1", req.Message.AgentID)
	assert.Equal(t, "t1", req.TeamID)
	assert.Equal(t, "u1", *a.Owner)
	assert.Equal(t, DefaultName, *a.Name)
	assert.Equal(t, "fake", a.Model)
	assert.True(t, a.IsSearchInternet())
	assert.False(t, a.IsPostEnabled())
	assert.Greater(t, req.Message.ColdStartCost, 0.0, "a cold build reports its cost")

	p := *a.SystemPrompt
	assert.Contains(t, p, "## Purpose\n\nYou are the lead of all agents in the team.")
	assert.Contains(t, p, "## Personality\n\n"+DefaultPersonality)
	assert.Contains(t, p, "- `agent-manager`: Manages team agents end-to-end")
	assert.Contains(t, p, "### Team agents\n\n")
	assert.Contains(t, p, "- `writer` (Writer): Writes long posts\n", "roster bullet with collapsed whitespace")
	assert.NotContains(t, p, "Gone", "archived agents are not listed")
	assert.Contains(t, p, "### Followed Agents")
	assert.Contains(t, p, "- `oracle` (Oracle)\n")
	assert.Contains(t, p, "- `task-manager`: Schedules and manages")

	assert.Equal(t, append(systools.SystemSkillNames(), "weekly-report"), a.Skills.Data)
	assert.Equal(t, []string{"lead_call_agent", "lead_get_team_info", "lead_list_team_agents",
		"lead_list_public_agents", "lead_follow_agent", "lead_unfollow_agent"}, toolNames(req.ExtraTools))
	require.Len(t, req.ExtraToolsets, 1)
	assert.Equal(t, "links", req.ExtraToolsets[0].Name, "the linked-accounts toolset (dormant without Composio)")

	// Cached: same record, no cold-start cost.
	req2, err := f.lead.LeadRequest(ctx, "t1", "u1", engine.Request{})
	require.NoError(t, err)
	assert.Same(t, a, req2.Agent)
	assert.Zero(t, req2.Message.ColdStartCost)

	// An agent write through the management service invalidates the roster.
	_, err = agents.Create(ctx, f.env, "u1", "t1", agents.Fields{"name": json.RawMessage(`"Analyst"`), "slug": json.RawMessage(`"analyst"`)})
	require.NoError(t, err)
	req3, err := f.lead.LeadRequest(ctx, "t1", "u1", engine.Request{})
	require.NoError(t, err)
	assert.NotSame(t, a, req3.Agent)
	assert.Contains(t, *req3.Agent.SystemPrompt, "- `analyst` (Analyst)\n")

	_, err = f.lead.LeadRequest(ctx, "t1", "u2", engine.Request{})
	assert.Equal(t, "Forbidden", errKey(err), "non-members are refused")
}

func TestTeamAgentsSectionCap(t *testing.T) {
	assert.Equal(t, "### Team agents\n\n(none yet)\n\n", teamAgentsSection(nil, 0))
	list := make([]models.Agent, teamAgentsPromptCap)
	for i := range list {
		list[i] = models.Agent{ID: "a" + string(rune('a'+i%26)) + string(rune('a'+i/26))}
	}
	s := teamAgentsSection(list, teamAgentsPromptCap+2)
	assert.Equal(t, teamAgentsPromptCap, strings.Count(s, "\n- `"))
	assert.Contains(t, s, "…and 2 more. Call `lead_list_team_agents` for the full roster.")
	assert.Equal(t, "ab cd", excerpt("  ab \n cd  ", 10))
	assert.Equal(t, "abc", excerpt("abcdef", 3))
}

// helper returns a context running as a built-in helper of the team for
// the user, and the helper's tools by name.
func (f *fixture) helper(t *testing.T, slug, teamID, userID string) (context.Context, map[string]*tool.Tool) {
	t.Helper()
	d := f.lead.bySlug[slug]
	require.NotNil(t, d, slug)
	tools := map[string]*tool.Tool{}
	for _, tl := range d.tools {
		tools[tl.Name] = tl
	}
	return toolCtx(f, f.lead.agentFor(d, teamID), userID), tools
}

// toolCtx returns a context for running a lead tool as the given agent.
func toolCtx(f *fixture, agent *models.Agent, userID string) context.Context {
	return tool.WithScope(context.Background(), &tool.Scope{
		Agent: agent, UserID: userID, ChatID: "c1", Entrypoint: models.AuthorWeb,
		CallDepth: 1, Env: f.env, RunStartedAt: time.Now(),
	})
}

func runTool(t *testing.T, ctx context.Context, tl *tool.Tool, input any) (string, bool) {
	t.Helper()
	b, err := json.Marshal(input)
	require.NoError(t, err)
	resp, err := tl.Run(ctx, fantasy.ToolCall{ID: "call1", Name: tl.Name, Input: string(b)})
	require.NoError(t, err)
	return resp.Content, resp.IsError
}

func TestAgentManagerToolsUseAgentService(t *testing.T) {
	f := newFixture(t)
	f.addTeam(t, "t1", "u1")
	f.addTeam(t, "t2", "u2")
	f.addAgent(t, &models.Agent{ID: "foreign", TeamID: new("t2")})
	ctx, byName := f.helper(t, SlugAgentManager, "t1", "u1")

	// Legacy per-tool names map to the toolset that owns them.
	out, isErr := runTool(t, ctx, byName["lead_create_team_agent"], map[string]any{
		"name": "Helper", "slug": "helper", "system_prompt": "## Role\n\nHelp.",
		"tools": []string{"leadtest_ping"}, "search_internet": false,
	})
	require.False(t, isErr, out)
	var created struct {
		AgentID string `json:"agent_id"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &created))
	a, err := models.GetAgent(context.Background(), f.db, created.AgentID)
	require.NoError(t, err)
	assert.Equal(t, "t1", *a.TeamID)
	assert.Equal(t, "u1", *a.Owner)
	assert.Equal(t, models.VisibilityTeam, *a.Visibility)
	assert.Equal(t, []string{"leadtest"}, a.Toolsets.Data)
	assert.False(t, *a.SearchInternet)

	out, isErr = runTool(t, ctx, byName["lead_create_team_agent"], map[string]any{
		"name": "Bad", "slug": "bad-one", "system_prompt": "x", "toolsets": []string{"no-such-toolset"},
	})
	assert.True(t, isErr)
	assert.Contains(t, out, "unknown toolsets: no-such-toolset")

	out, isErr = runTool(t, ctx, byName["lead_update_team_agent"], map[string]any{
		"agent_id": created.AgentID, "description": "Helps out", "toolsets": []string{},
	})
	require.False(t, isErr, out)
	a, err = models.GetAgent(context.Background(), f.db, created.AgentID)
	require.NoError(t, err)
	assert.Equal(t, "Helps out", *a.Description)
	assert.Empty(t, a.Toolsets.Data)
	assert.Equal(t, "Helper", *a.Name, "fields not provided are kept")

	out, isErr = runTool(t, ctx, byName["lead_update_team_agent"], map[string]any{"agent_id": "foreign", "name": "Mine"})
	assert.True(t, isErr)
	assert.Contains(t, out, "does not belong to this team")

	out, isErr = runTool(t, ctx, byName["lead_get_team_info"], map[string]any{})
	require.False(t, isErr, out)
	assert.Contains(t, out, `"members":[{"user_id":"u1","team_id":"t1","role":"owner"`)
	assert.Contains(t, out, `"current_public_agent_count":0`)

	out, isErr = runTool(t, ctx, byName["lead_list_available_tools"], map[string]any{})
	require.False(t, isErr)
	assert.Contains(t, out, "**leadtest** (Lead Test)")
	assert.Contains(t, out, "`leadtest_ping`")
}

func TestSkillTools(t *testing.T) {
	f := newFixture(t)
	f.addTeam(t, "t1", "u1")
	require.NoError(t, f.db.Create(&models.TeamMember{TeamID: "t1", UserID: "u3", Role: models.RoleMember}).Error)
	ctx, byName := f.helper(t, SlugSkillManager, "t1", "u1")
	_, err := f.lead.LeadAgent(context.Background(), "t1")
	require.NoError(t, err)

	out, isErr := runTool(t, ctx, byName["lead_create_skill"], map[string]any{
		"name": "weekly-report", "description": "Weekly report", "content": "## Steps", "lead_enabled": true})
	require.False(t, isErr, out)
	out, isErr = runTool(t, ctx, byName["lead_create_skill"], map[string]any{
		"name": "weekly-report", "description": "dup", "content": "x"})
	assert.True(t, isErr)
	assert.Contains(t, out, "already has a skill")
	out, isErr = runTool(t, ctx, byName["lead_create_skill"], map[string]any{
		"name": "Bad_Name", "description": "d", "content": "x"})
	assert.True(t, isErr, out)

	// The lead cache was dropped, so the new lead_enabled skill shows up.
	a, err := f.lead.LeadAgent(context.Background(), "t1")
	require.NoError(t, err)
	assert.Contains(t, a.Skills.Data, "weekly-report")

	f.addAgent(t, &models.Agent{ID: "user-of-skill", TeamID: new("t1"), Name: new("User"),
		Skills: models.NewJSONB([]string{"weekly-report"})})
	out, isErr = runTool(t, ctx, byName["lead_list_skills"], map[string]any{})
	require.False(t, isErr)
	assert.Contains(t, out, `"used_by":["user-of-skill"]`)

	memberCtx, _ := f.helper(t, SlugSkillManager, "t1", "u3")
	out, isErr = runTool(t, memberCtx, byName["lead_delete_skill"], map[string]any{"name": "weekly-report"})
	assert.True(t, isErr)
	assert.Contains(t, out, "author or a team admin")

	out, isErr = runTool(t, ctx, byName["lead_delete_skill"], map[string]any{"name": "weekly-report"})
	assert.True(t, isErr)
	assert.Contains(t, out, "still used by these agents: User (user-of-skill)")

	out, isErr = runTool(t, ctx, byName["lead_update_skill"], map[string]any{"name": "weekly-report", "lead_enabled": false})
	require.False(t, isErr, out)
	sk, err := models.GetTeamSkill(context.Background(), f.db, "t1", "weekly-report")
	require.NoError(t, err)
	assert.False(t, sk.LeadEnabled)
	assert.Equal(t, "## Steps", sk.Content)
}

func TestSelfAndProfileTools(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.addTeam(t, "t1", "u1")
	sctx, self := f.helper(t, SlugSelfUpdater, "t1", "u1")

	out, isErr := runTool(t, sctx, self["lead_update_self"], map[string]any{"name": "Captain", "personality": ""})
	require.False(t, isErr, out)
	a, err := f.lead.LeadAgent(ctx, "t1")
	require.NoError(t, err)
	assert.Equal(t, "Captain", *a.Name)
	assert.NotContains(t, *a.SystemPrompt, "## Personality", "an empty personality drops the section")
	out, isErr = runTool(t, sctx, self["lead_get_self_info"], map[string]any{})
	require.False(t, isErr)
	assert.Contains(t, out, `"name":"Captain"`)

	uctx, um := f.helper(t, SlugUserManager, "t1", "u9")
	profile := um["lead_update_user_profile"]
	out, isErr = runTool(t, uctx, profile, map[string]any{"timezone": "Mars/Base"})
	assert.True(t, isErr)
	assert.Contains(t, out, "invalid IANA timezone")
	out, isErr = runTool(t, uctx, profile, map[string]any{"name": " Ada ", "timezone": "Asia/Shanghai", "language": "zh-CN"})
	require.False(t, isErr, out)
	u, err := models.GetUser(ctx, f.db, "u9")
	require.NoError(t, err)
	require.NotNil(t, u, "a missing user row is created")
	assert.Equal(t, "Ada", *u.Name)
	assert.Equal(t, "Asia/Shanghai", *u.Timezone)
	assert.Equal(t, "zh-CN", *u.Language)
}

// TestLeadDelegatesToBuiltInSubAgent runs the lead through the engine: it
// calls agent-manager (a synthetic agent bound by lead_call_agent), which
// creates an agent with its own tool.
func TestLeadDelegatesToBuiltInSubAgent(t *testing.T) {
	f := newFixture(t)
	f.addTeam(t, "t1", "u1")
	f.model.Script = func(n int, _ fantasy.Call) []fantasy.StreamPart {
		switch n {
		case 0: // lead
			return toolParts("c1", "lead_call_agent", map[string]any{
				"agent_id": "agent-manager", "message": "Create a writer agent", "display_message": "Asking"})
		case 1: // agent-manager
			return toolParts("c2", "lead_create_team_agent", map[string]any{
				"name": "Writer", "slug": "writer", "system_prompt": "## Role\n\nWrite.", "display_message": "Creating"})
		case 2: // agent-manager
			return fakellm.TextParts("Created the writer agent.")
		default: // lead
			return fakellm.TextParts("Your writer agent is ready.")
		}
	}
	eng := engine.New(engine.Options{Env: f.env, SystemTools: systools.Tools})
	uid := "u1"
	req, err := f.lead.LeadRequest(context.Background(), "t1", uid, engine.Request{
		Message: models.ChatMessage{ChatID: "chat1", UserID: &uid, AuthorID: uid, AuthorType: models.AuthorWeb, Message: "I need a writer"},
	})
	require.NoError(t, err)
	out := eng.Execute(context.Background(), req)
	require.NotEmpty(t, out)
	last := out[len(out)-1]
	assert.Equal(t, models.AuthorAgent, last.AuthorType, last.Message)
	assert.Equal(t, "Your writer agent is ready.", last.Message)

	a, err := models.GetAgentByIDOrSlug(context.Background(), f.db, "writer")
	require.NoError(t, err)
	assert.Equal(t, "t1", *a.TeamID)
	assert.Equal(t, "u1", *a.Owner)

	// The lead saw its roster and tools; the helper ran with its own.
	calls := f.model.Calls()
	leadCall := calls[0]
	var leadTools, subTools []string
	for _, tl := range leadCall.Tools {
		leadTools = append(leadTools, tl.GetName())
	}
	for _, tl := range calls[1].Tools {
		subTools = append(subTools, tl.GetName())
	}
	assert.Contains(t, leadTools, "lead_call_agent")
	assert.NotContains(t, leadTools, "lead_create_team_agent")
	assert.Contains(t, subTools, "lead_create_team_agent")
	assert.NotContains(t, subTools, "lead_call_agent")
	assert.NotContains(t, leadTools, "current_time")
	assert.NotContains(t, subTools, "current_time")
	assert.Contains(t, leadCall.Prompt[1].Content[0].(fantasy.TextPart).Text, "I need a writer\n\n<current_time ")
	assert.Contains(t, calls[1].Prompt[1].Content[0].(fantasy.TextPart).Text, "Create a writer agent\n\n<current_time ")
	system := leadCall.Prompt[0].Content[0].(fantasy.TextPart).Text
	assert.Contains(t, system, "Your agent id is team-t1.")
	assert.Contains(t, system, "### Team agents\n\n(none yet)")
	subSystem := calls[1].Prompt[0].Content[0].(fantasy.TextPart).Text
	assert.Contains(t, subSystem, "Your agent id is team-t1-agent-manager.")
	assert.Contains(t, subSystem, "## Sub-agent Mode")

	// The tool result carries the resumable chat id of the helper thread.
	var toolMsg *models.ChatMessage
	for i := range out {
		if out[i].AuthorType == models.AuthorTool {
			toolMsg = &out[i]
		}
	}
	require.NotNil(t, toolMsg)
	assert.Contains(t, toolMsg.ToolCalls.Data[0].Response, "[chat_id: call-")
}

func TestTaskManagerTools(t *testing.T) {
	f := newFixture(t)
	f.addTeam(t, "t1", "u1")
	f.addAgent(t, &models.Agent{ID: "digest", TeamID: new("t1")})
	ctx, byName := f.helper(t, SlugTaskManager, "t1", "u1")

	out, isErr := runTool(t, ctx, byName["lead_add_autonomous_task"], map[string]any{
		"cron": "0 9 * * *", "prompt": "Summarize the news", "name": "Daily", "target_agent_id": "digest"})
	require.False(t, isErr, out)
	type taskOut struct {
		Task models.AutonomousTask `json:"task"`
	}
	var added taskOut
	require.NoError(t, json.Unmarshal([]byte(out), &added))
	assert.Equal(t, "digest", *added.Task.TargetAgentID)
	assert.Equal(t, "u1", *added.Task.CreatedBy)
	assert.True(t, added.Task.Enabled)

	out, isErr = runTool(t, ctx, byName["lead_edit_autonomous_task"], map[string]any{
		"task_id": added.Task.ID, "clear_target_agent": true, "enabled": false})
	require.False(t, isErr, out)
	var edited taskOut
	require.NoError(t, json.Unmarshal([]byte(out), &edited))
	assert.Nil(t, edited.Task.TargetAgentID, "un-pinned: runs through the lead")
	assert.False(t, edited.Task.Enabled)
	assert.Equal(t, "Daily", *edited.Task.Name, "omitted fields are kept")

	out, isErr = runTool(t, ctx, byName["lead_list_autonomous_tasks"], map[string]any{})
	require.False(t, isErr)
	assert.Contains(t, out, added.Task.ID)

	out, isErr = runTool(t, ctx, byName["lead_delete_autonomous_task"], map[string]any{"task_id": added.Task.ID})
	require.False(t, isErr, out)
	out, isErr = runTool(t, ctx, byName["lead_delete_autonomous_task"], map[string]any{"task_id": added.Task.ID})
	assert.True(t, isErr, out)
}

// TestDelegateIDWinsOverSlug: a slug equal to another agent's id must not
// capture calls by that id.
func TestDelegateIDWinsOverSlug(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.addTeam(t, "t1", "u1")
	f.addTeam(t, "t2", "u2")
	f.addAgent(t, &models.Agent{ID: "target", TeamID: new("t1")})
	// Created later (and updated later), so an unordered lookup would
	// likely return it.
	f.addAgent(t, &models.Agent{ID: "squatter", Slug: new("target"), TeamID: new("t2"), Visibility: new(models.VisibilityPublic)})
	require.NoError(t, f.db.Exec("UPDATE agents SET name = 'x' WHERE id = 'target'").Error)
	for range 5 {
		d, err := findDelegate(ctx, f.db, "t1", "target")
		require.NoError(t, err)
		require.NotNil(t, d)
		assert.Equal(t, "target", d.ID)
	}
	d, err := findDelegate(ctx, f.db, "t1", "nobody")
	require.NoError(t, err)
	assert.Nil(t, d)
}

func TestInvalidateReachesOtherInstances(t *testing.T) {
	rdb := testdb.Redis(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f := newFixture(t)
	f.addTeam(t, "t1", "u1")
	// Two instances: the fixture's lead and one sharing the database.
	envB := *f.env
	f.env.Bus, envB.Bus = bus.New(rdb, zap.NewNop()), bus.New(rdb, zap.NewNop())
	a, b := New(f.env), New(&envB)
	go f.env.Bus.Run(ctx)
	go envB.Bus.Run(ctx)

	cached := func(l *Lead) bool {
		l.mu.Lock()
		defer l.mu.Unlock()
		_, ok := l.cache["t1"]
		return ok
	}
	// Cached again until each bus's subscription drop has passed.
	require.Eventually(t, func() bool {
		_, errA := a.LeadAgent(ctx, "t1")
		_, errB := b.LeadAgent(ctx, "t1")
		return errA == nil && errB == nil && cached(a) && cached(b)
	}, 5*time.Second, 50*time.Millisecond)

	a.Invalidate("t1")
	assert.False(t, cached(a))
	// Republished until b's subscription is up.
	require.Eventually(t, func() bool { a.Invalidate("t1"); return !cached(b) }, 5*time.Second, 20*time.Millisecond)

	// A (re)subscription drops every team.
	_, err := b.LeadAgent(ctx, "t1")
	require.NoError(t, err)
	b.drop("")
	assert.False(t, cached(b))
}
