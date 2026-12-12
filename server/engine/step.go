package engine

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"charm.land/fantasy"
	"charm.land/fantasy/providers/anthropic"
	"go.uber.org/zap"

	"github.com/crestalnetwork/intentkit/server/models"
	"github.com/crestalnetwork/intentkit/server/textutil"
	"github.com/crestalnetwork/intentkit/server/tool"
)

// deltaInterval throttles streamed text frames.
const deltaInterval = 120 * time.Millisecond

// maxRecordedResponse caps a tool response stored on the chat message (the
// model always receives the full response).
const maxRecordedResponse = 1000

// stepRecorder turns the agent loop callbacks into chat messages, thread
// rows and charges. Tool results may arrive concurrently.
type stepRecorder struct {
	st    *runState
	tools map[string]*tool.Tool

	mu         sync.Mutex
	steps      int
	agentID    string // id of this step's agent message (stable across deltas)
	pendingID  string // id of this step's pending tool frame (web clients)
	text       strings.Builder
	reasoning  strings.Builder
	lastDelta  time.Time
	usage      fantasy.Usage
	calls      []fantasy.ToolCallContent
	usageSaved bool // the step's model usage is recorded on a message
	lastCalls  bool // the last finished step called tools
}

func newStepRecorder(st *runState) *stepRecorder {
	return &stepRecorder{st: st, tools: map[string]*tool.Tool{}}
}

func (r *stepRecorder) bind(tools []*tool.Tool) {
	for _, t := range tools {
		r.tools[t.Name] = t
	}
}

func (r *stepRecorder) stepStart(int) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.steps++
	r.agentID = models.NewID()
	r.pendingID = models.NewID()
	r.text.Reset()
	r.reasoning.Reset()
	r.usage = fantasy.Usage{}
	r.calls = nil
	r.usageSaved = false
	return nil
}

// retry drops the partial output of a failed attempt; the frame id is kept
// so clients replace what they showed.
func (r *stepRecorder) retry(err *fantasy.ProviderError, delay time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.text.Reset()
	r.reasoning.Reset()
	r.st.log.Warn("model step retry", zap.Error(err), zap.Duration("delay", delay))
}

func (r *stepRecorder) textDelta(_, delta string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.text.WriteString(delta)
	if r.st.req.Deltas && time.Since(r.lastDelta) >= deltaInterval {
		r.lastDelta = time.Now()
		m := models.ChatMessage{ID: r.agentID, AuthorType: models.AuthorAgent, Message: r.text.String(), Model: &r.st.model.ID}
		r.st.fill(&m)
		r.st.emit(m)
	}
	return nil
}

func (r *stepRecorder) reasoningDelta(_, delta string) error {
	r.mu.Lock()
	r.reasoning.WriteString(delta)
	r.mu.Unlock()
	return nil
}

// streamFinish runs when the model stream of a step ends, before its tools
// run. A step with text gets its agent message now, so it precedes the
// step's tool messages.
func (r *stepRecorder) streamFinish(usage fantasy.Usage, _ fantasy.FinishReason, _ fantasy.ProviderMetadata) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.usage = usage
	text := strings.TrimSpace(r.text.String())
	if text == "" {
		return nil
	}
	m := &models.ChatMessage{
		ID:         r.agentID,
		AuthorType: models.AuthorAgent,
		Message:    text,
		Thinking:   nonEmpty(strings.TrimSpace(r.reasoning.String())),
	}
	r.attachUsage(m)
	r.st.save(context.Background(), m)
	r.st.last = time.Now()
	r.st.lastText = text
	return nil
}

// attachUsage records the step's model usage and charge on m (once per
// step). Caller holds mu.
func (r *stepRecorder) attachUsage(m *models.ChatMessage) {
	st := r.st
	u := r.st.model.NormalizeUsage(r.usage)
	m.Model = &st.model.ID
	m.InputTokens, m.OutputTokens, m.CachedInputTokens = u.InputTokens, u.OutputTokens, u.CachedInputTokens
	m.TimeCost = time.Since(st.last).Seconds()
	if m.ID == "" {
		m.ID = models.NewID()
	}
	charge, err := st.e.billing.ChargeModel(context.Background(), st.billing, st.model, u, m.ID)
	if err != nil {
		st.log.Error("charge model", zap.Error(err))
	}
	if charge != nil {
		m.CreditEventID = &charge.EventID
		amount := charge.Amount
		m.CreditCost = &amount
	}
	r.usageSaved = true
}

