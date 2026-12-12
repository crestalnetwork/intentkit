package agents

import (
	"context"
	"testing"
	"testing/fstest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/crestalnetwork/intentkit/server/config"
	"github.com/crestalnetwork/intentkit/server/llm"
	"github.com/crestalnetwork/intentkit/server/models"
	"github.com/crestalnetwork/intentkit/server/tool"
	_ "github.com/crestalnetwork/intentkit/server/toolsets/all"
)

// The shipped definitions must load the way the startup sync loads them,
// on live catalog ids and with every legacy tool name mapping to a toolset.
func TestShippedPublicDefinitions(t *testing.T) {
	defs, err := loadPublicDefs(publicFS)
	require.NoError(t, err)
	require.NotEmpty(t, defs)
	cat, err := llm.LoadCatalog(&config.LLM{OpenRouterAPIKey: "k", GoogleAPIKey: "k", OpenAIAPIKey: "k",
		DeepSeekAPIKey: "k", XAIAPIKey: "k", MiniMaxAPIKey: "k", MiMoAPIKey: "k"})
	require.NoError(t, err)
	for _, d := range defs {
		if d.Model != "" {
			m, err := cat.Get(d.Model)
			if assert.NoError(t, err, d.Slug) {
				assert.Equal(t, d.Model, m.ID, "%s: legacy ids would re-mint the agent on every sync", d.Slug)
			}
		}
		if len(d.Tools) > 0 {
			sets := tool.FromToolNames(d.Tools)
			assert.NotEmpty(t, sets, d.Slug)
			for _, n := range d.Tools {
				_, ok := tool.ToolsetOf(n)
				assert.True(t, ok, "%s: unknown tool %s", d.Slug, n)
			}
		}

	}
}

func TestParsePublicDefIsStrict(t *testing.T) {
	_, err := parsePublicDef("bad.md", []byte("---\nname: X\ndescription: d\ntools: [not_a_registered_tool]\n---\nbody"))
	assert.ErrorContains(t, err, "unknown tool")
	_, err = parsePublicDef("x.md", []byte("---\nname: X\ndescription: d\ntemperature: 1\n---\nbody"))
	assert.ErrorContains(t, err, "temperature")
	_, err = parsePublicDef("x.md", []byte("---\nname: X\ndescription: d\n---\n"))
	assert.ErrorContains(t, err, "body")
	d, err := parsePublicDef("x.md", []byte("---\r\nname: X\r\ndescription: d\r\n---\r\n\r\nbody\r\n"))
	require.NoError(t, err)
	assert.Equal(t, "x", d.Slug, "the file name is the slug")
	assert.Equal(t, "body", d.prompt)

	_, err = loadPublicDefs(fstest.MapFS{
		"public/a/same.md": {Data: []byte("---\nname: A\ndescription: d\n---\nbody")},
		"public/b/same.md": {Data: []byte("---\nname: B\ndescription: d\n---\nbody")},
	})
	assert.ErrorContains(t, err, "same file name")
}

func TestSyncPublic(t *testing.T) {
	env := newEnv(t)
	ctx := context.Background()
	defs, err := loadPublicDefs(publicFS)
	require.NoError(t, err)
	// The shipped agents work with any deployment's default. Add a pinned
	// definition to exercise upgrades from older catalogs.
	var runnable []string
	for _, d := range defs {
		require.Empty(t, d.Model)
		runnable = append(runnable, d.Slug)
	}
	pinned := *defs[0]
	pinned.Slug, pinned.Model = "pinned", "missing-model"
	defs = append(defs, &pinned)
	owner := models.PredefinedID
	for _, slug := range []string{pinned.Slug, "retired"} {
		require.NoError(t, env.DB.Create(&models.Agent{ID: publicIDPrefix + slug, Slug: &slug, Owner: &owner,
			TeamID: &owner, Model: "fake"}).Error)
	}

	res, err := syncPublicDefs(ctx, env, defs)
	require.NoError(t, err)
	assert.Equal(t, PublicSync{Created: len(runnable), Archived: 2}, res)

	var followed int64
	require.NoError(t, env.DB.Model(&models.TeamSubscription{}).Where("team_id = ?", models.PublicTeamID).Count(&followed).Error)
	assert.EqualValues(t, len(runnable), followed)

	a, err := models.GetAgentByIDOrSlug(ctx, env.DB, runnable[0])
	require.NoError(t, err)
	assert.Equal(t, publicIDPrefix+runnable[0], a.ID)
	assert.Equal(t, "fake", a.Model, "an empty model takes the default")
	assert.True(t, a.IsPublic())
	assert.Equal(t, models.PredefinedID, *a.TeamID)
	assert.NotEmpty(t, *a.SystemPrompt)
	for _, id := range []string{publicIDPrefix + pinned.Slug, publicIDPrefix + "retired"} {
		var got models.Agent
		require.NoError(t, env.DB.Take(&got, "id = ?", id).Error)
		assert.NotNil(t, got.ArchivedAt, id)
	}

	res, err = syncPublicDefs(ctx, env, defs)
	require.NoError(t, err)
	assert.Equal(t, PublicSync{}, res, "an unchanged definition writes nothing")

	// A drifted row is rewritten from its definition.
	require.NoError(t, env.DB.Model(&models.Agent{}).Where("id = ?", a.ID).Update("name", "Edited").Error)
	res, err = syncPublicDefs(ctx, env, defs)
	require.NoError(t, err)
	assert.Equal(t, PublicSync{Updated: 1}, res)
	b, err := models.GetAgentByIDOrSlug(ctx, env.DB, a.ID)
	require.NoError(t, err)
	assert.Equal(t, *a.Name, *b.Name)

	// An agent archived while its model was away comes back.
	require.NoError(t, env.DB.Model(&models.Agent{}).Where("id = ?", a.ID).Update("archived_at", time.Now()).Error)
	res, err = syncPublicDefs(ctx, env, defs)
	require.NoError(t, err)
	assert.Equal(t, PublicSync{Updated: 1}, res)
	b, err = models.GetAgentByIDOrSlug(ctx, env.DB, a.ID)
	require.NoError(t, err)
	assert.Nil(t, b.ArchivedAt)
}

func TestSyncPublicConcurrentStartup(t *testing.T) {
	env := newEnv(t)
	type result struct {
		sync PublicSync
		err  error
	}
	done := make(chan result, 2)
	for range 2 {
		go func() {
			res, err := SyncPublic(t.Context(), env)
			done <- result{res, err}
		}()
	}
	var created int
	for range 2 {
		r := <-done
		require.NoError(t, r.err)
		assert.Zero(t, r.sync.Failed+r.sync.Updated+r.sync.Archived)
		created += r.sync.Created
	}
	defs, err := loadPublicDefs(publicFS)
	require.NoError(t, err)
	assert.Equal(t, len(defs), created)
}
