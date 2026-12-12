// Package channeltest sets up what the IM channel tests share: a database
// with team t1 (owned by u1), an engine whose model answers "hello back",
// a lead stub and an in-memory object store.
package channeltest

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"testing"

	"charm.land/fantasy"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest"
	"gorm.io/gorm"

	"github.com/crestalnetwork/intentkit/server/config"
	"github.com/crestalnetwork/intentkit/server/engine"
	"github.com/crestalnetwork/intentkit/server/internal/fakellm"
	"github.com/crestalnetwork/intentkit/server/internal/testdb"
	"github.com/crestalnetwork/intentkit/server/lead"
	"github.com/crestalnetwork/intentkit/server/llm"
	"github.com/crestalnetwork/intentkit/server/models"
	"github.com/crestalnetwork/intentkit/server/tool"
)

// Reply is what the fake model answers.
const Reply = "hello back"

// Fixture is a channel test's environment.
type Fixture struct {
	DB    *gorm.DB
	Env   *tool.Env
	Eng   *engine.Engine
	Lead  *Lead
	Store *Store
}

// New builds the fixture on cfg. HTTP clients are unguarded (fakes listen
// on loopback); the object store serves under storeBase.
func New(t *testing.T, cfg config.Config, storeBase string) *Fixture {
	t.Helper()
	db := testdb.New(t)
	cfg.MaxConcurrentRuns, cfg.MaxSteps = 8, 10
	store := &Store{Base: storeBase, Files: map[string][]byte{}, Types: map[string]string{}}
	env := &tool.Env{Config: &cfg, DB: db, HTTP: http.DefaultClient, Guarded: http.DefaultClient,
		Settings: models.NewSettings(db), Log: zaptest.NewLogger(t), Storage: store}
	info := &llm.ModelInfo{ID: "fake", Name: "Fake", Provider: llm.ProviderOpenRouter,
		ContextLength: 100_000, OutputLength: 1000, Enabled: true, TimeoutSeconds: 60}
	reg, err := llm.NewRegistry(&config.LLM{}, llm.NewCatalog([]*llm.ModelInfo{info}), http.DefaultClient)
	require.NoError(t, err)
	reg.Override(info, &fakellm.Model{Script: func(int, fantasy.Call) []fantasy.StreamPart {
		return fakellm.TextParts(Reply)
	}})
	env.LLM = reg
	eng := engine.New(engine.Options{Env: env})
	t.Cleanup(eng.Wait)
	require.NoError(t, db.Create(&models.Team{ID: "t1", Name: "t1", Plan: "free"}).Error)
	require.NoError(t, db.Create(&models.TeamMember{TeamID: "t1", UserID: "u1", Role: models.RoleOwner}).Error)
	return &Fixture{DB: db, Env: env, Eng: eng, Lead: &Lead{db: db}, Store: store}
}

// Lead prepares lead runs on a synthetic lead agent and records them.
type Lead struct {
	db     *gorm.DB
	mu     sync.Mutex
	inputs []lead.ChannelInput
}

// ChannelRequest implements channels.Lead.
func (l *Lead) ChannelRequest(ctx context.Context, in lead.ChannelInput) (engine.Request, error) {
	l.mu.Lock()
	l.inputs = append(l.inputs, in)
	l.mu.Unlock()
	_, msg, err := lead.ResolveChannelMessage(ctx, l.db, zap.NewNop(), in)
	return engine.Request{Message: msg, TeamID: in.TeamID, Agent: &models.Agent{ID: models.LeadAgentID(in.TeamID),
		TeamID: &in.TeamID, Model: "fake", Name: new("Lead")}}, err
}

// Inputs are the runs prepared so far.
func (l *Lead) Inputs() []lead.ChannelInput {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]lead.ChannelInput(nil), l.inputs...)
}

// Store is an in-memory object store.
type Store struct {
	mu    sync.Mutex
	Base  string
	Files map[string][]byte
	Types map[string]string
}

// Put implements tool.Storage.
func (m *Store) Put(_ context.Context, key string, data []byte, contentType string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.Files[key], m.Types[key] = data, contentType
	return m.Base + "/" + key, nil
}

// IsOwnURL implements tool.Storage.
func (m *Store) IsOwnURL(url string) bool { return strings.HasPrefix(url, m.Base+"/") }

// Relative implements tool.Storage.
func (m *Store) Relative(url string) string { return strings.TrimPrefix(url, m.Base+"/") }

// File returns a stored file and its type by URL.
func (m *Store) File(url string) ([]byte, string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	k := m.Relative(url)
	return m.Files[k], m.Types[k]
}
