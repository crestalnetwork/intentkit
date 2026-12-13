// Package engine runs agents.
//
// A run owns only its own conversation and uses the
// agent row (from a small cache), the thread's model context (loaded from
// Postgres), and a thin fantasy.Agent over shared provider clients and
// shared tools. Stream runs in a separate goroutine. Execute uses its
// caller's goroutine. MAX_CONCURRENT_RUNS limits both.
//
// Persistence is per step: when a model step finishes, its assistant and
// tool messages are appended to the thread in one statement, so a crash or
// cancel never leaves a tool call without its result in the model context.
package engine

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/crestalnetwork/intentkit/server/models"
	"github.com/crestalnetwork/intentkit/server/rlock"
	"github.com/crestalnetwork/intentkit/server/tool"
	"go.uber.org/zap"
)

// SystemTools returns the built-in tools for a run (filtered later by the
// scope's policy flags).
type SystemTools func(s *tool.Scope) []*tool.Tool

// TaskLookup returns an autonomous task's name, description and cron.
type TaskLookup func(ctx context.Context, teamID, taskID string) (name, desc, cron string, ok bool)

// Options configure an Engine.
type Options struct {
	Env            *tool.Env
	Billing        Billing
	SystemTools    SystemTools
	PromptHooks    map[PromptSlot][]PromptHook
	TaskLookup     TaskLookup
	ChannelPrompts ChannelPrompts
	// RunTimeout bounds one run (all steps). Zero means 30 minutes.
	RunTimeout time.Duration
}

// Engine executes agent runs.
type Engine struct {
	env            *tool.Env
	log            *zap.Logger
	billing        Billing
	systemTools    SystemTools
	promptHooks    map[PromptSlot][]PromptHook
	taskLookup     TaskLookup
	channelPrompts ChannelPrompts
	runTimeout     time.Duration

	slots     chan struct{}
	locks     *rlock.Locker
	cancels   *canceller
	agents    *agentCache
	compactor *compactor

	wg sync.WaitGroup
	// stopping ends when the process shuts down (Start's context).
	stopping context.Context
}

// New returns an engine. Call Start to listen for cross-instance cancels.
func New(o Options) *Engine {
	if o.Billing == nil {
		o.Billing = NoBilling{}
	}
	if o.RunTimeout == 0 {
		o.RunTimeout = 30 * time.Minute
	}
	e := &Engine{
		env:            o.Env,
		log:            o.Env.Log.Named("engine"),
		billing:        o.Billing,
		systemTools:    o.SystemTools,
		promptHooks:    o.PromptHooks,
		taskLookup:     o.TaskLookup,
		channelPrompts: o.ChannelPrompts,
		runTimeout:     o.RunTimeout,
		slots:          make(chan struct{}, o.Env.Config.MaxConcurrentRuns),
		locks:          rlock.NewLocker(o.Env.Redis, o.Env.Log),
		cancels:        newCanceller(o.Env.Redis, o.Env.Log),
		agents:         newAgentCache(o.Env.DB, 2*time.Second),
		stopping:       context.Background(),
	}
	if o.Env.LLM != nil {
		e.compactor = &compactor{reg: o.Env.LLM, model: o.Env.LLM.Catalog().PickSummarize()}
	}
	return e
}

// Start runs background listeners until ctx ends, which also ends runs
// waiting for their turn. Call it before starting runs.
func (e *Engine) Start(ctx context.Context) {
	e.stopping = ctx
	go e.cancels.listen(ctx)
}

// Wait blocks until every run started by this engine has finished.
func (e *Engine) Wait() {
	e.wg.Wait()
}

// Cancel stops the run on a thread wherever it executes.
func (e *Engine) Cancel(ctx context.Context, agentID, chatID string) bool {
	return e.cancels.cancel(ctx, threadKey{agentID: agentID, chatID: chatID})
}

