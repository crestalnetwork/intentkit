// Package lead runs the team lead: a synthetic agent (never stored in the
// agents table) that talks with a team's members, delegates to the team's
// agents, and manages the team through built-in helper sub-agents
// (agent-manager, task-manager, ...), themselves synthetic agents run
// through call_agent.
//
// Nothing is kept per team beyond a small, TTL-bounded cache of the built
// lead agent record (its prompt embeds the team roster). Tools are built
// once per process; runs share them.
//
// The package also owns the team's IM channels: their configuration, the
// chat bindings of the shared bots, and proactive pushes.
package lead

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/hack-fan/x/xerr"
	"go.uber.org/zap"
	"gorm.io/gorm"

	"github.com/crestalnetwork/intentkit/server/agents"
	"github.com/crestalnetwork/intentkit/server/engine"
	"github.com/crestalnetwork/intentkit/server/links"
	"github.com/crestalnetwork/intentkit/server/models"
	"github.com/crestalnetwork/intentkit/server/tool"
)

// AgentID returns the lead's agent id of a team.
func AgentID(teamID string) string { return models.LeadAgentID(teamID) }

const (
	// cacheTTL bounds how stale a lead record can get on instances that
	// did not see the invalidating write.
	cacheTTL = 10 * time.Minute
	// maxCached bounds the cache; a full cache drops expired entries, then
	// a random eighth (a refill costs a few queries per team).
	maxCached = 1024
	// maxConcurrentPushes bounds the channel pushes in flight per process.
	maxConcurrentPushes = 16
)

// Lead builds and serves team lead runs. It implements api.LeadProvider.
type Lead struct {
	env *tool.Env
	log *zap.Logger

	mu    sync.Mutex
	cache map[string]cachedLead
	// building holds the in-flight builds, so concurrent misses of a team
	// share one.
	building map[string]*buildCall

	// leadTools are the lead's own tools; subAgents its built-in helpers.
	leadTools []*tool.Tool
	// linkTools are the team's linked app accounts (Composio), resolved
	// per run.
	linkTools *tool.Toolset
	subAgents []*subAgent
	bySlug    map[string]*subAgent
	// static is the team-independent part of the lead's rules.
	static string

	pushSlots chan struct{}
	// pushers send on the channels whose services registered one.
	pushers map[string]Pusher
	// installers finish OAuth installs of channels whose services own the
	// exchange.
	installers map[string]Installer
}

type cachedLead struct {
	agent *models.Agent
	at    time.Time
}

type buildCall struct {
	done  chan struct{}
	agent *models.Agent
	err   error
}

// New returns the lead service and registers its cache invalidation on
// agent writes. Call it once per process.
func New(env *tool.Env) *Lead {
	l := &Lead{env: env, log: env.Log.Named("lead"), cache: map[string]cachedLead{},
		building: map[string]*buildCall{}, pushSlots: make(chan struct{}, maxConcurrentPushes), pushers: map[string]Pusher{}, installers: map[string]Installer{}}
	t := l.newTools()
	l.leadTools = []*tool.Tool{t.callAgent, t.teamInfo, t.listTeamAgents, t.listPublic, t.follow, t.unfollow}
	l.linkTools = links.Toolset(env)
	l.subAgents = subAgentDefs(t)
	l.bySlug = make(map[string]*subAgent, len(l.subAgents))
	cat := env.LLM.Catalog()
	for _, d := range l.subAgents {
		d.render(cat)
		l.bySlug[d.slug] = d
	}
	l.static = l.staticInstructions()
	// The lead's prompt lists the team's agents.
	agents.OnChange(func(a *models.Agent) {
		if a.TeamID != nil {
			l.Invalidate(*a.TeamID)
		}
	})
	env.Bus.On(busTopic, l.drop)
	return l
}

// busTopic carries lead invalidations between instances.
const busTopic = "lead"

// Invalidate drops a team's cached lead (roster, skills, identity or
// owner changed), here and on the other instances.
func (l *Lead) Invalidate(teamID string) {
	l.drop(teamID)
	l.env.Bus.Publish(context.Background(), busTopic, teamID)
}

// drop forgets a team's cached lead ("" for every team).
func (l *Lead) drop(teamID string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if teamID == "" {
		clear(l.cache)
		clear(l.building)
		return
	}
	delete(l.cache, teamID)
	// A build in flight may predate the write: let it finish for its
	// waiters, but not into the cache.
	delete(l.building, teamID)
}

var errNotMember = xerr.New(http.StatusForbidden, "Forbidden", "Not a member of this team")

// VerifyMember refuses users who are not members of the team.
func VerifyMember(ctx context.Context, db *gorm.DB, teamID, userID string) error {
	role, err := models.MemberRole(ctx, db, teamID, userID)
	if err != nil {
		return err
	}
	if role == "" {
		return errNotMember
	}
	return nil
}

