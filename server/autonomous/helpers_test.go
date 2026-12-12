package autonomous

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"charm.land/fantasy"
	"github.com/hack-fan/x/xerr"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"
	"gorm.io/gorm"

	"github.com/crestalnetwork/intentkit/server/config"
	"github.com/crestalnetwork/intentkit/server/engine"
	"github.com/crestalnetwork/intentkit/server/internal/fakellm"
	"github.com/crestalnetwork/intentkit/server/internal/testdb"
	"github.com/crestalnetwork/intentkit/server/llm"
	"github.com/crestalnetwork/intentkit/server/models"
	"github.com/crestalnetwork/intentkit/server/netguard"
	"github.com/crestalnetwork/intentkit/server/tool"
)

func failure() []fantasy.StreamPart {
	return []fantasy.StreamPart{{Type: fantasy.StreamPartTypeError, Error: errors.New("provider down")}}
}

// fixture is a migrated database with team t1 (owner u1) and its agents.
type fixture struct {
	t   *testing.T
	db  *gorm.DB
	env *tool.Env
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	db := testdb.New(t)
	env := &tool.Env{
		Config:   &config.Config{MaxConcurrentRuns: 8, MaxSteps: 10},
		DB:       db,
		HTTP:     http.DefaultClient,
		Guarded:  netguard.NewClient(10 * time.Second),
		Settings: models.NewSettings(db),
		Log:      zaptest.NewLogger(t),
	}
	f := &fixture{t: t, db: db, env: env}
	f.team("t1", "u1")
	f.agent("a1", "t1", false)
	f.agent("archived", "t1", true)
	f.agent("foreign", "t2", false)
	return f
}

func (f *fixture) team(id, owner string) {
	require.NoError(f.t, f.db.Create(&models.Team{ID: id, Name: id, Plan: "free"}).Error)
	require.NoError(f.t, f.db.Create(&models.TeamMember{TeamID: id, UserID: owner, Role: models.RoleOwner}).Error)
}

func (f *fixture) agent(id, team string, archived bool) {
	a := &models.Agent{ID: id, TeamID: &team, Model: "fake", Name: new("Agent " + id)}
	if archived {
		a.ArchivedAt = new(time.Now())
	}
	require.NoError(f.t, f.db.Create(a).Error)
}

// withEngine attaches an engine on a scripted model.
func (f *fixture) withEngine(t *testing.T, fm *fakellm.Model) *engine.Engine {
	t.Helper()
	info := &llm.ModelInfo{ID: "fake", Name: "Fake", Provider: llm.ProviderOpenRouter,
		ContextLength: 100_000, OutputLength: 1000, Enabled: true, TimeoutSeconds: 60}
	reg, err := llm.NewRegistry(&config.LLM{}, llm.NewCatalog([]*llm.ModelInfo{info}), http.DefaultClient)
	require.NoError(t, err)
	reg.Override(info, fm)
	f.env.LLM = reg
	return engine.New(engine.Options{Env: f.env, TaskLookup: Lookup(f.db)})
}

func (f *fixture) add(t *testing.T, in TaskInput) *models.AutonomousTask {
	t.Helper()
	task, err := Add(context.Background(), f.env, "t1", "u1", in)
	require.NoError(t, err)
	return task
}

// apiErr asserts err is an xerr with the status and key.
func apiErr(t *testing.T, err error, status int, key string) {
	t.Helper()
	e, ok := xerr.As(err)
	require.Truef(t, ok, "not an xerr: %v", err)
	require.Equal(t, status, e.StatusCode())
	require.Equal(t, key, e.Key)
}

// fakeLead runs lead tasks on a synthetic agent.
type fakeLead struct{}

func (fakeLead) LeadRequest(_ context.Context, teamID, _ string, req engine.Request) (engine.Request, error) {
	req.Agent = &models.Agent{ID: models.LeadAgentID(teamID), TeamID: new(teamID), Model: "fake", Name: new("Lead")}
	return req, nil
}
