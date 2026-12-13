// Package llm holds the model catalog and builds provider clients on top of
// charm.land/fantasy.
//
// The catalog (catalog.yaml, embedded) is the single source of truth for the
// available models; see the header comment of that file for field semantics.
// Platform provider clients are process-wide singletons: building an agent
// run never allocates a new HTTP client or provider. BYOK models (byok.go)
// run on a team's own key with a light client built per run.
package llm

import (
	_ "embed"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/goccy/go-yaml"
	"github.com/shopspring/decimal"

	"github.com/crestalnetwork/intentkit/server/config"
)

//go:embed catalog.yaml
var catalogYAML []byte

// Provider identifies which integration serves a model.
type Provider string

// Providers known to the catalog.
const (
	ProviderOpenAI              Provider = "openai"
	ProviderGoogle              Provider = "google"
	ProviderDeepSeek            Provider = "deepseek"
	ProviderXAI                 Provider = "xai"
	ProviderOpenRouter          Provider = "openrouter"
	ProviderMiniMax             Provider = "minimax"
	ProviderMiMoPlan            Provider = "mimo_plan"
	ProviderOllama              Provider = "ollama"
	ProviderOpenAICompatible    Provider = "openai_compatible"
	ProviderAnthropicCompatible Provider = "anthropic_compatible"
)

// Provider kinds only BYOK rows run as (byok.go).
const (
	ProviderAnthropic           Provider = "anthropic"
	ProviderVercel              Provider = "vercel"
	ProviderOpenCodeGo          Provider = "opencode_go"
	ProviderOpenCodeGoResponses Provider = "opencode_go_responses"
	ProviderOpenCodeGoAnthropic Provider = "opencode_go_anthropic"
)

// ModelInfo describes one catalog model.
type ModelInfo struct {
	ID               string           `yaml:"id" json:"id"`
	Name             string           `yaml:"name" json:"name"`
	APIID            string           `yaml:"api_id" json:"api_id"`
	Provider         Provider         `yaml:"provider" json:"provider"`
	OriginProvider   string           `yaml:"origin_provider" json:"origin_provider,omitempty"`
	LegacyIDs        []string         `yaml:"legacy_ids" json:"-"`
	Enabled          bool             `yaml:"enabled" json:"enabled"`
	InputPrice       decimal.Decimal  `yaml:"input_price" json:"input_price"`
	CachedInputPrice *decimal.Decimal `yaml:"cached_input_price" json:"cached_input_price"`
	OutputPrice      decimal.Decimal  `yaml:"output_price" json:"output_price"`
	PriceLevel       int              `yaml:"price_level" json:"price_level"`
	ContextLength    int              `yaml:"context_length" json:"context_length"`
	OutputLength     int              `yaml:"output_length" json:"output_length"`
	CompressCold     int              `yaml:"compress_cold" json:"-"`
	CompressWarm     int              `yaml:"compress_warm" json:"-"`
	CompressHot      int              `yaml:"compress_hot" json:"-"`
	Intelligence     int              `yaml:"intelligence" json:"intelligence"`
	Speed            int              `yaml:"speed" json:"speed"`
	SupportsImage    bool             `yaml:"supports_image_input" json:"supports_image_input"`
	SupportsAudio    bool             `yaml:"supports_audio_input" json:"supports_audio_input"`
	SupportsVideo    bool             `yaml:"supports_video_input" json:"supports_video_input"`
	SupportsFile     bool             `yaml:"supports_file_input" json:"supports_file_input"`
	ReasoningEffort  Effort           `yaml:"reasoning_effort" json:"reasoning_effort,omitempty"`
	ReasoningLevels  []Effort         `yaml:"reasoning_levels" json:"reasoning_levels,omitempty"`
	TimeoutSeconds   int              `yaml:"timeout" json:"timeout"`
	// BYOKRoutes are the BYOK providers serving this model beyond the one
	// of its own kind (byok.go).
	BYOKRoutes map[BYOKProvider]BYOKRoute `yaml:"byok" json:"-"`
	// BYOK is the provider whose team key a BYOK row runs on; empty for
	// platform rows.
	BYOK BYOKProvider `yaml:"-" json:"byok,omitempty"`
}

