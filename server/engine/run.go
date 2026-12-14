package engine

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"charm.land/fantasy"
	"go.uber.org/zap"
	"golang.org/x/sync/errgroup"
	"gorm.io/gorm"

	"github.com/crestalnetwork/intentkit/server/llm"
	"github.com/crestalnetwork/intentkit/server/models"
	"github.com/crestalnetwork/intentkit/server/rlock"
	"github.com/crestalnetwork/intentkit/server/tool"
	"github.com/crestalnetwork/intentkit/server/tracing"
)

type dbHandle = *gorm.DB

// Request is one input message to run an agent on.
type Request struct {
	// Message is the input. AgentID, ChatID, UserID, AuthorID, AuthorType,
	// ThreadType, Message, Attachments and AppID are used; ID is generated
	// when empty.
	Message models.ChatMessage
	// TeamID is the team the caller acts for (access and billing).
	TeamID string
	// Payer overrides the billed team (sub-agent calls bill the caller).
	Payer string
	// CallDepth is the sub-agent nesting level (0 for user-facing runs).
	CallDepth int
	// Deltas streams the growing text of agent messages as repeated frames
	// with the same id (web clients replace the frame in place).
	Deltas bool
	// Inherit binds the run to the caller's context: cancelling the caller
	// cancels the run. Otherwise the run outlives a disconnected client.
	Inherit bool
	// WaitTurn waits for an earlier run on the thread (a channel message
	// that reached another instance first) instead of refusing the input
	// as busy. The wait ends with the run timeout, or at shutdown. Waiters
	// in one process go in arrival order; across instances the order of
	// several waiters is best effort.
	WaitTurn bool
	// Agent overrides loading the agent from the database (synthetic
	// agents such as the team lead).
	Agent *models.Agent
	// ExtraTools are bound in addition to the system tools and toolsets.
	ExtraTools []*tool.Tool
	// ExtraToolsets are unregistered toolsets bound in addition (the
	// lead's linked accounts); unavailable ones are skipped.
	ExtraToolsets []*tool.Toolset
}

// Run is a started agent run.
type Run struct {
	frames   chan models.ChatMessage
	detached atomic.Bool
	// Only Execute collects frames. The recorder serializes concurrent
	// tool results before emit, just as it does for a stream.
	collected []models.ChatMessage
}

// Frames yields the run's message frames; the channel closes when the run
// ends.
func (r *Run) Frames() <-chan models.ChatMessage { return r.frames }

// Detach tells the run its consumer is gone; the run continues and its
// frames are dropped.
func (r *Run) Detach() {
	if r.detached.Swap(true) {
		return
	}
	// Drain so a send in flight does not block.
	go func() {
		for range r.frames {
		}
	}()
}

// Stream starts a run and returns its frames.
func (e *Engine) Stream(ctx context.Context, req Request) *Run {
	r := &Run{frames: make(chan models.ChatMessage, 16)}
	e.wg.Go(func() {
		defer close(r.frames)
		e.execute(ctx, r, req)
	})
	return r
}

// Execute runs to completion and returns the persisted output messages
// (pending frames and deltas are dropped).
func (e *Engine) Execute(ctx context.Context, req Request) []models.ChatMessage {
	// The caller already waits for completion. Collect in this goroutine
	// without allocating a streaming queue or sending pending frames.
	e.wg.Add(1)
	defer e.wg.Done()
	req.Deltas = false
	r := &Run{collected: make([]models.ChatMessage, 0, 2)}
	e.execute(ctx, r, req)
	return r.collected
}

// runState is the mutable state of one run.
type runState struct {
	e       *Engine
	r       *Run
	req     Request
	in      *models.ChatMessage
	scope   *tool.Scope
	model   *llm.ModelInfo
	billing BillingRun
	log     *zap.Logger
	last    time.Time // time of the last emitted output (time_cost)
	// view is the model context: stored history plus this run's messages.
	view   []models.StoredMessage
	tokens int // estimated prompt size of view
	// failed is the system message a failed run ended with (trace status).
	failed models.SystemMessageType
	// compactFailedAt is tokens at the last compaction that did not
	// shrink the context (0: none).
	compactFailedAt int
	outputs         int // persisted non-pending outputs
	// lastText is the latest agent reply (trace output).
	lastText string
}

