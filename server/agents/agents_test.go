package agents

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/hack-fan/x/xerr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/crestalnetwork/intentkit/server/config"
	"github.com/crestalnetwork/intentkit/server/internal/testdb"
	"github.com/crestalnetwork/intentkit/server/llm"
	"github.com/crestalnetwork/intentkit/server/models"
	"github.com/crestalnetwork/intentkit/server/tool"
)

type noInput struct{}

func init() {
	nop := func(context.Context, noInput) (tool.Result, error) { return tool.Text("ok"), nil }
	tool.Register(&tool.Toolset{Name: "agentstest", Title: "Agents Test", Tools: []*tool.Tool{
		tool.New(tool.Spec{Name: "agentstest_one", Description: "one"}, nop),
		tool.New(tool.Spec{Name: "agentstest_two", Description: "two"}, nop),
	}})
	tool.Register(&tool.Toolset{Name: "agentstestwallet", Title: "Wallet Test", Wallet: true, Tools: []*tool.Tool{
		tool.New(tool.Spec{Name: "agentstestwallet_send", Description: "send"}, nop),
	}})
}

func newEnv(t *testing.T) *tool.Env {
	t.Helper()
	db := testdb.New(t)
	cat := llm.NewCatalog([]*llm.ModelInfo{
		{ID: "fake", Name: "Fake", Provider: llm.ProviderOpenRouter, ContextLength: 100_000, OutputLength: 1000, Enabled: true},
	})
	reg, err := llm.NewRegistry(&config.LLM{}, cat, http.DefaultClient)
	require.NoError(t, err)
	return &tool.Env{Config: &config.Config{}, DB: db, LLM: reg, Log: zap.NewNop()}
}

func fields(t *testing.T, m map[string]any) Fields {
	t.Helper()
	f := Fields{}
	for k, v := range m {
		b, err := json.Marshal(v)
		require.NoError(t, err)
		f[k] = b
	}
	return f
}

func errKey(err error) string {
	if e, ok := xerr.As(err); ok {
		return e.Key
	}
	return ""
}

func addTeam(t *testing.T, env *tool.Env, id string, limit int) {
	t.Helper()
	require.NoError(t, env.DB.Create(&models.Team{ID: id, Name: id, Plan: "free", PublicAgentLimit: limit}).Error)
}

func TestCreateMapsLegacyToolsAndSubscribes(t *testing.T) {
	env := newEnv(t)
	ctx := context.Background()
	a, err := Create(ctx, env, "u1", "t1", fields(t, map[string]any{
		"id": "alpha", "name": "Alpha", "tools": []string{"agentstest_two", "casino_deal"},
	}))
	require.NoError(t, err)
	assert.Equal(t, []string{"agentstest"}, a.Toolsets.Data, "legacy tool names enable their toolset; dropped toolsets vanish")
	assert.Equal(t, "fake", a.Model, "default model filled in")
	assert.Equal(t, models.VisibilityTeam, *a.Visibility)
	require.NotNil(t, a.Version)

	var n int64
	require.NoError(t, env.DB.Model(&models.TeamSubscription{}).Where("team_id = 't1' AND agent_id = 'alpha'").Count(&n).Error)
	assert.EqualValues(t, 1, n)

	_, err = Create(ctx, env, "u1", "t1", fields(t, map[string]any{"id": "alpha"}))
	assert.Equal(t, "AgentExists", errKey(err))
}

func TestCreateValidation(t *testing.T) {
	env := newEnv(t)
	ctx := context.Background()
	cases := []struct {
		in  map[string]any
		key string
	}{
		{map[string]any{"model": "nope"}, "ModelNotFound"},
		{map[string]any{"toolsets": []string{"missing"}}, "InvalidToolset"},
		{map[string]any{"toolsets": []string{"agentstestwallet"}}, "Web3ToolsRequireWallet"},
		{map[string]any{"system_prompt": "# Title\nbody"}, "ValidationError"},
		{map[string]any{"extra_prompt": "## Section"}, "ValidationError"},
		{map[string]any{"slug": "Bad_Slug"}, "ValidationError"},
		{map[string]any{"sub_agents": []string{"ghost"}}, "InvalidSubAgent"},
		{map[string]any{"skills": []string{"ghost"}}, "InvalidSkillName"},
		{map[string]any{"reasoning_effort": "extreme"}, "ValidationError"},
	}
	for _, c := range cases {
		_, err := Create(ctx, env, "u1", "t1", fields(t, c.in))
		assert.Equal(t, c.key, errKey(err), "%v", c.in)
	}
}

