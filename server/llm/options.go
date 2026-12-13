package llm

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"strings"

	"charm.land/fantasy"
	"charm.land/fantasy/providers/anthropic"
	"charm.land/fantasy/providers/google"
	"charm.land/fantasy/providers/openai"
	"charm.land/fantasy/providers/openaicompat"
	"charm.land/fantasy/providers/openrouter"
	"charm.land/fantasy/providers/vercel"
)

// CallSettings are the per-request model settings derived from the catalog
// and the agent's reasoning effort.
type CallSettings struct {
	ProviderOptions fantasy.ProviderOptions
	// MaxOutputTokens is set for providers that require it (Anthropic API).
	MaxOutputTokens *int64
	// Effort is the resolved effort actually sent.
	Effort Effort
	// Headers are per-request HTTP headers.
	Headers map[string]string
}

// ConversationSettings routes a conversation consistently without sending
// raw identifiers to the provider. Frame the components so separators inside
// a team, agent or chat ID cannot change the conversation boundary.
func (m *ModelInfo) ConversationSettings(requested Effort, teamID, agentID, chatID string) CallSettings {
	if m.Provider != ProviderOpenAI && m.Provider != ProviderOpenCodeGoResponses && m.BYOK != BYOKOpenCodeGo {
		return m.CallSettings(requested, "")
	}
	var key []byte
	for _, id := range []string{teamID, agentID, chatID} {
		key = binary.AppendUvarint(key, uint64(len(id)))
		key = append(key, id...)
	}
	digest := sha256.Sum256(key)
	return m.CallSettings(requested, hex.EncodeToString(digest[:]))
}

