// Package fakellm is a scripted fantasy.LanguageModel for tests.
package fakellm

import (
	"context"
	"errors"
	"sync"

	"charm.land/fantasy"
)

// Model replays scripted stream parts. Script receives the call index and
// the call; Text is returned by Generate (summaries, titles).
type Model struct {
	Script func(n int, call fantasy.Call) []fantasy.StreamPart
	Text   string

	mu    sync.Mutex
	calls []fantasy.Call
}

// Stream implements fantasy.LanguageModel.
func (m *Model) Stream(_ context.Context, call fantasy.Call) (fantasy.StreamResponse, error) {
	m.mu.Lock()
	n := len(m.calls)
	m.calls = append(m.calls, call)
	m.mu.Unlock()
	var parts []fantasy.StreamPart
	if m.Script != nil {
		parts = m.Script(n, call)
	}
	return func(yield func(fantasy.StreamPart) bool) {
		for _, p := range parts {
			if !yield(p) {
				return
			}
		}
	}, nil
}

// Generate implements fantasy.LanguageModel.
func (m *Model) Generate(_ context.Context, call fantasy.Call) (*fantasy.Response, error) {
	m.mu.Lock()
	m.calls = append(m.calls, call)
	m.mu.Unlock()
	return &fantasy.Response{
		Content: fantasy.ResponseContent{fantasy.TextContent{Text: m.Text}},
		Usage:   fantasy.Usage{InputTokens: 100, OutputTokens: 10},
	}, nil
}

// GenerateObject implements fantasy.LanguageModel.
func (*Model) GenerateObject(context.Context, fantasy.ObjectCall) (*fantasy.ObjectResponse, error) {
	return nil, errors.New("unsupported")
}

// StreamObject implements fantasy.LanguageModel.
func (*Model) StreamObject(context.Context, fantasy.ObjectCall) (fantasy.ObjectStreamResponse, error) {
	return nil, errors.New("unsupported")
}

// Provider implements fantasy.LanguageModel.
func (*Model) Provider() string { return "fake" }

// Model implements fantasy.LanguageModel.
func (*Model) Model() string { return "fake" }

// Calls returns the calls received so far.
func (m *Model) Calls() []fantasy.Call {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]fantasy.Call(nil), m.calls...)
}

// TextParts is a complete text reply.
func TextParts(text string) []fantasy.StreamPart {
	return []fantasy.StreamPart{
		{Type: fantasy.StreamPartTypeTextStart, ID: "t"},
		{Type: fantasy.StreamPartTypeTextDelta, ID: "t", Delta: text},
		{Type: fantasy.StreamPartTypeTextEnd, ID: "t"},
		{Type: fantasy.StreamPartTypeFinish, Usage: fantasy.Usage{InputTokens: 100, OutputTokens: 10}, FinishReason: fantasy.FinishReasonStop},
	}
}

// ToolParts is a single tool call.
func ToolParts(id, name, input string) []fantasy.StreamPart {
	return []fantasy.StreamPart{
		{Type: fantasy.StreamPartTypeToolCall, ID: id, ToolCallName: name, ToolCallInput: input},
		{Type: fantasy.StreamPartTypeFinish, Usage: fantasy.Usage{InputTokens: 50, OutputTokens: 5}, FinishReason: fantasy.FinishReasonToolCalls},
	}
}