func (r *stepRecorder) toolCall(tc fantasy.ToolCallContent) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	st := r.st
	if len(r.calls) == 0 && !r.usageSaved {
		if thinking := strings.TrimSpace(r.reasoning.String()); thinking != "" {
			st.save(context.Background(), &models.ChatMessage{AuthorType: models.AuthorThinking, Message: thinking, Model: &st.model.ID})
		}
	}
	r.calls = append(r.calls, tc)
	// Web clients get one pending frame per step, re-sent with every new
	// call (same id, replaced in place); channel bots get one per call.
	frameCalls := []fantasy.ToolCallContent{tc}
	id := models.NewID()
	if st.req.Deltas {
		frameCalls, id = r.calls, r.pendingID
	}
	calls := make([]models.ToolCall, 0, len(frameCalls))
	for _, c := range frameCalls {
		args, display := tool.ParseArgs(c.Input)
		calls = append(calls, models.ToolCall{ID: c.ToolCallID, Name: c.ToolName, Parameters: args, DisplayMessage: display})
	}
	m := models.ChatMessage{ID: id, AuthorType: models.AuthorTool, ToolCalls: models.NewJSONB(calls), Pending: true}
	st.fill(&m)
	st.emit(m)
	return nil
}

func (r *stepRecorder) toolResult(res fantasy.ToolResultContent) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	st := r.st
	var call fantasy.ToolCallContent
	for _, c := range r.calls {
		if c.ToolCallID == res.ToolCallID {
			call = c
		}
	}
	args, display := tool.ParseArgs(call.Input)
	tc := models.ToolCall{ID: res.ToolCallID, Name: res.ToolName, Parameters: args, DisplayMessage: display}
	success := true
	switch out := res.Result.(type) {
	case fantasy.ToolResultOutputContentError:
		success = false
		if out.Error != nil {
			tc.ErrorMessage = out.Error.Error()
		}
	case fantasy.ToolResultOutputContentText:
		tc.Response = st.recordable(out.Text)
	case fantasy.ToolResultOutputContentMedia:
		tc.Response = st.recordable(out.Text)
	}
	tc.Success = &success

	var meta tool.Metadata
	if res.ClientMetadata != "" {
		_ = json.Unmarshal([]byte(res.ClientMetadata), &meta)
	}
	m := &models.ChatMessage{ID: models.NewID(), AuthorType: models.AuthorTool}
	if len(meta.Attachments) > 0 {
		m.Attachments = models.NewJSONB(meta.Attachments)
	}
	if success {
		price := tool.DefaultPrice
		if t, ok := r.tools[res.ToolName]; ok {
			price = t.Price
		}
		charge, err := st.e.billing.ChargeTool(context.Background(), st.billing, res.ToolName, res.ToolCallID, m.ID, price, meta.CostUSD)
		if err != nil {
			st.log.Error("charge tool", zap.String("tool", res.ToolName), zap.Error(err))
		}
		if charge != nil {
			tc.CreditEventID = charge.EventID
			amount := charge.Amount
			tc.CreditCost = &amount
		}
	}
	m.ToolCalls = models.NewJSONB([]models.ToolCall{tc})
	if !r.usageSaved {
		// The first tool message of a text-less step carries the step's
		// model usage, so every model call is billed exactly once.
		r.attachUsage(m)
	} else {
		m.TimeCost = time.Since(st.last).Seconds()
	}
	st.save(context.Background(), m)
	st.last = time.Now()
	return nil
}

// recordable shortens a tool response for the chat record.
func (st *runState) recordable(s string) string {
	if st.e.env.Config.Debug {
		return s
	}
	return textutil.Shorten(s, maxRecordedResponse)
}

