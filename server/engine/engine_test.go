package engine

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"charm.land/fantasy"
	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"
	"gorm.io/gorm"

	"github.com/crestalnetwork/intentkit/server/config"
	"github.com/crestalnetwork/intentkit/server/internal/testdb"
	"github.com/crestalnetwork/intentkit/server/llm"
	"github.com/crestalnetwork/intentkit/server/models"
	"github.com/crestalnetwork/intentkit/server/netguard"
	"github.com/crestalnetwork/intentkit/server/tool"
)

// fakeModel is a scripted language model.
type fakeModel struct {
	mu      sync.Mutex
	calls   []fantasy.Call
	script  func(n int, call fantasy.Call) []fantasy.StreamPart
	block   chan struct{}
	started chan struct{}
	summary string
}

func (f *fakeModel) Stream(ctx context.Context, call fantasy.Call) (fantasy.StreamResponse, error) {
	f.mu.Lock()
	n := len(f.calls)
	f.calls = append(f.calls, call)
	f.mu.Unlock()
	parts := f.script(n, call)
	return func(yield func(fantasy.StreamPart) bool) {
		if f.started != nil {
			select {
			case f.started <- struct{}{}:
			default:
			}
		}
		if f.block != nil {
			select {
			case <-ctx.Done():
				yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeError, Error: ctx.Err()})
				return
			case <-f.block:
			}
		}
		for _, p := range parts {
			if !yield(p) {
				return
			}
		}
	}, nil
}

func (f *fakeModel) Generate(context.Context, fantasy.Call) (*fantasy.Response, error) {
	return &fantasy.Response{
		Content: fantasy.ResponseContent{fantasy.TextContent{Text: f.summary}},
		Usage:   fantasy.Usage{InputTokens: 100, OutputTokens: 10},
	}, nil
}

func (f *fakeModel) GenerateObject(context.Context, fantasy.ObjectCall) (*fantasy.ObjectResponse, error) {
	return nil, errors.New("unsupported")
}

func (f *fakeModel) StreamObject(context.Context, fantasy.ObjectCall) (fantasy.ObjectStreamResponse, error) {
	return nil, errors.New("unsupported")
}

func (f *fakeModel) Provider() string { return "fake" }
func (f *fakeModel) Model() string    { return "fake" }

func (f *fakeModel) call(i int) fantasy.Call {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[i]
}

func textParts(text string, in, out int64) []fantasy.StreamPart {
	return []fantasy.StreamPart{
		{Type: fantasy.StreamPartTypeTextStart, ID: "t"},
		{Type: fantasy.StreamPartTypeTextDelta, ID: "t", Delta: text},
		{Type: fantasy.StreamPartTypeTextEnd, ID: "t"},
		{Type: fantasy.StreamPartTypeFinish, Usage: fantasy.Usage{InputTokens: in, OutputTokens: out}, FinishReason: fantasy.FinishReasonStop},
	}
}

func toolParts(id, name, input string) []fantasy.StreamPart {
	return []fantasy.StreamPart{
		{Type: fantasy.StreamPartTypeToolCall, ID: id, ToolCallName: name, ToolCallInput: input},
		{Type: fantasy.StreamPartTypeFinish, Usage: fantasy.Usage{InputTokens: 50, OutputTokens: 5}, FinishReason: fantasy.FinishReasonToolCalls},
	}
}

type echoIn struct {
	Message string `json:"message" description:"text to echo"`
}

var registerOnce sync.Once

func registerTestToolset() {
	registerOnce.Do(func() {
		tool.Register(&tool.Toolset{
			Name: "testkit", Title: "Test kit", Description: "test tools",
			Tools: []*tool.Tool{
				tool.New(tool.Spec{Name: "echo", Description: "Echo a message.", Price: decimal.NewFromInt(2)},
					func(_ context.Context, in echoIn) (tool.Result, error) {
						return tool.Text("echo:" + in.Message), nil
					}),
				tool.New(tool.Spec{Name: "boom", Description: "Always fails."},
					func(context.Context, tool.NoInput) (tool.Result, error) {
						return tool.Result{}, errors.New("kaboom")
					}),
			},
		})
	})
}