// Env returns the engine's environment.
func (e *Engine) Env() *tool.Env { return e.env }

// ClearThread deletes the model context of a thread.
func (e *Engine) ClearThread(ctx context.Context, agentID, chatID string) error {
	return models.ClearThread(ctx, e.env.DB, agentID, chatID)
}

// InvalidateAgent drops an agent from the cache after it changed.
func (e *Engine) InvalidateAgent(id string) {
	e.agents.invalidate(id)
}

// ErrAgentNotFound is returned for unknown agents.
var ErrAgentNotFound = errors.New("agent not found")

// agentCache keeps recently used agent rows briefly. An entry is reused
// without a query within fresh; after that one indexed updated_at lookup
// validates it, so edits apply on the next run without explicit
// invalidation across instances.
type agentCache struct {
	db      dbHandle
	fresh   time.Duration
	mu      sync.Mutex
	items   map[string]*cachedAgent
	loading map[string]*agentLoad
}

// One read per agent can serve all conversations arriving together.
// Closing done publishes the result without holding the cache mutex.
type agentLoad struct {
	done  chan struct{}
	agent *models.Agent
	err   error
	retry bool
}

type cachedAgent struct {
	agent     *models.Agent
	checkedAt time.Time
}

func newAgentCache(db dbHandle, fresh time.Duration) *agentCache {
	return &agentCache{db: db, fresh: fresh, items: map[string]*cachedAgent{}, loading: map[string]*agentLoad{}}
}

func (c *agentCache) invalidate(id string) {
	c.mu.Lock()
	delete(c.items, id)
	// An older in-flight read cannot repopulate the invalidated entry.
	delete(c.loading, id)
	c.mu.Unlock()
}

const maxCachedAgents = 4096

func (c *agentCache) get(ctx context.Context, id string) (*models.Agent, error) {
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		now := time.Now()
		c.mu.Lock()
		item := c.items[id]
		if item != nil && now.Sub(item.checkedAt) < c.fresh {
			c.mu.Unlock()
			return item.agent, nil
		}
		load, waiting := c.loading[id]
		if !waiting {
			load = &agentLoad{done: make(chan struct{})}
			c.loading[id] = load
		}
		c.mu.Unlock()
		if waiting {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-load.done:
			}
		} else {
			c.refresh(ctx, id, item, load, now)
		}
		if !load.retry {
			return load.agent, load.err
		}
	}
}

func (c *agentCache) refresh(ctx context.Context, id string, item *cachedAgent, load *agentLoad, now time.Time) {
	// Unblock waiters even if the database driver panics. An interrupted
	// owner or a concurrent invalidation lets a live caller take over.
	load.retry = true
	defer func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		defer close(load.done)
		if c.loading[id] != load {
			load.retry = true
			return
		}
		delete(c.loading, id)
		if load.retry {
			return
		}
		if errors.Is(load.err, ErrAgentNotFound) {
			delete(c.items, id)
		}
		if load.err != nil {
			return
		}
		if len(c.items) >= maxCachedAgents && c.items[id] == nil {
			clear(c.items)
		}
		c.items[id] = &cachedAgent{agent: load.agent, checkedAt: now}
	}()
	load.agent, load.err = c.lookup(ctx, id, item)
	load.retry = load.err != nil && ctx.Err() != nil
}

func (c *agentCache) lookup(ctx context.Context, id string, item *cachedAgent) (*models.Agent, error) {
	if item != nil {
		ts, err := models.AgentUpdatedAt(ctx, c.db, id)
		if errors.Is(err, models.ErrNotFound) {
			return nil, ErrAgentNotFound
		}
		if err == nil && ts.Equal(item.agent.UpdatedAt) {
			return item.agent, nil
		}
	}
	a, err := models.GetAgent(ctx, c.db, id)
	if errors.Is(err, models.ErrNotFound) {
		return nil, ErrAgentNotFound
	}
	return a, err
}
