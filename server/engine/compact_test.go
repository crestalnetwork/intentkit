package engine

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"

	"charm.land/fantasy"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/crestalnetwork/intentkit/server/config"
	"github.com/crestalnetwork/intentkit/server/llm"
	"github.com/crestalnetwork/intentkit/server/models"
)

type summaryProbe struct {
	fakeModel
	mu      sync.Mutex
	prompts []string
	reply   func(string) (string, fantasy.FinishReason)
}

func (p *summaryProbe) Generate(_ context.Context, call fantasy.Call) (*fantasy.Response, error) {
	prompt := call.Prompt[len(call.Prompt)-1].Content[0].(fantasy.TextPart).Text
	p.mu.Lock()
	p.prompts = append(p.prompts, prompt)
	p.mu.Unlock()
	text, reason := p.reply(prompt)
	return &fantasy.Response{
		Content:      fantasy.ResponseContent{fantasy.TextContent{Text: text}},
		Usage:        fantasy.Usage{InputTokens: 100, OutputTokens: 10},
		FinishReason: reason,
	}, nil
}

func testCompactor(t *testing.T, p *summaryProbe) *compactor {
	t.Helper()
	info := &llm.ModelInfo{ID: "summary", Provider: llm.ProviderOpenRouter, ContextLength: 100_000, OutputLength: 1_000, Enabled: true}
	reg, err := llm.NewRegistry(&config.LLM{}, llm.NewCatalog([]*llm.ModelInfo{info}), http.DefaultClient)
	require.NoError(t, err)
	reg.Override(info, p)
	return &compactor{model: info, reg: reg}
}

func historyUser(text string) models.StoredMessage {
	return models.StoredMessage{Message: fantasy.NewUserMessage(text)}
}
func historyReply(text string) models.StoredMessage {
	return models.StoredMessage{Message: fantasy.Message{
		Role: fantasy.MessageRoleAssistant, Content: []fantasy.MessagePart{fantasy.TextPart{Text: text}},
	}}
}
func historyTool(id, text string) []models.StoredMessage {
	return []models.StoredMessage{
		{Message: fantasy.Message{Role: fantasy.MessageRoleAssistant, Content: []fantasy.MessagePart{fantasy.ToolCallPart{ToolCallID: id, ToolName: "echo", Input: "{}"}}}},
		{Message: fantasy.Message{Role: fantasy.MessageRoleTool, Content: []fantasy.MessagePart{fantasy.ToolResultPart{ToolCallID: id, Output: fantasy.ToolResultOutputContentText{Text: text}}}}},
	}
}

func BenchmarkPlanCompactionToolLoop(b *testing.B) {
	v := []models.StoredMessage{historyUser("request")}
	for range 1000 {
		v = append(v, historyTool("step", strings.Repeat("a", 128))...)
	}
	b.ReportAllocs()
	for b.Loop() {
		plan, ok := planCompaction(v, 20_000)
		if !ok || len(plan.recent) == 0 || len(plan.progress) == 0 {
			b.Fatal("expected progress compaction")
		}
	}
}

func TestCompactSingleOversizedHistory(t *testing.T) {
	p := &summaryProbe{reply: func(string) (string, fantasy.FinishReason) { return "prior facts", fantasy.FinishReasonStop }}
	c := testCompactor(t, p)
	v := []models.StoredMessage{historyUser("prior question"), historyReply(strings.Repeat("detail ", 800)), historyUser("current question")}
	got, u, ok := c.compact(t.Context(), v, 128)
	require.True(t, ok)
	require.Len(t, got, 2)
	assert.True(t, got[0].IsSummary)
	assert.Equal(t, v[2], got[1])
	require.Len(t, p.prompts, 1)
	assert.NotContains(t, p.prompts[0], "current question")
	assert.EqualValues(t, 100, u.InputTokens)
	assert.Less(t, estimateStored(got), estimateStored(v))
	_, _, ok = c.compact(t.Context(), got, 128)
	assert.False(t, ok)
	assert.Len(t, p.prompts, 1, "a summary alone does not need another summary")
}