func TestUpdateSlugAndSkills(t *testing.T) {
	env := newEnv(t)
	ctx := context.Background()
	require.NoError(t, env.DB.Create(&models.TeamSkill{ID: "s1", TeamID: "t1", Name: "keep", Description: "d", Content: "c"}).Error)
	require.NoError(t, env.DB.Create(&models.TeamSkill{ID: "s2", TeamID: "t1", Name: "gone", Description: "d", Content: "c"}).Error)
	a, err := Create(ctx, env, "u1", "t1", fields(t, map[string]any{"slug": "first", "skills": []string{"keep", "gone", "keep"}}))
	require.NoError(t, err)
	assert.Equal(t, []string{"keep", "gone"}, a.Skills.Data)

	_, err = Create(ctx, env, "u1", "t1", fields(t, map[string]any{"slug": "first"}))
	assert.Equal(t, "SlugAlreadyExists", errKey(err))

	_, err = Update(ctx, env, a, fields(t, map[string]any{"slug": "second"}), false)
	assert.Equal(t, "SlugImmutable", errKey(err))

	// A deleted skill the agent already had is dropped, not rejected.
	require.NoError(t, env.DB.Where("name = 'gone'").Delete(&models.TeamSkill{}).Error)
	a, err = Update(ctx, env, a, fields(t, map[string]any{"name": "Renamed"}), false)
	require.NoError(t, err)
	assert.Equal(t, []string{"keep"}, a.Skills.Data)
	assert.Equal(t, "Renamed", *a.Name)

	// Override resets absent editable fields but keeps identity.
	a, err = Update(ctx, env, a, fields(t, map[string]any{"description": "d"}), true)
	require.NoError(t, err)
	assert.Nil(t, a.Name)
	assert.False(t, a.Skills.Valid)
	assert.Equal(t, "first", *a.Slug)
}

func TestPublishRules(t *testing.T) {
	env := newEnv(t)
	ctx := context.Background()
	addTeam(t, env, "t1", 1)
	sub, err := Create(ctx, env, "u1", "t1", fields(t, map[string]any{"id": "helper"}))
	require.NoError(t, err)
	main, err := Create(ctx, env, "u1", "t1", fields(t, map[string]any{"id": "main", "sub_agents": []string{"helper"}}))
	require.NoError(t, err)

	_, err = Publish(ctx, env, main, PublicInfo{})
	assert.Equal(t, "SubAgentsNotPublic", errKey(err))

	sub, err = Publish(ctx, env, sub, PublicInfo{Tags: []string{"utility"}})
	require.NoError(t, err)
	assert.True(t, sub.IsPublic())
	assert.Equal(t, []string{"utility"}, []string(sub.Tags))

	// The team's single public slot is taken.
	_, err = Publish(ctx, env, main, PublicInfo{})
	assert.Equal(t, "PublicAgentLimitReached", errKey(err))

	// Re-publishing keeps its own slot.
	_, err = Publish(ctx, env, sub, PublicInfo{})
	require.NoError(t, err)

	require.NoError(t, env.DB.Model(&models.Team{}).Where("id = 't1'").Update("public_agent_limit", 2).Error)
	main, err = Publish(ctx, env, main, PublicInfo{})
	require.NoError(t, err)

	// A public agent's sub-agent can be neither archived nor unpublished.
	assert.Equal(t, "ReferencedByPublicAgent", errKey(Archive(ctx, env, sub)))
	_, err = Unpublish(ctx, env, sub)
	assert.Equal(t, "ReferencedByPublicAgent", errKey(err))

	main, err = Unpublish(ctx, env, main)
	require.NoError(t, err)
	assert.False(t, main.IsPublic())
	var n int64
	require.NoError(t, env.DB.Model(&models.TeamSubscription{}).Where("agent_id = 'main'").Count(&n).Error)
	assert.Zero(t, n, "unpublish clears subscriptions")

	require.NoError(t, Archive(ctx, env, sub))
	assert.NotNil(t, sub.ArchivedAt)
	require.NoError(t, Reactivate(ctx, env, sub))
	assert.Nil(t, sub.ArchivedAt)
}