// recordingBilling records charges in memory.
type recordingBilling struct {
	NoBilling
	mu     sync.Mutex
	models []string // message ids
	tools  []string // tool names
}

func (b *recordingBilling) ChargeModel(_ context.Context, _ BillingRun, _ *llm.ModelInfo, _ Usage, messageID string) (*Charge, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.models = append(b.models, messageID)
	return &Charge{EventID: "ev-" + messageID, Amount: decimal.NewFromInt(1)}, nil
}

func (b *recordingBilling) ChargeTool(_ context.Context, _ BillingRun, name, _, _ string, price decimal.Decimal, _ *decimal.Decimal) (*Charge, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.tools = append(b.tools, name)
	return &Charge{EventID: "ev-tool", Amount: price}, nil
}

type harness struct {
	e       *Engine
	db      *gorm.DB
	model   *fakeModel
	billing *recordingBilling
	info    *llm.ModelInfo
}

func newHarness(t *testing.T, fm *fakeModel, contextLength int) *harness {
	t.Helper()
	registerTestToolset()
	db := testdb.New(t)
	info := &llm.ModelInfo{ID: "fake", Name: "Fake", Provider: llm.ProviderOpenRouter,
		ContextLength: contextLength, OutputLength: 1000, Enabled: true, TimeoutSeconds: 60}
	reg, err := llm.NewRegistry(&config.LLM{}, llm.NewCatalog([]*llm.ModelInfo{info}), http.DefaultClient)
	require.NoError(t, err)
	reg.Override(info, fm)
	env := &tool.Env{
		Config:   &config.Config{MaxConcurrentRuns: 8, MaxSteps: 10},
		DB:       db,
		HTTP:     http.DefaultClient,
		Guarded:  netguard.NewClient(10 * time.Second),
		LLM:      reg,
		Settings: models.NewSettings(db),
		Log:      zaptest.NewLogger(t),
	}
	b := &recordingBilling{}
	e := New(Options{Env: env, Billing: b})
	agent := &models.Agent{ID: "a1", Model: "fake", Name: new("Tester"),
		Toolsets: models.NewJSONB([]string{"testkit"}), CreatedAt: time.Now(), UpdatedAt: time.Now()}
	require.NoError(t, db.Create(agent).Error)
	return &harness{e: e, db: db, model: fm, billing: b, info: info}
}

func (h *harness) send(chatID, text string, deltas bool) []models.ChatMessage {
	uid := "u1"
	r := h.e.Stream(context.Background(), Request{
		Message: models.ChatMessage{AgentID: "a1", ChatID: chatID, UserID: &uid, AuthorID: uid,
			AuthorType: models.AuthorWeb, Message: text},
		TeamID: "t1",
		Deltas: deltas,
	})
	var frames []models.ChatMessage
	for f := range r.Frames() {
		frames = append(frames, f)
	}
	return frames
}