var clearCommand = regexp.MustCompile(`(?i)(@clear|/clear)\b`)

func (e *Engine) execute(ctx context.Context, r *Run, req Request) {
	if !req.Inherit {
		ctx = context.WithoutCancel(ctx)
	}
	in := req.Message
	if in.ID == "" {
		in.ID = models.NewID()
	}
	in.ReplyTo = &in.ID
	in.CreatedAt = time.Now().UTC()
	st := &runState{e: e, r: r, req: req, in: &in, last: time.Now(),
		log: e.log.With(zap.String("agent", in.AgentID), zap.String("chat", in.ChatID))}

	// The thread lock comes before a run slot: a run waiting its turn
	// holds no slot, and a slot holder never waits for a lock.
	key := threadKey{agentID: in.AgentID, chatID: in.ChatID}
	release, err := e.lockThread(ctx, key, req.WaitTurn)
	if err == nil {
		defer release() // before any return, a cancelled caller's too
	}
	switch {
	case ctx.Err() != nil:
		return
	case errors.Is(err, rlock.ErrBusy):
		// Not persisted: the input was not accepted.
		st.emit(st.systemFrame(ctx, models.SysThreadBusy))
		return
	case err != nil:
		st.log.Error("acquire thread lock", zap.Error(err))
		st.emit(st.systemFrame(ctx, models.SysAgentInternalError))
		return
	}

	// Sub-agent runs (the only Inherit runs, set by call_agent) share their
	// caller's slot: the caller blocks while they run, and taking a second
	// slot could deadlock once every slot holds a waiting caller. Depth and
	// fan-out bound them. Inherit is engine-internal, so API callers cannot
	// skip the semaphore.
	if !req.Inherit {
		select {
		case e.slots <- struct{}{}:
			defer func() { <-e.slots }()
		case <-ctx.Done():
			return
		}
	}

	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	ctx, cancelTimeout := context.WithTimeout(ctx, e.runTimeout)
	defer cancelTimeout()
	defer e.cancels.register(key, cancel)()

	if err := models.InsertChatMessage(ctx, e.env.DB, &in); err != nil {
		st.log.Error("save input message", zap.Error(err))
		st.emit(st.systemFrame(ctx, models.SysAgentInternalError))
		return
	}

	if in.AuthorType != models.AuthorInternal && clearCommand.MatchString(strings.TrimSpace(in.Message)) {
		st.clear(ctx)
		return
	}
	st.run(ctx)
}

// lockThread takes the thread's lock, refusing a busy thread at once or,
// with wait, waiting for its turn: as long as the earlier run may last
// plus a crashed holder's lapse, and no longer than the engine runs (a
// wait cut short reads as busy).
func (e *Engine) lockThread(ctx context.Context, key threadKey, wait bool) (func(), error) {
	if !wait {
		return e.locks.Acquire(ctx, lockPrefix+key.String(), 0)
	}
	waitCtx, stop := context.WithCancel(ctx)
	defer stop()
	defer context.AfterFunc(e.stopping, stop)()
	release, err := e.locks.Acquire(waitCtx, lockPrefix+key.String(), e.runTimeout+time.Minute)
	if errors.Is(err, context.Canceled) && e.stopping.Err() != nil {
		err = rlock.ErrBusy
	}
	return release, err
}

func (st *runState) clear(ctx context.Context) {
	if err := st.e.ClearThread(ctx, st.in.AgentID, st.in.ChatID); err != nil {
		st.log.Error("clear thread", zap.Error(err))
		st.fail(ctx, models.SysAgentInternalError)
		return
	}
	st.save(ctx, &models.ChatMessage{AuthorType: models.AuthorAgent, Message: "Memory in context has been cleared."})
}

