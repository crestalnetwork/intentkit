package llm

import (
	"slices"
)

// Role pickers recommend a model by use case when configuring an agent
// (the team lead's agent-manager lists them in its prompt).

// PickSmartest returns the highest-intelligence model for complex reasoning.
func (c *Catalog) PickSmartest() *ModelInfo {
	return c.pickOr([]pick{
		{"anthropic/claude-opus", ProviderOpenRouter},
		{"gemini-pro", ProviderGoogle},
		{"gpt-sol", ProviderOpenAI},
		{"grok", ProviderXAI},
		{"deepseek-pro", ProviderDeepSeek},
		{"minimax", ProviderMiniMax},
		{"mimo-pro", ProviderMiMoPlan},
	}, false)
}

// PickFastest returns the lowest-latency model for snappy, simple work.
func (c *Catalog) PickFastest() *ModelInfo {
	return c.pickOr([]pick{
		{"gemini-flash-lite", ProviderGoogle},
		{"qwen/qwen-flash", ProviderOpenRouter},
		{"gpt-luna", ProviderOpenAI},
		{"grok", ProviderXAI},
		{"deepseek-flash", ProviderDeepSeek},
		{"minimax-flash", ProviderMiniMax},
		{"mimo", ProviderMiMoPlan},
	}, true)
}

// PickMultimodal returns the best model accepting image/audio/video input.
func (c *Catalog) PickMultimodal() *ModelInfo {
	return c.pickOr([]pick{
		{"gemini-flash", ProviderGoogle},
		{"google/gemini-flash", ProviderOpenRouter},
		{"mimo", ProviderMiMoPlan},
		{"minimax", ProviderMiniMax},
		{"gpt-terra", ProviderOpenAI},
		{"grok", ProviderXAI},
		{"deepseek-flash", ProviderDeepSeek},
	}, false)
}

// PickWriting returns the best model for general (English) writing.
func (c *Catalog) PickWriting() *ModelInfo {
	return c.pickOr([]pick{
		{"anthropic/claude-sonnet", ProviderOpenRouter},
		{"gemini-pro", ProviderGoogle},
		{"gpt-sol", ProviderOpenAI},
		{"minimax", ProviderMiniMax},
		{"deepseek-pro", ProviderDeepSeek},
		{"grok", ProviderXAI},
		{"mimo-pro", ProviderMiMoPlan},
	}, false)
}

// PickChineseWriting returns the best model for Chinese writing.
func (c *Catalog) PickChineseWriting() *ModelInfo {
	return c.pickOr([]pick{
		{"qwen/qwen-max", ProviderOpenRouter},
		{"minimax", ProviderMiniMax},
		{"mimo-pro", ProviderMiMoPlan},
		{"deepseek-pro", ProviderDeepSeek},
		{"gemini-pro", ProviderGoogle},
		{"gpt-sol", ProviderOpenAI},
		{"grok", ProviderXAI},
	}, false)
}

// PickFinance returns the best model for financial/quantitative analysis.
func (c *Catalog) PickFinance() *ModelInfo {
	return c.pickOr([]pick{
		{"anthropic/claude-opus", ProviderOpenRouter},
		{"deepseek-pro", ProviderDeepSeek},
		{"gemini-pro", ProviderGoogle},
		{"gpt-sol", ProviderOpenAI},
		{"grok", ProviderXAI},
		{"minimax", ProviderMiniMax},
		{"mimo-pro", ProviderMiMoPlan},
	}, false)
}

// PickSearch returns the best model for web/realtime search.
func (c *Catalog) PickSearch() *ModelInfo {
	return c.pickOr([]pick{
		{"grok", ProviderXAI},
		{"gemini-flash", ProviderGoogle},
		{"gpt-terra", ProviderOpenAI},
		{"x-ai/grok", ProviderOpenRouter},
		{"deepseek-flash", ProviderDeepSeek},
		{"minimax", ProviderMiniMax},
		{"mimo", ProviderMiMoPlan},
	}, false)
}

// PickBroadestKnowledge returns the model with the broadest world knowledge.
func (c *Catalog) PickBroadestKnowledge() *ModelInfo {
	return c.pickOr([]pick{
		{"anthropic/claude-opus", ProviderOpenRouter},
		{"gemini-pro", ProviderGoogle},
		{"gpt-sol", ProviderOpenAI},
		{"grok", ProviderXAI},
		{"deepseek-pro", ProviderDeepSeek},
		{"minimax", ProviderMiniMax},
		{"mimo-pro", ProviderMiMoPlan},
	}, false)
}

// ModelIDs returns the distinct model ids of the catalog, sorted.
func (c *Catalog) ModelIDs() []string {
	ids := make([]string, 0, len(c.sorted))
	for _, m := range c.sorted {
		ids = append(ids, c.SelectionID(m))
	}
	slices.Sort(ids)
	return slices.Compact(ids)
}