// Key is the catalog key "{provider}:{id}".
func (m *ModelInfo) Key() string {
	return string(m.Provider) + ":" + m.ID
}

// CompressThresholds returns the effective (cold, warm, hot) history
// compression thresholds in tokens, clamped so cold <= warm <= hot.
func (m *ModelInfo) CompressThresholds() (cold, warm, hot int) {
	hot = m.CompressHot
	if hot <= 0 {
		hot = m.ContextLength * 8 / 10
	}
	warm = m.CompressWarm
	if warm <= 0 {
		warm = m.ContextLength / 2
	}
	warm = min(warm, hot)
	cold = m.CompressCold
	if cold <= 0 {
		cold = 20_000
	}
	cold = min(cold, warm)
	return cold, warm, hot
}

var million = decimal.NewFromInt(1_000_000)

// CacheBreakpoints reports whether prompts need explicit Anthropic
// cache_control breakpoints: Anthropic-protocol endpoints, and Claude routed
// through OpenRouter or the Vercel AI Gateway (which forward the markers;
// without them nothing is cached).
func (m *ModelInfo) CacheBreakpoints() bool {
	switch m.Provider {
	case ProviderAnthropicCompatible, ProviderAnthropic, ProviderOpenCodeGoAnthropic:
		return true
	case ProviderOpenRouter:
		return m.OriginProvider == "anthropic"
	case ProviderVercel:
		return strings.HasPrefix(m.APIID, "anthropic/")
	}
	return false
}

// CostUSD prices a generation's token usage with the catalog rates. Cached
// input tokens are clamped to the input total (providers are not always
// consistent) and billed at the cached rate when the model has one.
func (m *ModelInfo) CostUSD(inputTokens, outputTokens, cachedInputTokens int64) decimal.Decimal {
	inputTokens = max(inputTokens, 0)
	outputTokens = max(outputTokens, 0)
	cached := min(max(cachedInputTokens, 0), inputTokens)
	cachedPrice := m.InputPrice
	if m.CachedInputPrice != nil {
		cachedPrice = *m.CachedInputPrice
	}
	total := decimal.NewFromInt(inputTokens - cached).Mul(m.InputPrice).
		Add(decimal.NewFromInt(cached).Mul(cachedPrice)).
		Add(decimal.NewFromInt(outputTokens).Mul(m.OutputPrice))
	return total.Div(million)
}

// Catalog is the immutable set of models available in this deployment.
type Catalog struct {
	models map[string]*ModelInfo // by Key()
	index  map[string][]string   // any claimed id -> keys
	sorted []*ModelInfo
	byok   byokRows
}

// LoadCatalog parses the embedded catalog and keeps the models whose
// provider is configured, plus the env-configured compatible models.
func LoadCatalog(cfg *config.LLM) (*Catalog, error) {
	var rows []*ModelInfo
	if err := yaml.Unmarshal(catalogYAML, &rows); err != nil {
		return nil, fmt.Errorf("parse llm catalog: %w", err)
	}
	models := make(map[string]*ModelInfo, len(rows)+4)
	// BYOK rows derive from every enabled row: a team's key serves models
	// whose platform provider this deployment lacks.
	enabled := make(map[string]*ModelInfo, len(rows))
	for _, m := range rows {
		if m.APIID == "" {
			m.APIID = m.ID
		}
		if err := m.validate(); err != nil {
			return nil, fmt.Errorf("llm catalog %s: %w", m.ID, err)
		}
		if !m.Enabled {
			continue
		}
		enabled[m.Key()] = m
		if providerConfigured(cfg, m.Provider) {
			models[m.Key()] = m
		}
	}
	for _, m := range compatibleModels(cfg) {
		models[m.Key()] = m
	}
	return newCatalog(models, enabled)
}