func TestChangeHook(t *testing.T) {
	env := newEnv(t)
	var seen []string
	OnChange(func(a *models.Agent) { seen = append(seen, a.ID) })
	t.Cleanup(func() { hooksMu.Lock(); hooks = nil; hooksMu.Unlock() })
	a, err := Create(context.Background(), env, "u1", "t1", fields(t, map[string]any{"id": "hooked"}))
	require.NoError(t, err)
	_, err = Update(context.Background(), env, a, fields(t, map[string]any{"name": "x"}), false)
	require.NoError(t, err)
	assert.Equal(t, []string{"hooked", "hooked"}, seen)
}

func TestLegacyToolSelection(t *testing.T) {
	env := newEnv(t)
	ctx := t.Context()
	a, err := Create(ctx, env, "u1", "t1", fields(t, map[string]any{"id": "legacy", "tools": []string{"agentstest_one"}}))
	require.NoError(t, err)
	set, _ := tool.Get("agentstest")
	assert.Len(t, set.Selected(a), 1)
	// The editor sends all selected sets back even when editing only a name.
	a, err = Update(ctx, env, a, fields(t, map[string]any{"toolsets": []string{"agentstest"}, "name": "A"}), false)
	require.NoError(t, err)
	require.Len(t, set.Selected(a), 1)
	assert.Equal(t, "agentstest_one", set.Selected(a)[0].Name)
	a, err = Update(ctx, env, a, fields(t, map[string]any{"toolsets": nil}), false)
	require.NoError(t, err)
	stored, err := models.GetAgent(ctx, env.DB, a.ID)
	require.NoError(t, err)
	assert.Empty(t, stored.Toolsets.Data)
	assert.Empty(t, stored.Tools.Data)
	a, err = Update(ctx, env, a, fields(t, map[string]any{"toolsets": []string{"agentstest"}}), false)
	require.NoError(t, err)
	assert.Len(t, set.Selected(a), 2)
}

func TestStoredToolsetsNeverBlockSaves(t *testing.T) {
	env := newEnv(t)
	ctx := context.Background()
	_, err := Create(ctx, env, "u1", "t1", fields(t, map[string]any{"id": "keeper", "toolsets": []string{"agentstest"}}))
	require.NoError(t, err)
	// A retired toolset and a wallet toolset enabled while the team still
	// had a wallet are already stored.
	require.NoError(t, env.DB.Exec(`UPDATE agents SET toolsets = '["agentstest","retired","agentstestwallet"]' WHERE id = 'keeper'`).Error)
	a, err := models.GetAgent(ctx, env.DB, "keeper")
	require.NoError(t, err)

	a, err = Update(ctx, env, a, fields(t, map[string]any{"name": "x", "toolsets": a.Toolsets.Data}), false)
	require.NoError(t, err)
	assert.Equal(t, []string{"agentstest", "agentstestwallet"}, a.Toolsets.Data, "retired names drop, kept wallet set stays")

	// Newly added names are still validated.
	_, err = Update(ctx, env, a, fields(t, map[string]any{"toolsets": []string{"agentstest", "brand-new"}}), false)
	assert.Equal(t, "InvalidToolset", errKey(err))
}