// run executes the agent on the saved input message.
func (st *runState) run(ctx context.Context) {
	var span *tracing.RunSpan
	var runErr error
	defer func() { st.endTrace(span, runErr) }()
	// Recover before ending the trace and before execute releases the thread lock.
	defer func() {
		if p := recover(); p != nil {
			runErr = fmt.Errorf("panic: %v", p)
			st.log.Error("run panicked", zap.Any("panic", p), zap.Stack("stack"))
			if st.failed == "" {
				saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
				defer cancel()
				st.fail(saveCtx, models.SysAgentInternalError)
			}
		}
	}()
	e, in := st.e, st.in
	agent := st.req.Agent
	if agent == nil {
		var err error
		agent, err = e.agents.get(ctx, in.AgentID)
		if err != nil {
			st.log.Warn("load agent", zap.Error(err))
			st.fail(ctx, models.SysAgentInternalError)
			return
		}
	}
	// The single gate for every entry point (web, channels, tasks,
	// sub-agent calls): archived agents do not run.
	if agent.ArchivedAt != nil {
		st.fail(ctx, models.SysAgentArchived)
		return
	}
	model, err := e.env.LLM.Catalog().Get(agent.Model)
	if err != nil {
		st.log.Warn("resolve model", zap.String("model", agent.Model), zap.Error(err))
		st.fail(ctx, models.SysAgentInternalError)
		return
	}
	st.model = model
	lm, failed := st.languageModel(ctx, agent)
	if failed != "" {
		st.fail(ctx, failed)
		return
	}

	scope := st.buildScope(agent)
	st.scope = scope
	if model.BYOK != "" && scope.Payer != "" && scope.Payer != agent.TeamIDOr("") {
		// Unreachable while BYOK agents stay private: never spend a
		// team's key on another team's run.
		st.log.Warn("byok model run billed to another team", zap.String("payer", scope.Payer))
		st.fail(ctx, models.SysAgentInternalError)
		return
	}
	ctx, span = st.startTrace(ctx, agent)
	st.log = tracing.Context(st.log, ctx)
	st.billing = BillingRun{Agent: agent, Payer: scope.Payer, UserID: scope.UserID, StartMessageID: in.ID}
	scope.ChargeInternalLLM = (&internalCharger{billing: e.billing, run: st.billing, log: st.log}).charge

	if t := unsupportedMedia(model, in.Attachments.Data); t != "" {
		st.fail(ctx, t)
		return
	}
	// The independent loads run concurrently; a billing refusal cancels the
	// rest.
	var (
		files     []fantasy.FilePart
		history   []models.StoredMessage
		agentData *models.AgentData // only feeds the Telegram identity lines
		userInfo  string
		location  = time.UTC
	)
	var refused models.SystemMessageType
	workers, gctx := errgroup.WithContext(ctx)
	g := runTasks{workers}
	g.Go(func() error {
		t, err := e.billing.Precheck(gctx, st.billing)
		if err != nil {
			return fmt.Errorf("billing precheck: %w", err)
		}
		if t != "" {
			refused = t
			return errRefused
		}
		return nil
	})
	g.Go(func() (err error) {
		if files, err = fetchMedia(gctx, e.env.Guarded, in.Attachments.Data); err != nil {
			return fmt.Errorf("fetch media: %w", err)
		}
		return nil
	})
	g.Go(func() (err error) {
		if history, err = models.LoadThread(gctx, e.env.DB, in.AgentID, in.ChatID); err != nil {
			return fmt.Errorf("load thread: %w", err)
		}
		return nil
	})
	if scope.Entrypoint != models.AuthorTrigger && scope.UserID != "" {
		g.Go(func() error {
			userInfo, location = e.userInfoSection(gctx, scope.UserID)
			return nil
		})
	}
	if agent.TelegramEntrypointEnabled != nil && *agent.TelegramEntrypointEnabled {
		g.Go(func() (err error) {
			if agentData, err = models.GetAgentData(gctx, e.env.DB, agent.ID); err != nil {
				st.log.Warn("load agent data", zap.Error(err))
			}
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		// A refusal wins over load errors it may have caused by cancelling.
		if refused != "" {
			st.fail(ctx, refused)
			return
		}
		st.log.Error("prepare run", zap.Error(err))
		st.fail(ctx, models.SysAgentInternalError)
		return
	}

	// The input joins the thread before the model runs, so a failed run
	// still leaves the user's message in context (no media bytes).
	userMsg := fantasy.NewUserMessage(userText(in.Message, in.Attachments.Data, scope.RunStartedAt.In(location)))
	state, err := models.AppendThreadInput(ctx, e.env.DB, in.AgentID, in.ChatID, userMsg)
	if err != nil {
		st.log.Error("append input", zap.Error(err))
		st.fail(ctx, models.SysAgentInternalError)
		return
	}
	turn := userMsg
	for _, f := range files {
		turn.Content = append(turn.Content, f)
	}
	st.view = append(history, models.StoredMessage{Message: turn})
	if state.LastInputTokens > 0 && len(history) > 0 {
		// The provider's count of the last request beats the estimate.
		st.tokens = int(state.LastInputTokens) + estimateMessages([]fantasy.Message{turn})
	} else {
		st.tokens = estimateStored(st.view)
	}
	st.maybeCompact(ctx, state.LastRequestAt)
	scope.Todos = state.Todos.Data

	// Prompt sections and dynamic toolsets (MCP) both do I/O; overlap them.
	var system string
	var tools []*tool.Tool
	prep := runTasks{new(errgroup.Group)}
	prep.Go(func() error { system = e.buildSystemPrompt(ctx, scope, agentData, userInfo); return nil })
	prep.Go(func() error { tools = st.bindTools(ctx); return nil })
	if runErr = prep.Wait(); runErr != nil {
		st.log.Error("build run prompt and tools", zap.Error(runErr))
		st.fail(ctx, models.SysAgentInternalError)
		return
	}

	effort := llm.Effort("")
	if agent.ReasoningEffort != nil {
		effort = llm.Effort(*agent.ReasoningEffort)
	}
	settings := model.ConversationSettings(effort, scope.TeamID, in.AgentID, in.ChatID)
	agentTools := make([]fantasy.AgentTool, len(tools))
	for i, t := range tools {
		agentTools[i] = t
	}
	fa := fantasy.NewAgent(lm, fantasy.WithTools(agentTools...))
	rec := newStepRecorder(st)
	rec.bind(tools)
	maxSteps := e.env.Config.MaxSteps

	toolCtx := tool.WithScope(ctx, scope)
	_, err = fa.Stream(toolCtx, fantasy.AgentStreamCall{
		Messages:        []fantasy.Message{turn},
		ProviderOptions: settings.ProviderOptions,
		MaxOutputTokens: settings.MaxOutputTokens,
		Headers:         settings.Headers,
		StopWhen:        []fantasy.StopCondition{fantasy.StepCountIs(maxSteps)},
		PrepareStep: func(ctx context.Context, _ fantasy.PrepareStepFunctionOptions) (context.Context, fantasy.PrepareStepResult, error) {
			st.maybeCompact(ctx, ptrTime(time.Now()))
			msgs := make([]fantasy.Message, 0, len(st.view)+1)
			msgs = append(msgs, fantasy.NewSystemMessage(system))
			for _, m := range st.view {
				msgs = append(msgs, m.Message)
			}
			if model.CacheBreakpoints() {
				markCacheBreakpoints(msgs)
			}
			return ctx, fantasy.PrepareStepResult{Messages: msgs}, nil
		},
		OnStepStart:      rec.stepStart,
		OnTextDelta:      rec.textDelta,
		OnReasoningDelta: rec.reasoningDelta,
		OnStreamFinish:   rec.streamFinish,
		OnToolCall:       rec.toolCall,
		OnToolResult:     rec.toolResult,
		OnStepFinish:     rec.stepFinish,
		OnRetry:          rec.retry,
	})
	runErr = err
	rec.finish(ctx, err)
}

// languageModel returns the run's model client: a BYOK model runs on its
// team's own key. On failure it returns the system message to end the run
// with.
func (st *runState) languageModel(ctx context.Context, agent *models.Agent) (fantasy.LanguageModel, models.SystemMessageType) {
	reg, model := st.e.env.LLM, st.model
	if model.BYOK == "" {
		lm, err := reg.LanguageModel(ctx, model)
		if err != nil {
			st.log.Error("language model", zap.Error(err))
			return nil, models.SysAgentInternalError
		}
		return lm, ""
	}
	k, err := models.GetTeamLLMKey(ctx, st.e.env.DB, agent.TeamIDOr(""), string(model.BYOK))
	if err != nil {
		st.log.Error("load byok key", zap.Error(err))
		return nil, models.SysAgentInternalError
	}
	if k == nil {
		return nil, models.SysBYOKKeyMissing
	}
	lm, err := reg.BYOKLanguageModel(ctx, model, string(k.APIKey))
	if err != nil {
		st.log.Error("byok language model", zap.Error(err))
		return nil, models.SysAgentInternalError
	}
	return lm, ""
}

// startTrace opens the run's trace span (no-op without tracing).
func (st *runState) startTrace(ctx context.Context, agent *models.Agent) (context.Context, *tracing.RunSpan) {
	if !tracing.Enabled() {
		return ctx, nil
	}
	s, in := st.scope, st.in
	public := "private"
	if agent.IsPublic() {
		public = "public"
	}
	tags := []string{st.e.env.Config.Env, string(s.Entrypoint), public}
	if s.IsSubAgent() {
		tags = append(tags, "subagent")
	}
	meta := map[string]string{"agent_id": agent.ID, "chat_id": in.ChatID}
	if s.TeamID != "" {
		meta["team_id"] = s.TeamID
	}
	if agent.TeamID != nil {
		meta["agent_team_id"] = *agent.TeamID
	}
	if in.AppID != nil {
		meta["app_id"] = *in.AppID
	}
	return tracing.StartRun(ctx, tracing.Run{
		Name: agent.DisplayName(), SessionID: in.AgentID + "-" + in.ChatID, UserID: s.UserID,
		Tags: tags, Metadata: meta, Input: in.Message, Root: !s.IsSubAgent(),
	})
}

// endTrace records the outcome. Session totals are aggregated at query time.
func (st *runState) endTrace(span *tracing.RunSpan, err error) {
	if span == nil {
		return
	}
	if err == nil && st.failed != "" {
		err = errors.New(string(st.failed))
	}
	span.End(st.lastText, err)
}

func ptrTime(t time.Time) *time.Time { return &t }

// buildScope derives the access context of the run.
func (st *runState) buildScope(agent *models.Agent) *tool.Scope {
	in, req, e := st.in, st.req, st.e
	userID := ""
	if in.UserID != nil {
		userID = *in.UserID
	}
	entry := in.ThreadEntrypoint()
	ownTeam := userID == models.SystemID ||
		(agent.Owner != nil && userID != "" && userID == *agent.Owner) ||
		(req.TeamID != "" && agent.TeamID != nil && req.TeamID == *agent.TeamID)
	s := &tool.Scope{
		Agent:            agent,
		TeamID:           req.TeamID,
		UserID:           userID,
		ChatID:           in.ChatID,
		Entrypoint:       entry,
		IsOwnTeam:        ownTeam,
		CallDepth:        req.CallDepth,
		StartAttachments: in.Attachments.Data,
		RunStartedAt:     in.CreatedAt,
		Env:              e.env,
		Caller:           e.caller(st),
	}
	// Resolved even with payment disabled: billing applies the payment
	// flag itself, and the hourly budget limits every payer.
	s.Payer = resolvePayer(agent, in, req)
	s.MemoryScopes = memoryScopes(s)
	return s
}

// resolvePayer picks the team billed for a run: an explicit payer (sub-agent
// calls), the agent's own team for channels where the agent serves the
// public on its owner's behalf, otherwise the calling team.
func resolvePayer(agent *models.Agent, in *models.ChatMessage, req Request) string {
	if req.Payer != "" {
		return req.Payer
	}
	switch in.AuthorType {
	case models.AuthorTelegram, models.AuthorDiscord, models.AuthorTwitter,
		models.AuthorAPI, models.AuthorX402, models.AuthorTrigger:
		return agent.TeamIDOr("")
	}
	return req.TeamID
}

// memoryScopes resolves the long-term memory scopes of a run: none for
// sub-agents; the team scope plus one of cron, channel or user.
func memoryScopes(s *tool.Scope) []tool.MemoryScope {
	if s.IsSubAgent() {
		return nil
	}
	var out []tool.MemoryScope
	team := s.TeamID
	if team == "" && s.IsOwnTeam {
		team = s.AgentTeamID()
	}
	if team != "" {
		out = append(out, tool.MemoryScope{Scope: models.MemoryScopeTeam, Key: team})
	}
	switch {
	case s.Entrypoint == models.AuthorTrigger && strings.HasPrefix(s.ChatID, models.AutonomousChatPrefix):
		out = append(out, tool.MemoryScope{Scope: models.MemoryScopeCron, Key: strings.TrimPrefix(s.ChatID, models.AutonomousChatPrefix)})
	case s.Entrypoint.IsChannel():
		out = append(out, tool.MemoryScope{Scope: models.MemoryScopeChannel, Key: s.ChatID})
	case s.UserID != "":
		out = append(out, tool.MemoryScope{Scope: models.MemoryScopeUser, Key: s.UserID})
	}
	return out
}

// bindTools collects the run's tools: system tools, the agent's enabled
// toolsets and request extras, filtered by the scope's policies.
func (st *runState) bindTools(ctx context.Context) []*tool.Tool {
	e, s := st.e, st.scope
	var candidates []*tool.Tool
	if e.systemTools != nil {
		candidates = append(candidates, e.systemTools(s)...)
	}
	var sets []*tool.Toolset
	for _, name := range s.Agent.Toolsets.Data {
		if ts, ok := tool.Get(name); ok {
			sets = append(sets, ts)
		}
	}
	agentSets := len(sets)
	curated := s.Agent.TeamIDOr("") == models.PredefinedID && s.Agent.Owner != nil && *s.Agent.Owner == models.PredefinedID
	sets = append(sets, st.req.ExtraToolsets...)
	var dynamic []*tool.Toolset
	for i, ts := range sets {
		if !ts.IsAvailable(e.env) {
			continue
		}
		if i < agentSets {
			candidates = append(candidates, ts.Selected(s.Agent)...)
			if curated {
				continue
			}
		} else {
			candidates = append(candidates, ts.Tools...)
		}
		if ts.Resolve != nil {
			dynamic = append(dynamic, ts)
		}
	}
	candidates = append(candidates, st.req.ExtraTools...)
	candidates = append(candidates, st.resolveToolsets(ctx, dynamic)...)
	seen := map[string]bool{}
	var out []*tool.Tool
	for _, t := range candidates {
		if seen[t.Name] || !s.Allowed(t) {
			continue
		}
		seen[t.Name] = true
		out = append(out, t)
	}
	return out
}

// resolveTimeout bounds the tool discovery of dynamic toolsets: a slow
// remote server loses its tools for this run instead of stalling it. A
// variable for tests.
var resolveTimeout = 5 * time.Second

// resolveToolsets collects the per-run tools of dynamic toolsets,
// concurrently and under one deadline.
func (st *runState) resolveToolsets(ctx context.Context, sets []*tool.Toolset) []*tool.Tool {
	if len(sets) == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, resolveTimeout)
	defer cancel()
	found := make([][]*tool.Tool, len(sets))
	var wg sync.WaitGroup
	for i, ts := range sets {
		wg.Go(func() {
			tools, err := resolveTools(ctx, ts, st.scope)
			if err != nil {
				st.log.Warn("resolve toolset", zap.String("toolset", ts.Name), zap.Error(err))
			}
			found[i] = tools
		})
	}
	wg.Wait()
	// Discovery order can vary between requests and invalidate a cached
	// prompt prefix. Keep resolver priority for duplicate names and leave
	// shared resolver results untouched.
	tools := slices.Concat(found...)
	slices.SortStableFunc(tools, func(a, b *tool.Tool) int { return strings.Compare(a.Name, b.Name) })
	return tools
}

func resolveTools(ctx context.Context, ts *tool.Toolset, scope *tool.Scope) (tools []*tool.Tool, err error) {
	defer captureWorkerPanic(&err)
	return ts.Resolve(ctx, scope)
}

// A recovery on the run goroutine cannot catch panics on its workers.
// Preserve the origin stack locally and return the error to the waiting run.
func captureWorkerPanic(err *error) {
	if p := recover(); p != nil {
		*err = fmt.Errorf("run worker panicked: %v\n%s", p, debug.Stack())
	}
}

type runTasks struct{ *errgroup.Group }

func (g runTasks) Go(fn func() error) {
	g.Group.Go(func() (err error) { defer captureWorkerPanic(&err); return fn() })
}

// maybeCompact compacts the view when it exceeds the threshold for the
// thread's idle time, and persists the result.
func (st *runState) maybeCompact(ctx context.Context, lastRequest *time.Time) {
	e := st.e
	if e.compactor == nil || st.model == nil {
		return
	}
	limit, cold := threshold(st.model, lastRequest, time.Now())
	if st.tokens <= limit {
		return
	}
	// After a failed or empty compaction, retry only once the context has
	// grown noticeably, not on every step.
	if st.compactFailedAt > 0 && st.tokens < st.compactFailedAt+limit/10 {
		return
	}
	compacted, usage, ok := e.compactor.compact(ctx, st.view, cold)
	if usage.InputTokens > 0 {
		if err := e.billing.ChargeInternalLLM(ctx, st.billing, e.compactor.model, usage, InternalCharge{Compaction: true}); err != nil {
			st.log.Error("charge compaction", zap.Error(err))
		}
	}
	if !ok {
		st.compactFailedAt = st.tokens
		return
	}
	st.compactFailedAt = 0
	stored := make([]models.StoredMessage, len(compacted))
	for i, m := range compacted {
		stored[i] = models.StoredMessage{IsSummary: m.IsSummary, Message: withoutFiles(m.Message)}
	}
	if err := models.ReplaceThread(ctx, e.env.DB, st.in.AgentID, st.in.ChatID, stored); err != nil {
		st.log.Error("persist compaction", zap.Error(err))
		st.compactFailedAt = st.tokens
		return
	}
	st.view = compacted
	st.tokens = estimateStored(compacted)
	st.log.Info("thread compacted", zap.Int("tokens", st.tokens), zap.Int("messages", len(compacted)))
}

// emit sends a frame to the consumer unless it detached. Pending frames
// (deltas, tool progress) are superseded by later ones, so they are dropped
// rather than wait on a slow consumer; saved messages wait, and a consumer
// that stops reading detaches (the SSE writer has a write deadline).
func (st *runState) emit(m models.ChatMessage) {
	if st.r.collected != nil {
		if !m.Pending {
			st.r.collected = append(st.r.collected, m)
		}
		return
	}
	if st.r.detached.Load() {
		return
	}
	if m.Pending {
		select {
		case st.r.frames <- m:
		default:
		}
		return
	}
	st.r.frames <- m
}

// save persists an output message and emits it.
func (st *runState) save(ctx context.Context, m *models.ChatMessage) {
	st.fill(m)
	if err := models.InsertChatMessage(context.WithoutCancel(ctx), st.e.env.DB, m); err != nil {
		st.log.Error("save output message", zap.Error(err))
	}
	st.outputs++
	st.emit(*m)
}

// fill sets the common fields of an output message.
func (st *runState) fill(m *models.ChatMessage) {
	in := st.in
	if m.ID == "" {
		m.ID = models.NewID()
	}
	m.AgentID, m.ChatID, m.UserID = in.AgentID, in.ChatID, in.UserID
	if m.AuthorID == "" {
		m.AuthorID = in.AgentID
	}
	entry := in.ThreadEntrypoint()
	m.ThreadType = &entry
	m.ReplyTo = &in.ID
	m.AppID = in.AppID
	if m.CreatedAt.IsZero() {
		m.CreatedAt = time.Now().UTC()
	}
}

// systemFrame builds an unsaved system message.
func (st *runState) systemFrame(ctx context.Context, t models.SystemMessageType) models.ChatMessage {
	m := models.ChatMessage{
		AuthorType: models.AuthorSystem,
		Message:    st.e.env.Settings.ErrorMessage(ctx, t),
		ErrorType:  &t,
		TimeCost:   time.Since(st.last).Seconds(),
	}
	st.fill(&m)
	return m
}

// fail persists and emits a system error message.
func (st *runState) fail(ctx context.Context, t models.SystemMessageType) {
	st.failed = t
	m := st.systemFrame(ctx, t)
	st.save(ctx, &m)
}

// errRefused cancels the other pre-run loads when billing refuses a run.
var errRefused = errors.New("run refused")
