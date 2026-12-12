package llm

import (
	"context"
	"strings"

	"charm.land/fantasy"
)

// ResponseText joins every text part of a response. fantasy's
// ResponseContent.Text returns only the first part, which drops text when a
// provider splits the answer (e.g. around a citation or reasoning block).
func ResponseText(content fantasy.ResponseContent) string {
	var b strings.Builder
	for _, c := range content {
		if t, ok := fantasy.AsContentType[fantasy.TextContent](c); ok {
			b.WriteString(t.Text)
		}
	}
	return b.String()
}

// Usage is a model call's token usage with input counted in full.
type Usage struct {
	// InputTokens includes cached and cache-written input.
	InputTokens       int64
	OutputTokens      int64
	CachedInputTokens int64
}

// Add accumulates o into u.
func (u *Usage) Add(o Usage) {
	u.InputTokens += o.InputTokens
	u.OutputTokens += o.OutputTokens
	u.CachedInputTokens += o.CachedInputTokens
}

// NormalizeUsage converts fantasy usage to totals with the cached part.
// Providers disagree on what fantasy's InputTokens holds: the OpenAI-style
// and Anthropic providers exclude cache reads and writes, while the Google
// provider reports Gemini's promptTokenCount, which already includes them.
func (m *ModelInfo) NormalizeUsage(u fantasy.Usage) Usage {
	input := u.InputTokens
	if m == nil || m.Provider != ProviderGoogle {
		input += u.CacheReadTokens + u.CacheCreationTokens
	}
	return Usage{InputTokens: input, OutputTokens: u.OutputTokens, CachedInputTokens: u.CacheReadTokens}
}

// Complete runs one non-streaming completion with reasoning off (internal
// work such as titles, summaries and cleanup) and returns its text and
// normalized usage. system may be empty.
func (r *Registry) Complete(ctx context.Context, info *ModelInfo, system, user string) (string, Usage, error) {
	lm, err := r.LanguageModel(ctx, info)
	if err != nil {
		return "", Usage{}, err
	}
	prompt := make(fantasy.Prompt, 0, 2)
	if system != "" {
		prompt = append(prompt, fantasy.NewSystemMessage(system))
	}
	prompt = append(prompt, fantasy.NewUserMessage(user))
	settings := info.CallSettings(EffortNone, "")
	resp, err := lm.Generate(ctx, fantasy.Call{
		Prompt:          prompt,
		ProviderOptions: settings.ProviderOptions,
		MaxOutputTokens: settings.MaxOutputTokens,
	})
	if err != nil {
		return "", Usage{}, err
	}
	return ResponseText(resp.Content), info.NormalizeUsage(resp.Usage), nil
}