// LeadRequest prepares a run of the team lead for a member: it binds the
// synthetic lead agent and its tools to the request.
func (l *Lead) LeadRequest(ctx context.Context, teamID, userID string, req engine.Request) (engine.Request, error) {
	if err := VerifyMember(ctx, l.env.DB, teamID, userID); err != nil {
		return req, err
	}
	start := time.Now()
	agent, cold, err := l.agent(ctx, teamID)
	if err != nil {
		return req, err
	}
	if req.Message.AgentID == "" {
		req.Message.AgentID = agent.ID
	}
	if req.TeamID == "" {
		req.TeamID = teamID
	}
	if cold {
		req.Message.ColdStartCost = time.Since(start).Seconds()
	}
	req.Agent = agent
	req.ExtraTools = l.leadTools
	req.ExtraToolsets = append(req.ExtraToolsets, l.linkTools)
	return req, nil
}

// LeadAgent returns the lead's agent record for display.
func (l *Lead) LeadAgent(ctx context.Context, teamID string) (*models.Agent, error) {
	a, _, err := l.agent(ctx, teamID)
	return a, err
}

// agent returns the cached lead agent, building it on a miss; cold reports
// a build. The record is shared by concurrent runs and must not be
// modified.
func (l *Lead) agent(ctx context.Context, teamID string) (a *models.Agent, cold bool, err error) {
	now := time.Now()
	l.mu.Lock()
	if item, ok := l.cache[teamID]; ok && now.Sub(item.at) < cacheTTL {
		l.mu.Unlock()
		return item.agent, false, nil
	}
	if c, ok := l.building[teamID]; ok {
		l.mu.Unlock()
		select {
		case <-c.done:
			return c.agent, true, c.err
		case <-ctx.Done():
			return nil, false, ctx.Err()
		}
	}
	c := &buildCall{done: make(chan struct{})}
	l.building[teamID] = c
	l.mu.Unlock()

	l.runBuild(ctx, teamID, c, now)
	return c.agent, true, c.err
}

// buildTimeout bounds a shared build, which outlives its first caller.
const buildTimeout = 30 * time.Second

// runBuild runs a shared build and publishes it to its waiters, even if
// the build panics.
func (l *Lead) runBuild(ctx context.Context, teamID string, c *buildCall, now time.Time) {
	defer func() {
		if r := recover(); r != nil {
			c.agent, c.err = nil, fmt.Errorf("build team lead: %v", r)
			l.log.Error("lead build panicked", zap.String("team", teamID), zap.Any("panic", r))
		}
		l.mu.Lock()
		if l.building[teamID] == c {
			delete(l.building, teamID)
			if c.err == nil {
				l.store(teamID, c.agent, now)
			}
		}
		l.mu.Unlock()
		close(c.done)
	}()
	// The build is shared: it must not fail because its first caller left.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), buildTimeout)
	defer cancel()
	c.agent, c.err = l.build(ctx, teamID)
}

// store caches a built lead; l.mu is held.
func (l *Lead) store(teamID string, a *models.Agent, now time.Time) {
	if len(l.cache) >= maxCached {
		for k, v := range l.cache {
			if now.Sub(v.at) >= cacheTTL {
				delete(l.cache, k)
			}
		}
		// Still full: drop a random eighth (map order is random).
		for k := range l.cache {
			if len(l.cache) < maxCached-maxCached/8 {
				break
			}
			delete(l.cache, k)
		}
	}
	l.cache[teamID] = cachedLead{agent: a, at: now}
}

// teamOf returns the team a lead tool acts for: the agent's own team (the
// lead and its synthetic helpers belong to the team they serve; helper
// runs carry no calling team).
func teamOf(ctx context.Context) (*tool.Scope, string, error) {
	s := tool.ScopeFrom(ctx)
	team := s.Agent.TeamIDOr("")
	if team == "" {
		return s, "", errors.New("no team_id in context")
	}
	return s, team, nil
}

// teamTool builds a tool acting for the scope's team. Service errors reach
// the model as their message.
func teamTool[In any](spec tool.Spec, fn func(ctx context.Context, s *tool.Scope, teamID string, in In) (tool.Result, error)) *tool.Tool {
	return tool.New(spec, func(ctx context.Context, in In) (tool.Result, error) {
		s, teamID, err := teamOf(ctx)
		if err != nil {
			return tool.Result{}, err
		}
		res, err := fn(ctx, s, teamID, in)
		return res, toolErr(err)
	})
}

// toolErr turns a service error into the message the model reads.
func toolErr(err error) error {
	if e, ok := xerr.As(err); ok {
		return errors.New(e.Message)
	}
	return err
}