func TestCompactKeepsOversizedMessageEnding(t *testing.T) {
	v := []models.StoredMessage{historyUser("start"), historyReply(strings.Repeat("測試片段", 2400) + "final detail"), historyUser("next")}
	for _, failLast := range []bool{false, true} {
		p := &summaryProbe{reply: func(prompt string) (string, fantasy.FinishReason) {
			if failLast && strings.Contains(prompt, "final detail") {
				return "partial", fantasy.FinishReasonLength
			}
			return "prior details", fantasy.FinishReasonStop
		}}
		c := testCompactor(t, p)
		c.model.ContextLength = 5_000
		got, usage, ok := c.compact(t.Context(), v, 128)
		assert.EqualValues(t, len(p.prompts)*100, usage.InputTokens, "count each reported usage once, including the final response")
		assert.Equal(t, !failLast, ok)
		if failLast {
			assert.Nil(t, got, "a bad final chunk must not commit the earlier partial summary")
		}
		require.Greater(t, len(p.prompts), 1)
		assert.Contains(t, p.prompts[len(p.prompts)-1], "final detail")
		for i, prompt := range p.prompts {
			assert.True(t, utf8.ValidString(prompt))
			assert.LessOrEqual(t, estimateText(prompt), 3_750)
			if i > 0 {
				assert.Contains(t, prompt, "prior details")
			}
		}
	}
}

func TestCompactPartialFailurePreservesExactSource(t *testing.T) {
	before := append([]models.StoredMessage{historyUser("start")}, historyTool("first", "important detail")...)
	before = append(before, historyReply("first answer"), historyUser("middle"), historyReply(strings.Repeat("history ", 200)), historyUser("recent"), historyReply("recent answer"))
	current := append([]models.StoredMessage{historyUser("current task")}, historyTool("early", strings.Repeat("work ", 300))...)
	current = append(current, historyTool("recent", "most recent result")...)
	v := append(append([]models.StoredMessage{}, before...), current...)
	for _, failed := range []string{"history", "progress"} {
		t.Run(failed, func(t *testing.T) {
			p := &summaryProbe{reply: func(prompt string) (string, fantasy.FinishReason) {
				if strings.Contains(prompt, "<steps>") == (failed == "progress") {
					return " ", fantasy.FinishReasonStop
				}
				return "short summary", fantasy.FinishReasonStop
			}}
			got, _, ok := testCompactor(t, p).compact(t.Context(), v, 128)
			require.True(t, ok)
			require.Len(t, p.prompts, 2)
			if failed == "history" {
				require.Greater(t, len(got), len(before))
				assert.Equal(t, before, got[:len(before)], "a failed history summary must retain tool pairs")
				assert.Equal(t, current[0], got[len(before)])
				assert.True(t, got[len(before)+1].IsSummary)
			} else {
				require.Greater(t, len(got), len(current))
				assert.Equal(t, current, got[len(got)-len(current):])
			}
			assert.Equal(t, current[len(current)-2:], got[len(got)-2:])
		})
	}
}

func TestCompactRejectsExpandedOrIncompleteSummary(t *testing.T) {
	v := []models.StoredMessage{historyUser("first"), historyReply("one"), historyUser("middle"), historyReply(strings.Repeat("text ", 210)), historyUser("last"), historyReply("last answer"), historyUser("now")}
	for _, tc := range []struct {
		name, text string
		reason     fantasy.FinishReason
	}{
		{"longer", strings.Repeat("text ", 360), fantasy.FinishReasonStop},
		{"truncated", "incomplete", fantasy.FinishReasonLength},
		{"filtered", "partial", fantasy.FinishReasonContentFilter},
		{"empty", "", fantasy.FinishReasonStop},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := &summaryProbe{reply: func(string) (string, fantasy.FinishReason) { return tc.text, tc.reason }}
			_, _, ok := testCompactor(t, p).compact(t.Context(), v, 128)
			assert.False(t, ok, "keep the source intact")
			assert.Len(t, p.prompts, 1)
		})
	}
}