func newCatalog(models, byokBase map[string]*ModelInfo) (*Catalog, error) {
	c := &Catalog{models: models, index: buildIndex(models)}
	for _, m := range models {
		c.sorted = append(c.sorted, m)
	}
	sort.Slice(c.sorted, func(i, j int) bool { return c.sorted[i].Key() < c.sorted[j].Key() })
	var err error
	c.byok, err = deriveBYOK(byokBase)
	return c, err
}

func (m *ModelInfo) validate() error {
	if m.ID == "" || m.Name == "" {
		return fmt.Errorf("id and name are required")
	}
	if m.ContextLength <= 0 || m.OutputLength <= 0 {
		return fmt.Errorf("context_length and output_length must be positive")
	}
	if m.TimeoutSeconds <= 0 {
		m.TimeoutSeconds = 180
	}
	if m.ReasoningEffort != "" && !m.ReasoningEffort.Valid() {
		return fmt.Errorf("invalid reasoning_effort %q", m.ReasoningEffort)
	}
	for _, lv := range m.ReasoningLevels {
		if !lv.Valid() {
			return fmt.Errorf("invalid reasoning level %q", lv)
		}
	}
	return nil
}

func providerConfigured(cfg *config.LLM, p Provider) bool {
	switch p {
	case ProviderOpenAI:
		return cfg.OpenAIAPIKey != ""
	case ProviderGoogle:
		// Vertex needs a project (ADC credentials). Vertex express mode (an
		// API key with the Vertex backend) is not supported by fantasy yet.
		if cfg.GoogleUseVertex {
			return cfg.GoogleProject != ""
		}
		return cfg.GoogleAPIKey != ""
	case ProviderDeepSeek:
		return cfg.DeepSeekAPIKey != ""
	case ProviderXAI:
		return cfg.XAIAPIKey != ""
	case ProviderOpenRouter:
		return cfg.OpenRouterAPIKey != ""
	case ProviderMiniMax:
		return cfg.MiniMaxAPIKey != ""
	case ProviderMiMoPlan:
		return cfg.MiMoAPIKey != ""
	case ProviderOllama:
		return cfg.OllamaBaseURL != ""
	case ProviderOpenAICompatible:
		return cfg.OpenAICompatibleAPIKey != "" && cfg.OpenAICompatibleBaseURL != "" && cfg.OpenAICompatibleModel != ""
	case ProviderAnthropicCompatible:
		return cfg.AnthropicCompatibleAPIKey != "" && cfg.AnthropicCompatibleBaseURL != "" && cfg.AnthropicCompatibleModel != ""
	}
	return false
}

// compatibleModels builds the catalog rows for the env-configured
// OpenAI/Anthropic compatible endpoints; they are not in catalog.yaml.
func compatibleModels(cfg *config.LLM) []*ModelInfo {
	var out []*ModelInfo
	add := func(p Provider, id string, lite bool) {
		if id == "" || !providerConfigured(cfg, p) {
			return
		}
		m := &ModelInfo{
			ID: id, Name: id, APIID: id, Provider: p, Enabled: true,
			ContextLength: 200_000, OutputLength: 64_000, TimeoutSeconds: 300,
			Intelligence: 3, Speed: 3, ReasoningEffort: EffortHigh,
		}
		if lite {
			m.Intelligence, m.Speed, m.ReasoningEffort = 2, 4, ""
		}
		out = append(out, m)
	}
	add(ProviderOpenAICompatible, cfg.OpenAICompatibleModel, false)
	add(ProviderOpenAICompatible, cfg.OpenAICompatibleModelLite, true)
	add(ProviderAnthropicCompatible, cfg.AnthropicCompatibleModel, false)
	add(ProviderAnthropicCompatible, cfg.AnthropicCompatibleModelLite, true)
	return out
}