func TestReferenceRules(t *testing.T) {
	env := newEnv(t)
	ctx := context.Background()
	_, err := Create(ctx, env, "u1", "t1", fields(t, map[string]any{"id": "alpha"}))
	require.NoError(t, err)
	_, err = Create(ctx, env, "u2", "t2", fields(t, map[string]any{"id": "foreign"}))
	require.NoError(t, err)

	// A slug may not shadow another agent's id, nor an id another's slug.
	_, err = Create(ctx, env, "u1", "t1", fields(t, map[string]any{"slug": "alpha"}))
	assert.Equal(t, "SlugAlreadyExists", errKey(err))
	_, err = Create(ctx, env, "u1", "t1", fields(t, map[string]any{"id": "beta", "slug": "gamma"}))
	require.NoError(t, err)
	_, err = Create(ctx, env, "u1", "t1", fields(t, map[string]any{"id": "gamma"}))
	assert.Equal(t, "AgentExists", errKey(err))

	// Sub-agents: own team or public only, never itself.
	_, err = Create(ctx, env, "u1", "t1", fields(t, map[string]any{"sub_agents": []string{"foreign"}}))
	assert.Equal(t, "InvalidSubAgent", errKey(err))
	_, err = Create(ctx, env, "u1", "t1", fields(t, map[string]any{"id": "selfish", "sub_agents": []string{"selfish"}}))
	assert.Equal(t, "InvalidSubAgent", errKey(err))
	_, err = Create(ctx, env, "u1", "t1", fields(t, map[string]any{"sub_agents": []string{"alpha"}}))
	require.NoError(t, err)
}

func TestPatchMergesWithCommittedAgent(t *testing.T) {
	env := newEnv(t)
	ctx := context.Background()
	agent, err := Create(ctx, env, "owner", "team", nil)
	require.NoError(t, err)
	stale, err := models.GetAgent(ctx, env.DB, agent.ID)
	require.NoError(t, err)
	_, err = Update(ctx, env, agent, fields(t, map[string]any{"name": "first", "slug": "reserved"}), false)
	require.NoError(t, err)
	_, err = Update(ctx, env, stale, fields(t, map[string]any{"description": "second"}), false)
	require.NoError(t, err)
	got, err := models.GetAgent(ctx, env.DB, agent.ID)
	require.NoError(t, err)
	assert.Equal(t, new("first"), got.Name)
	assert.Equal(t, new("second"), got.Description)
	assert.Equal(t, new("reserved"), got.Slug)
	assert.Equal(t, version(got), got.Version)
	_, err = Update(ctx, env, stale, fields(t, map[string]any{"slug": "changed"}), false)
	assert.Equal(t, "SlugImmutable", errKey(err))
}

func TestReactivateRechecksPublicRequirements(t *testing.T) {
	env := newEnv(t)
	ctx := context.Background()
	addTeam(t, env, "team", 2)
	sub, err := Create(ctx, env, "u", "team", fields(t, map[string]any{"id": "sub"}))
	require.NoError(t, err)
	sub, err = Publish(ctx, env, sub, PublicInfo{})
	require.NoError(t, err)
	parent, err := Create(ctx, env, "u", "team", fields(t, map[string]any{"sub_agents": []string{"sub"}}))
	require.NoError(t, err)
	parent, err = Publish(ctx, env, parent, PublicInfo{})
	require.NoError(t, err)
	require.NoError(t, Archive(ctx, env, parent))

	checkDenied := func(key string) {
		t.Helper()
		assert.Equal(t, key, errKey(Reactivate(ctx, env, parent)))
		assert.NotNil(t, parent.ArchivedAt)
		stored, err := models.GetAgent(ctx, env.DB, parent.ID)
		require.NoError(t, err)
		assert.NotNil(t, stored.ArchivedAt)
	}
	require.NoError(t, env.DB.Model(&models.Team{}).Where("id = ?", "team").Update("public_agent_limit", 1).Error)
	checkDenied("PublicAgentLimitReached")
	sub, err = Unpublish(ctx, env, sub)
	require.NoError(t, err)
	checkDenied("SubAgentsNotPublic")
	require.NoError(t, env.DB.Model(&models.Team{}).Where("id = ?", "team").Update("public_agent_limit", 2).Error)
	_, err = Publish(ctx, env, sub, PublicInfo{})
	require.NoError(t, err)
	require.NoError(t, env.DB.Model(parent).Update("model", "byok:openrouter:fake").Error)
	checkDenied("BYOKModelNotPublic")
	require.NoError(t, env.DB.Model(parent).Update("model", "fake").Error)
	require.NoError(t, Reactivate(ctx, env, parent))
	assert.True(t, parent.IsPublic())
}
