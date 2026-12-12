package tool

import (
	"context"
	"net/http"
	"time"

	"github.com/redis/go-redis/v9"
	"go.uber.org/zap"
	"gorm.io/gorm"

	"github.com/crestalnetwork/intentkit/server/bus"
	"github.com/crestalnetwork/intentkit/server/config"
	"github.com/crestalnetwork/intentkit/server/llm"
	"github.com/crestalnetwork/intentkit/server/models"
)

// Env holds the process-wide dependencies tools use.
type Env struct {
	Config *config.Config
	DB     *gorm.DB
	Redis  *redis.Client
	// HTTP is the shared client for trusted endpoints (provider APIs).
	HTTP *http.Client
	// Guarded fetches untrusted URLs (SSRF-checked at dial time).
	Guarded  *http.Client
	LLM      *llm.Registry
	Settings *models.Settings
	Log      *zap.Logger
	Storage  Storage
	// Bus tells the other instances about in-process cache entries a
	// write made stale (nil: a single instance).
	Bus *bus.Bus
}

// Storage stores files on the CDN-backed object store.
type Storage interface {
	// Put stores data under key and returns its public URL.
	Put(ctx context.Context, key string, data []byte, contentType string) (string, error)
	// IsOwnURL reports whether url already points at the store.
	IsOwnURL(url string) bool
	// Relative strips the store's public base from url (the database keeps
	// paths relative to the CDN).
	Relative(url string) string
}

// AgentCaller runs another agent for call_agent.
type AgentCaller interface {
	// CallAgent sends message to agent and waits for its reply messages.
	CallAgent(ctx context.Context, req CallRequest) ([]models.ChatMessage, error)
}

// CallRequest is a sub-agent invocation.
type CallRequest struct {
	AgentID     string
	ChatID      string
	Message     string
	Attachments []models.Attachment
	// Agent runs a synthetic agent (the lead's built-in helpers) instead of
	// loading AgentID from the database.
	Agent *models.Agent
	// ExtraTools are bound in addition to the agent's own tools.
	ExtraTools []*Tool
	// TeamID overrides the team the sub-run acts for (default: the
	// caller's).
	TeamID string
}

// Scope describes the conversation a tool call belongs to.
type Scope struct {
	Agent *models.Agent
	// TeamID is the team the conversation acts for (may differ from the
	// agent's own team for published agents).
	TeamID string
	UserID string
	ChatID string
	// Entrypoint is the channel the conversation came in through.
	Entrypoint models.AuthorType
	// IsOwnTeam: the agent's own team is talking to it.
	IsOwnTeam bool
	CallDepth int
	// Payer is the team billed for this run ("" when payment is off).
	Payer            string
	StartAttachments []models.Attachment
	RunStartedAt     time.Time
	// MemoryScopes active in this run (empty for sub-agents).
	MemoryScopes []MemoryScope
	// Todos is the thread's todo list as loaded at run start.
	Todos []models.TodoItem

	Env    *Env
	Caller AgentCaller
	// ChargeInternalLLM bills an LLM call a tool made on its own.
	ChargeInternalLLM func(ctx context.Context, model *llm.ModelInfo, usage InternalUsage)
}

// InternalUsage is the token usage of an LLM call made inside a tool.
type InternalUsage = llm.Usage

// MemoryScope is one long-term memory scope active in a run.
type MemoryScope = models.MemoryScopeKey

// IsSubAgent reports whether the run was started by another agent.
func (s *Scope) IsSubAgent() bool { return s.CallDepth > 0 }

// IsInteractive reports whether a live user is in the conversation.
func (s *Scope) IsInteractive() bool {
	return s.Entrypoint != models.AuthorTrigger && !s.IsSubAgent()
}

// AgentTeamID returns the agent's own team, "system" when it has none.
func (s *Scope) AgentTeamID() string {
	return s.Agent.TeamIDOr(models.SystemID)
}

type scopeKey struct{}

// WithScope returns ctx carrying the scope.
func WithScope(ctx context.Context, s *Scope) context.Context {
	return context.WithValue(ctx, scopeKey{}, s)
}

// ScopeFrom returns the scope of a tool call. Tools always run with one;
// the panic flags a programming error.
func ScopeFrom(ctx context.Context) *Scope {
	s, ok := ctx.Value(scopeKey{}).(*Scope)
	if !ok {
		panic("tool: no scope in context")
	}
	return s
}

// Allowed reports whether t may be bound in this scope.
func (s *Scope) Allowed(t *Tool) bool {
	if t.TeamOnly && !s.IsOwnTeam {
		return false
	}
	if t.InteractiveOnly && !s.IsInteractive() {
		return false
	}
	if t.NeedsMemory && len(s.MemoryScopes) == 0 {
		return false
	}
	if t.Available != nil && !t.Available(s.Env) {
		return false
	}
	return true
}