// CallSettings builds the provider options for one request. cacheKey groups
// requests sharing a prompt prefix (the thread) for providers with
// key-routed prompt caching.
func (m *ModelInfo) CallSettings(requested Effort, cacheKey string) CallSettings {
	effort := m.ResolveEffort(requested)
	s := CallSettings{Effort: effort}
	switch m.Provider {
	case ProviderOpenAI, ProviderOpenCodeGoResponses:
		opts := &openai.ResponsesProviderOptions{Store: new(false)}
		if effort != "" {
			e := openai.ReasoningEffort(effort)
			opts.ReasoningEffort = &e
		}
		if effort.Enabled() {
			// store=false keeps no server state, so reasoning items must
			// travel encrypted to be replayed on the next request.
			opts.Include = []openai.IncludeType{openai.IncludeReasoningEncryptedContent}
		}
		if cacheKey != "" {
			opts.PromptCacheKey = &cacheKey
		}
		s.ProviderOptions = keyed(openai.Name, string(m.Provider), opts)
	case ProviderXAI:
		// Grok reasoning cannot be disabled and rejects "none"; the catalog
		// levels guarantee a value xAI accepts.
		opts := &openai.ResponsesProviderOptions{Store: new(false)}
		if effort.Enabled() {
			e := openai.ReasoningEffort(effort)
			opts.ReasoningEffort = &e
			opts.Include = []openai.IncludeType{openai.IncludeReasoningEncryptedContent}
		}
		s.ProviderOptions = keyed(openai.Name, string(m.Provider), opts)
	case ProviderGoogle:
		opts := &google.ProviderOptions{}
		if effort.Enabled() {
			level := strings.ToUpper(string(effort))
			opts.ThinkingConfig = &google.ThinkingConfig{ThinkingLevel: &level, IncludeThoughts: new(true)}
		}
		s.ProviderOptions = keyed(google.Name, string(m.Provider), opts)
	case ProviderOpenRouter:
		opts := &openrouter.ProviderOptions{IncludeUsage: new(true)}
		if effort != "" {
			// "none" is forwarded on purpose: OpenRouter uses it to disable
			// reasoning on hybrid upstream models.
			e := openrouter.ReasoningEffort(effort)
			opts.Reasoning = &openrouter.ReasoningOptions{Effort: &e}
		}
		if m.OriginProvider != "" {
			// Hard pin: fail rather than silently route to another upstream.
			opts.Provider = &openrouter.Provider{Order: []string{m.OriginProvider}, AllowFallbacks: new(false)}
		}
		s.ProviderOptions = keyed(openrouter.Name, string(m.Provider), opts)
	case ProviderDeepSeek:
		// DeepSeek defaults to thinking server-side; always send the toggle.
		body := map[string]any{"thinking": map[string]any{"type": "disabled"}}
		if effort.Enabled() {
			body = map[string]any{"thinking": map[string]any{"type": "enabled"}, "reasoning_effort": string(effort)}
		}
		s.ProviderOptions = keyed(openaicompat.Name, string(m.Provider), &openaicompat.ProviderOptions{ExtraBody: body})
	case ProviderMiMoPlan, ProviderOpenCodeGo:
		// The thinking toggle DeepSeek, GLM, Kimi and MiMo all accept.
		s.ProviderOptions = keyed(openaicompat.Name, string(m.Provider), &openaicompat.ProviderOptions{
			ExtraBody: map[string]any{"thinking": map[string]any{"type": toggle(effort, "enabled")}},
		})
	case ProviderVercel:
		opts := &vercel.ProviderOptions{}
		if effort != "" {
			// The gateway's scale stops at xhigh.
			e := vercel.ReasoningEffort(effortScale[min(effort.rank(), EffortXHigh.rank())])
			opts.Reasoning = &vercel.ReasoningOptions{Effort: &e}
		}
		s.ProviderOptions = keyed(vercel.Name, string(m.Provider), opts)
	case ProviderAnthropic:
		// Claude takes an effort with adaptive thinking; no effort means no
		// thinking. Its scale starts at low.
		opts := &anthropic.ProviderOptions{}
		if effort.Enabled() {
			opts.Effort = anthropicEffort(effort)
		}
		s.ProviderOptions = keyed(anthropic.Name, string(m.Provider), opts)
		s.MaxOutputTokens = new(int64(m.OutputLength))
	case ProviderOpenAICompatible:
		if effort.Enabled() {
			s.ProviderOptions = keyed(openaicompat.Name, string(m.Provider), &openaicompat.ProviderOptions{
				ExtraBody: map[string]any{"thinking": map[string]any{"type": "enabled"}},
			})
		}
	case ProviderMiniMax:
		// MiniMax's Anthropic endpoint understands thinking "adaptive" and
		// "disabled". Models with graded levels (M3.1 Flash) always think
		// and take output_config.effort, defaulting to max without one;
		// on/off models (M3) default to disabled.
		if effort.Enabled() && m.gradedEffort() {
			s.ProviderOptions = keyed(anthropic.Name, string(m.Provider), &anthropic.ProviderOptions{Effort: anthropicEffort(effort)})
		} else {
			s.ProviderOptions = anthropicExtraBody(string(m.Provider), map[string]any{
				"thinking": map[string]any{"type": toggle(effort, "adaptive")},
			})
		}
		s.MaxOutputTokens = new(int64(m.OutputLength))
	case ProviderAnthropicCompatible, ProviderOpenCodeGoAnthropic:
		// Arbitrary endpoints disagree on the thinking shape: send none.
		s.MaxOutputTokens = new(int64(m.OutputLength))
	}
	if m.BYOK == BYOKOpenCodeGo && cacheKey != "" {
		// OpenCode Go routes and caches by conversation, and refuses
		// requests without one.
		s.Headers = map[string]string{openCodeSessionHeader: cacheKey}
	}
	return s
}

func toggle(effort Effort, on string) string {
	if effort.Enabled() {
		return on
	}
	return "disabled"
}

// keyed stores opts under the provider package name and the configured
// provider name: some fantasy providers look options up by their package
// constant, others by the LanguageModel's provider name.
func keyed(pkgName, providerName string, opts fantasy.ProviderOptionsData) fantasy.ProviderOptions {
	po := fantasy.ProviderOptions{pkgName: opts}
	if providerName != pkgName {
		po[providerName] = opts
	}
	return po
}

// anthropicEffort maps an enabled effort onto Anthropic's
// output_config.effort scale, which starts at low.
func anthropicEffort(effort Effort) *anthropic.Effort {
	e := anthropic.Effort(effortScale[max(effort.rank(), EffortLow.rank())])
	return &e
}

func anthropicExtraBody(providerName string, body map[string]any) fantasy.ProviderOptions {
	return keyed(anthropic.Name, providerName, &anthropic.ProviderOptions{ExtraBody: body})
}