// stepFinish persists the step to the thread and updates the size estimate.
func (r *stepRecorder) stepFinish(step fantasy.StepResult) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	st := r.st
	ctx := context.Background()
	if !r.usageSaved {
		// Neither text nor tools: still a billed model call.
		u := r.st.model.NormalizeUsage(r.usage)
		if _, err := st.e.billing.ChargeModel(ctx, st.billing, st.model, u, r.agentID); err != nil {
			st.log.Error("charge model", zap.Error(err))
		}
		r.usageSaved = true
	}
	msgs := make([]fantasy.Message, 0, len(step.Messages))
	for _, m := range step.Messages {
		msgs = append(msgs, withoutFiles(m))
	}
	if err := persistStep(ctx, st, msgs); err != nil {
		st.log.Error("persist step", zap.Error(err))
	}
	for _, m := range step.Messages {
		st.view = append(st.view, models.StoredMessage{Message: m})
	}
	u := r.st.model.NormalizeUsage(step.Usage)
	var toolMsgs []fantasy.Message
	for _, m := range step.Messages {
		if m.Role == fantasy.MessageRoleTool {
			toolMsgs = append(toolMsgs, m)
		}
	}
	st.tokens = int(u.InputTokens+u.OutputTokens) + estimateMessages(toolMsgs)
	r.lastCalls = len(step.Content.ToolCalls()) > 0
	if err := models.RecordRequest(ctx, st.e.env.DB, st.in.AgentID, st.in.ChatID, u.InputTokens+u.OutputTokens, time.Now().UTC()); err != nil {
		st.log.Warn("record request", zap.Error(err))
	}
	return nil
}

func persistStep(ctx context.Context, st *runState, msgs []fantasy.Message) error {
	return models.AppendThread(ctx, st.e.env.DB, st.in.AgentID, st.in.ChatID, msgs...)
}

// finish reports how the run ended.
func (r *stepRecorder) finish(ctx context.Context, err error) {
	st := r.st
	saveCtx := context.WithoutCancel(ctx)
	switch {
	case err == nil:
		if r.lastCalls && r.steps >= st.e.env.Config.MaxSteps {
			st.fail(saveCtx, models.SysStepLimitExceeded)
		} else if st.outputs == 0 {
			st.log.Warn("run produced no output")
			st.fail(saveCtx, models.SysAgentInternalError)
		}
	case errors.Is(context.Cause(ctx), errCancelled):
		m := &models.ChatMessage{AuthorType: models.AuthorSystem, Message: "User cancelled the conversation"}
		st.fill(m)
		if err := models.InsertChatMessage(saveCtx, st.e.env.DB, m); err != nil {
			st.log.Error("save cancel message", zap.Error(err))
		}
	case isTimeout(ctx, err):
		st.log.Warn("run timed out", zap.Error(err))
		st.fail(saveCtx, models.SysTimeoutError)
	case st.model.BYOK != "" && keyRefused(err):
		st.log.Warn("byok key refused", zap.Error(err))
		st.fail(saveCtx, models.SysBYOKKeyRefused)
	default:
		st.log.Error("run failed", zap.Error(err))
		st.fail(saveCtx, models.SysAgentInternalError)
	}
}

func isTimeout(ctx context.Context, err error) bool {
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return true
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return true
	}
	var pe *fantasy.ProviderError
	return errors.As(err, &pe) && pe.StatusCode == 408
}

// keyRefused reports a provider refusing the API key: invalid, out of
// credit or over its rate or plan limits.
func keyRefused(err error) bool {
	var pe *fantasy.ProviderError
	if !errors.As(err, &pe) {
		return false
	}
	switch pe.StatusCode {
	case http.StatusUnauthorized, http.StatusPaymentRequired, http.StatusForbidden, http.StatusTooManyRequests:
		return true
	}
	return false
}

func nonEmpty(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// markCacheBreakpoints tags the system message and the last message for
// Anthropic prompt caching (5 minute ephemeral cache).
func markCacheBreakpoints(msgs []fantasy.Message) {
	if len(msgs) == 0 {
		return
	}
	opts := anthropic.NewProviderCacheControlOptions(&anthropic.ProviderCacheControlOptions{
		CacheControl: anthropic.CacheControl{Type: "ephemeral"},
	})
	for _, i := range []int{0, len(msgs) - 1} {
		m := msgs[i]
		po := fantasy.ProviderOptions{}
		for k, v := range m.ProviderOptions {
			po[k] = v
		}
		for k, v := range opts {
			po[k] = v
		}
		m.ProviderOptions = po
		msgs[i] = m
	}
}
