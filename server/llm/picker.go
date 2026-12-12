package llm

// Model pickers choose a model for a task from provider-spanning preference
// lists, returning the first one this deployment has configured. The lists
// are hand-ranked; the catalog itself lives in catalog.yaml.

// fallbackModel is the last resort when nothing in a list is configured.
const fallbackModel = "gpt-luna"

type pick struct {
	id       string
	provider Provider
}

func (c *Catalog) first(order []pick, lite bool) (*ModelInfo, bool) {
	for _, p := range order {
		if m, ok := c.models[string(p.provider)+":"+p.id]; ok {
			return m, true
		}
	}
	// Configured compatible endpoints are the last resort; prefer the lite
	// variant for cheap tasks.
	var compat []*ModelInfo
	for _, m := range c.sorted {
		if m.Provider == ProviderOpenAICompatible || m.Provider == ProviderAnthropicCompatible {
			compat = append(compat, m)
		}
	}
	for _, m := range compat {
		if lite == (m.Intelligence <= 2) {
			return m, true
		}
	}
	if len(compat) > 0 {
		return compat[0], true
	}
	return nil, false
}

func (c *Catalog) pickOr(order []pick, lite bool) *ModelInfo {
	if m, ok := c.first(order, lite); ok {
		return m
	}
	if m, err := c.Get(fallbackModel); err == nil {
		return m
	}
	if len(c.sorted) > 0 {
		return c.sorted[0]
	}
	return nil
}

// PickSummarize returns the model used for history compaction and other
// cheap summarization.
func (c *Catalog) PickSummarize() *ModelInfo {
	return c.pickOr([]pick{
		{"gemini-flash-lite", ProviderGoogle},
		{"deepseek/deepseek-flash", ProviderOpenRouter},
		{"gpt-luna", ProviderOpenAI},
		{"grok", ProviderXAI},
		{"deepseek-flash", ProviderDeepSeek},
		{"minimax-flash", ProviderMiniMax},
		{"mimo", ProviderMiMoPlan},
	}, true)
}

// PickDefault returns the default model for new agents.
func (c *Catalog) PickDefault() *ModelInfo {
	return c.pickOr([]pick{
		{"gemini-flash", ProviderGoogle},
		{"minimax", ProviderMiniMax},
		{"minimax/minimax", ProviderOpenRouter},
		{"gpt-luna", ProviderOpenAI},
		{"grok", ProviderXAI},
		{"deepseek-flash", ProviderDeepSeek},
		{"mimo", ProviderMiMoPlan},
	}, false)
}

// PickLead returns the model of the team lead orchestrator.
func (c *Catalog) PickLead() *ModelInfo {
	return c.pickOr([]pick{
		{"deepseek-flash", ProviderDeepSeek},
		{"deepseek/deepseek-flash", ProviderOpenRouter},
		{"gemini-flash", ProviderGoogle},
		{"gpt-luna", ProviderOpenAI},
		{"grok", ProviderXAI},
		{"minimax", ProviderMiniMax},
		{"mimo", ProviderMiMoPlan},
	}, false)
}

// PickLite returns the cheapest capable model for simple tasks.
func (c *Catalog) PickLite() *ModelInfo {
	return c.pickOr([]pick{
		{"gemini-flash-lite", ProviderGoogle},
		{"z-ai/glm-flash", ProviderOpenRouter},
		{"deepseek-flash", ProviderDeepSeek},
		{"gpt-luna", ProviderOpenAI},
		{"grok", ProviderXAI},
		{"minimax-flash", ProviderMiniMax},
		{"mimo", ProviderMiMoPlan},
	}, true)
}

// PickLongContext returns a model suited to cleaning up long documents.
func (c *Catalog) PickLongContext() *ModelInfo {
	return c.pickOr([]pick{
		{"gemini-flash-lite", ProviderGoogle},
		{"google/gemini-flash-lite", ProviderOpenRouter},
		{"qwen/qwen-flash", ProviderOpenRouter},
		{"gpt-luna", ProviderOpenAI},
		{"grok", ProviderXAI},
		{"deepseek-flash", ProviderDeepSeek},
		{"minimax-flash", ProviderMiniMax},
		{"mimo", ProviderMiMoPlan},
	}, true)
}