func TestRunWithToolCall(t *testing.T) {
	fm := &fakeModel{script: func(n int, _ fantasy.Call) []fantasy.StreamPart {
		switch n {
		case 0:
			return toolParts("c1", "echo", `{"message":"hi","display_message":"Echoing"}`)
		case 1:
			return textParts("done: echo:hi", 80, 7)
		default:
			return textParts("second turn", 120, 3)
		}
	}}
	h := newHarness(t, fm, 100_000)
	frames := h.send("chat1", "please echo hi", false)

	require.Len(t, frames, 3, "pending tool frame, tool result, agent reply")
	assert.True(t, frames[0].Pending)
	assert.Equal(t, "Echoing", frames[0].ToolCalls.Data[0].DisplayMessage)
	tm := frames[1]
	assert.Equal(t, models.AuthorTool, tm.AuthorType)
	require.Len(t, tm.ToolCalls.Data, 1)
	tc := tm.ToolCalls.Data[0]
	assert.Equal(t, "echo", tc.Name)
	assert.True(t, *tc.Success)
	assert.Equal(t, "echo:hi", tc.Response)
	assert.Equal(t, map[string]any{"message": "hi"}, tc.Parameters, "display_message is stripped")
	assert.Equal(t, "2", tc.CreditCost.String())
	assert.EqualValues(t, 50, tm.InputTokens, "first tool message carries the step's model usage")
	assert.NotNil(t, tm.CreditEventID)
	agentMsg := frames[2]
	assert.Equal(t, models.AuthorAgent, agentMsg.AuthorType)
	assert.Equal(t, "done: echo:hi", agentMsg.Message)
	assert.EqualValues(t, 87, agentMsg.InputTokens+agentMsg.OutputTokens)

	// The tool received the input without display_message.
	assert.Equal(t, []string{"echo"}, h.billing.tools)
	assert.Len(t, h.billing.models, 2, "each model call is billed once")

	// Chat record: input + tool + agent.
	var count int64
	require.NoError(t, h.db.Model(&models.ChatMessage{}).Where("chat_id = ?", "chat1").Count(&count).Error)
	assert.EqualValues(t, 3, count)

	// Thread: user, assistant(tool call), tool result, assistant(text).
	thread, err := models.LoadThread(context.Background(), h.db, "a1", "chat1")
	require.NoError(t, err)
	require.Len(t, thread, 4)
	assert.Equal(t, fantasy.MessageRoleUser, thread[0].Message.Role)
	assert.Equal(t, fantasy.MessageRoleTool, thread[2].Message.Role)
	assert.Equal(t, h.model.call(0).Prompt[1].Content, h.model.call(1).Prompt[1].Content, "tool steps share the input timestamp")
	assert.Equal(t, h.model.call(0).Prompt[1].Content, thread[0].Message.Content)

	// Second turn sees the history.
	frames = h.send("chat1", "again", false)
	require.Len(t, frames, 1)
	call := h.model.call(2)
	require.Len(t, call.Prompt, 6, "system + 4 history messages + new user message")
	assert.Equal(t, fantasy.MessageRoleSystem, call.Prompt[0].Role)
	assert.Contains(t, call.Prompt[0].Content[0].(fantasy.TextPart).Text, "Your name is Tester.")
	assert.Equal(t, h.model.call(0).Prompt[0].Content, call.Prompt[0].Content, "time stays out of the system prompt")
}

func TestToolErrorIsReportedToModel(t *testing.T) {
	fm := &fakeModel{script: func(n int, call fantasy.Call) []fantasy.StreamPart {
		if n == 0 {
			return toolParts("c1", "boom", `{"display_message":"x"}`)
		}
		return textParts("it failed", 10, 2)
	}}
	h := newHarness(t, fm, 100_000)
	frames := h.send("chat-err", "boom please", false)
	require.Len(t, frames, 3)
	tc := frames[1].ToolCalls.Data[0]
	assert.False(t, *tc.Success)
	assert.Equal(t, "tool error: kaboom", tc.ErrorMessage)
	assert.Empty(t, h.billing.tools, "failed calls are not billed")
}

func TestDeltasReuseMessageID(t *testing.T) {
	fm := &fakeModel{script: func(int, fantasy.Call) []fantasy.StreamPart {
		return []fantasy.StreamPart{
			{Type: fantasy.StreamPartTypeTextStart, ID: "t"},
			{Type: fantasy.StreamPartTypeTextDelta, ID: "t", Delta: "Hel"},
			{Type: fantasy.StreamPartTypeTextDelta, ID: "t", Delta: "lo"},
			{Type: fantasy.StreamPartTypeTextEnd, ID: "t"},
			{Type: fantasy.StreamPartTypeFinish, Usage: fantasy.Usage{InputTokens: 5, OutputTokens: 2}, FinishReason: fantasy.FinishReasonStop},
		}
	}}
	h := newHarness(t, fm, 100_000)
	frames := h.send("chat-delta", "hi", true)
	require.GreaterOrEqual(t, len(frames), 2)
	last := frames[len(frames)-1]
	assert.Equal(t, "Hello", last.Message)
	assert.Equal(t, frames[0].ID, last.ID, "delta frames and the final message share an id")
}

