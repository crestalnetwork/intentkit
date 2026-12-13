package llm

import (
	"context"
	"errors"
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

// CheckCompletion rejects partial generations before they can replace saved
// context. Some compatible endpoints omit the finish reason on success.
func CheckCompletion(resp *fantasy.Response) error {
	if resp == nil {
		return errors.New("missing model response")
	}
	switch resp.FinishReason {
	case fantasy.FinishReasonStop, fantasy.FinishReasonUnknown, "":
		return nil
	default:
		return errors.New("incomplete model response")
	}
}

// CompletedText joins the text of a successful internal model call.
func CompletedText(resp *fantasy.Response) (string, error) {
	if err := CheckCompletion(resp); err != nil {
		return "", err
	}
	return ResponseText(resp.Content), nil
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
// normalized usage. Preserve reported usage even if the provider stopped
// partway through the output. system may be empty.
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
	var usage Usage
	if resp != nil {
		usage = info.NormalizeUsage(resp.Usage)
	}
	text, err := CompletedText(resp)
	return text, usage, err
}