func baseName(id string) (string, bool) {
	if i := strings.LastIndexByte(id, '/'); i >= 0 {
		return id[i+1:], true
	}
	return id, false
}

// buildIndex maps every id a model claims (id, api_id, their base names
// after "/", and legacy ids) to catalog keys. Legacy ids never shadow an id
// a live model claims.
func buildIndex(models map[string]*ModelInfo) map[string][]string {
	keys := make([]string, 0, len(models))
	for k := range models {
		keys = append(keys, k)
	}
	sort.Strings(keys) // deterministic resolution order
	index := map[string][]string{}
	add := func(id, key string) {
		if !slices.Contains(index[id], key) {
			index[id] = append(index[id], key)
		}
	}
	for _, key := range keys {
		m := models[key]
		for _, claimed := range []string{m.ID, m.APIID} {
			add(claimed, key)
			if base, ok := baseName(claimed); ok {
				add(base, key)
			}
		}
	}
	live := make(map[string]bool, len(index))
	for id := range index {
		live[id] = true
	}
	for _, key := range keys {
		for _, legacy := range models[key].LegacyIDs {
			if live[legacy] {
				continue
			}
			add(legacy, key)
			if base, ok := baseName(legacy); ok && !live[base] {
				add(base, key)
			}
		}
	}
	return index
}

// ErrModelNotFound is returned for ids no catalog model claims.
type ErrModelNotFound struct{ ID string }

func (e ErrModelNotFound) Error() string {
	return fmt.Sprintf("model %s not found, maybe deprecated, please change it in the agent configuration", e.ID)
}

func (c *Catalog) resolveKey(id string) (string, bool) {
	if _, ok := c.models[id]; ok {
		return id, true
	}
	winner := ""
	for _, key := range c.index[id] {
		// Prefer native providers over OpenRouter when both claim the id.
		if winner == "" || (c.models[winner].Provider == ProviderOpenRouter && c.models[key].Provider != ProviderOpenRouter) {
			winner = key
		}
	}
	return winner, winner != ""
}

// Get resolves a model by composite key, id, base name, api id or legacy
// id, or a BYOK row by its id (byok.go).
func (c *Catalog) Get(id string) (*ModelInfo, error) {
	if IsBYOK(id) {
		if m, ok := c.byok.get(id); ok {
			return m, nil
		}
		return nil, ErrModelNotFound{ID: id}
	}
	key, ok := c.resolveKey(id)
	if !ok {
		return nil, ErrModelNotFound{ID: id}
	}
	return c.models[key], nil
}

// SelectionID is the ID to store on an agent and show in model pickers.
// Keep the short ID unless it would select a different provider.
func (c *Catalog) SelectionID(m *ModelInfo) string {
	if m == nil {
		return ""
	}
	if m.BYOK == "" {
		if key, ok := c.resolveKey(m.ID); ok && key != m.Key() {
			return m.Key()
		}
	}
	return m.ID
}

// Resolve returns the current selection ID and preserves unknown IDs.
func (c *Catalog) Resolve(id string) string {
	if m, err := c.Get(id); err == nil {
		return c.SelectionID(m)
	}
	return id
}

// All returns every model, sorted by key.
func (c *Catalog) All() []*ModelInfo {
	return c.sorted
}

// NewCatalog builds a catalog from explicit models (tests, embedding
// deployments with their own model list). It panics on invalid BYOK
// routes.
func NewCatalog(list []*ModelInfo) *Catalog {
	models := make(map[string]*ModelInfo, len(list))
	for _, m := range list {
		if m.APIID == "" {
			m.APIID = m.ID
		}
		models[m.Key()] = m
	}
	c, err := newCatalog(models, models)
	if err != nil {
		panic(err)
	}
	return c
}