func TestPanicFailsOnlyTheRun(t *testing.T) {
	fm := &fakeModel{script: func(n int, _ fantasy.Call) []fantasy.StreamPart {
		if n == 0 {
			panic("boom")
		}
		return textParts("recovered", 1, 1)
	}}
	h := newHarness(t, fm, 100_000)
	frames := h.send("panic", "one", false)
	require.NotEmpty(t, frames)
	last := frames[len(frames)-1]
	require.NotNil(t, last.ErrorType)
	assert.Equal(t, models.SysAgentInternalError, *last.ErrorType)
	var states int64
	require.NoError(t, h.db.Model(&models.ThreadState{}).Where("agent_id = ? AND chat_id = ?", "a1", "panic").Count(&states).Error)
	assert.EqualValues(t, 1, states, "a thread whose first run failed still gets a state row for the idle cleanup")

	// The thread lock and run slot were released.
	frames = h.send("panic", "two", false)
	require.NotEmpty(t, frames)
	assert.Equal(t, "recovered", frames[len(frames)-1].Message)
}

func TestBusyThreadIsRefused(t *testing.T) {
	fm := &fakeModel{block: make(chan struct{}), started: make(chan struct{}, 1),
		script: func(int, fantasy.Call) []fantasy.StreamPart { return textParts("ok", 1, 1) }}
	h := newHarness(t, fm, 100_000)
	uid := "u1"
	first := h.e.Stream(context.Background(), Request{Message: models.ChatMessage{AgentID: "a1", ChatID: "busy",
		UserID: &uid, AuthorID: uid, AuthorType: models.AuthorWeb, Message: "one"}})
	<-fm.started
	frames := h.send("busy", "two", false)
	require.Len(t, frames, 1)
	assert.Equal(t, models.SysThreadBusy, *frames[0].ErrorType)
	close(fm.block)
	for range first.Frames() {
	}
}

func TestWaitTurnRunsAfterTheBusyRun(t *testing.T) {
	fm := &fakeModel{block: make(chan struct{}), started: make(chan struct{}, 1),
		script: func(n int, _ fantasy.Call) []fantasy.StreamPart { return textParts(fmt.Sprintf("reply %d", n), 1, 1) }}
	h := newHarness(t, fm, 100_000)
	uid := "u1"
	req := func(text string) Request {
		return Request{Message: models.ChatMessage{AgentID: "a1", ChatID: "turn", UserID: &uid, AuthorID: uid,
			AuthorType: models.AuthorTelegram, Message: text}, TeamID: "t1", WaitTurn: true}
	}
	first := h.e.Stream(context.Background(), req("one"))
	<-fm.started
	second := h.e.Stream(context.Background(), req("two"))
	select {
	case f := <-second.Frames():
		t.Fatalf("the waiting run answered before its turn: %+v", f)
	case <-time.After(300 * time.Millisecond):
	}
	close(fm.block)
	for range first.Frames() {
	}
	var got []string
	for f := range second.Frames() {
		require.Nil(t, f.ErrorType)
		got = append(got, f.Message)
	}
	assert.Equal(t, []string{"reply 1"}, got)

	var history []string
	require.NoError(t, h.db.Model(&models.ChatMessage{}).Where("chat_id = ?", "turn").Order("created_at").
		Pluck("message", &history).Error)
	// Messages keep their arrival time; the second run saw the first reply.
	assert.Equal(t, []string{"one", "two", "reply 0", "reply 1"}, history)
	fm.mu.Lock()
	defer fm.mu.Unlock()
	require.Len(t, fm.calls, 2)
	assert.Contains(t, fmt.Sprint(fm.calls[1].Prompt), "reply 0")
}

func TestWaitTurnEndsAtShutdown(t *testing.T) {
	fm := &fakeModel{block: make(chan struct{}), started: make(chan struct{}, 1),
		script: func(int, fantasy.Call) []fantasy.StreamPart { return textParts("ok", 1, 1) }}
	h := newHarness(t, fm, 100_000)
	ctx, stop := context.WithCancel(context.Background())
	h.e.Start(ctx)
	uid := "u1"
	req := Request{Message: models.ChatMessage{AgentID: "a1", ChatID: "down", UserID: &uid, AuthorID: uid,
		AuthorType: models.AuthorTelegram, Message: "one"}, TeamID: "t1", WaitTurn: true}
	first := h.e.Stream(context.Background(), req)
	<-fm.started
	req.Message.Message = "two"
	second := h.e.Stream(context.Background(), req)
	time.Sleep(100 * time.Millisecond)
	stop()
	var frames []models.ChatMessage
	for f := range second.Frames() {
		frames = append(frames, f)
	}
	require.Len(t, frames, 1)
	assert.Equal(t, models.SysThreadBusy, *frames[0].ErrorType)
	close(fm.block)
	for range first.Frames() {
	}
}

func TestCancelStopsRun(t *testing.T) {
	fm := &fakeModel{block: make(chan struct{}), started: make(chan struct{}, 1),
		script: func(int, fantasy.Call) []fantasy.StreamPart { return textParts("never", 1, 1) }}
	h := newHarness(t, fm, 100_000)
	uid := "u1"
	r := h.e.Stream(context.Background(), Request{Message: models.ChatMessage{AgentID: "a1", ChatID: "cancel",
		UserID: &uid, AuthorID: uid, AuthorType: models.AuthorWeb, Message: "wait"}})
	<-fm.started
	assert.True(t, h.e.Cancel(context.Background(), "a1", "cancel"))
	var frames []models.ChatMessage
	for f := range r.Frames() {
		frames = append(frames, f)
	}
	assert.Empty(t, frames, "cancel notice is saved, not streamed")
	var msg models.ChatMessage
	require.NoError(t, h.db.Where("chat_id = ? AND author_type = ?", "cancel", "system").Take(&msg).Error)
	assert.Equal(t, "User cancelled the conversation", msg.Message)
}

func TestClearCommand(t *testing.T) {
	fm := &fakeModel{script: func(int, fantasy.Call) []fantasy.StreamPart { return textParts("hi", 1, 1) }}
	h := newHarness(t, fm, 100_000)
	h.send("clr", "hello", false)
	frames := h.send("clr", "/clear", false)
	require.Len(t, frames, 1)
	assert.Equal(t, "Memory in context has been cleared.", frames[0].Message)
	thread, err := models.LoadThread(context.Background(), h.db, "a1", "clr")
	require.NoError(t, err)
	assert.Empty(t, thread)
}

func TestCompactionSummarizesOldRounds(t *testing.T) {
	long := strings.Repeat("lorem ipsum dolor sit amet ", 400) // ~2.7k tokens
	fm := &fakeModel{summary: "SUMMARY OF EARLIER TALK",
		script: func(int, fantasy.Call) []fantasy.StreamPart { return textParts(long, 0, 0) }}
	// Tiny context: cold threshold = min(20k, warm=2.5k, hot=4k) = 2.5k.
	h := newHarness(t, fm, 5_000)
	for i := range 4 {
		frames := h.send("cmp", "question "+string(rune('a'+i)), false)
		require.NotEmpty(t, frames)
	}
	thread, err := models.LoadThread(context.Background(), h.db, "a1", "cmp")
	require.NoError(t, err)
	var summaries int
	for _, m := range thread {
		if m.IsSummary {
			summaries++
			assert.NotContains(t, m.Message.Content[0].(fantasy.TextPart).Text, "<current_time ")
		}
	}
	assert.Contains(t, thread[len(thread)-2].Message.Content[0].(fantasy.TextPart).Text, "question d\n\n<current_time ")
	assert.Positive(t, summaries, "older rounds were summarized")
	assert.Less(t, len(thread), 8, "thread shrank below 4 full rounds")
}

func TestStepLimitPreservesToolResultSize(t *testing.T) {
	fm := &fakeModel{script: func(int, fantasy.Call) []fantasy.StreamPart {
		input := fmt.Sprintf(`{"message":"%s","display_message":"Echoing"}`, strings.Repeat("x", 4_000))
		return toolParts("c1", "echo", input)
	}}
	h := newHarness(t, fm, 100_000)
	h.e.env.Config.MaxSteps = 1
	require.NotEmpty(t, h.send("limit", "question", false))
	thread, err := models.LoadThread(t.Context(), h.db, "a1", "limit")
	require.NoError(t, err)
	require.NotEmpty(t, thread)
	last := thread[len(thread)-1]
	require.Equal(t, fantasy.MessageRoleTool, last.Message.Role)
	state, err := models.GetThreadState(t.Context(), h.db, "a1", "limit")
	require.NoError(t, err)
	// The provider's 50 input + 5 output tokens precede the tool result.
	assert.EqualValues(t, 55+estimateStored([]models.StoredMessage{last}), state.LastInputTokens)
}

func TestCompactionWithoutProviderInputCounts(t *testing.T) {
	fm := &fakeModel{summary: "summary of earlier results", script: func(n int, _ fantasy.Call) []fantasy.StreamPart {
		if n < 3 {
			input := fmt.Sprintf(`{"message":"%s","display_message":"Echoing"}`, strings.Repeat("x", 3750))
			parts := toolParts(fmt.Sprintf("c%d", n), "echo", input)
			parts[len(parts)-1].Usage = fantasy.Usage{OutputTokens: 5}
			return parts
		}
		return textParts("done", 0, 1)
	}}
	h := newHarness(t, fm, 5_000)
	require.NotEmpty(t, h.send("missing", "question", false))
	thread, err := models.LoadThread(t.Context(), h.db, "a1", "missing")
	require.NoError(t, err)
	require.GreaterOrEqual(t, len(thread), 5)
	assert.True(t, thread[1].IsSummary, "the growing tool loop must still trigger progress compaction")
	assert.Equal(t, fantasy.MessageRoleTool, thread[len(thread)-2].Message.Role)
	state, err := models.GetThreadState(t.Context(), h.db, "a1", "missing")
	require.NoError(t, err)
	assert.Zero(t, state.LastInputTokens, "ignore output-only counts when resuming the conversation")
}

func TestConcurrentAgentCacheRefresh(t *testing.T) {
	db := testdb.New(t)
	require.NoError(t, db.Create(&models.Agent{ID: "refresh", Model: "fake"}).Error)
	cache := newAgentCache(db, time.Nanosecond)
	_, err := cache.get(t.Context(), "refresh")
	require.NoError(t, err)
	var wg sync.WaitGroup
	for range 6 {
		wg.Go(func() {
			for range 10 {
				if _, err := cache.get(t.Context(), "refresh"); err != nil {
					t.Error(err)
					return
				}
			}
		})
	}
	wg.Wait()
}

type panicOnFirstPrecheck struct {
	NoBilling
	once sync.Once
}

func (b *panicOnFirstPrecheck) Precheck(context.Context, BillingRun) (models.SystemMessageType, error) {
	b.once.Do(func() { panic("billing worker failed") })
	return "", nil
}

func TestRunWorkerPanicReleasesThread(t *testing.T) {
	h := newHarness(t, &fakeModel{script: func(int, fantasy.Call) []fantasy.StreamPart { return textParts("ok", 1, 1) }}, 100_000)
	h.e.billing = &panicOnFirstPrecheck{}
	failed := h.send("worker", "one", false)
	require.NotEmpty(t, failed)
	assert.Equal(t, new(models.SysAgentInternalError), failed[len(failed)-1].ErrorType)
	next := h.send("worker", "two", false)
	require.NotEmpty(t, next)
	assert.Equal(t, "ok", next[len(next)-1].Message)
}
