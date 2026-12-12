package llm

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"charm.land/fantasy"
	"charm.land/fantasy/providers/anthropic"
	"charm.land/fantasy/providers/google"
	"charm.land/fantasy/providers/openai"
	"charm.land/fantasy/providers/openaicompat"
	"charm.land/fantasy/providers/openrouter"

	"github.com/crestalnetwork/intentkit/server/config"
)

const (
	xaiBaseURL      = "https://api.x.ai/v1"
	deepseekBaseURL = "https://api.deepseek.com"
	minimaxBaseURL  = "https://api.minimax.io/anthropic"
	mimoBaseURL     = "https://api.xiaomimimo.com/v1"
	userAgent       = "IntentKit"
)

// NewHTTPClient returns the HTTP client shared by every provider. One pooled
// transport serves all agent runs; per-request deadlines come from contexts.
func NewHTTPClient() *http.Client {
	transport := &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		DialContext: (&net.Dialer{
			Timeout:   30 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		ForceAttemptHTTP2:   true,
		MaxIdleConns:        1024,
		MaxIdleConnsPerHost: 256,
		IdleConnTimeout:     90 * time.Second,
		TLSHandshakeTimeout: 15 * time.Second,
		// Reasoning models can think for minutes before the first byte.
		ResponseHeaderTimeout: 10 * time.Minute,
	}
	return &http.Client{Transport: transport}
}

// Registry owns the provider clients and hands out language models.
type Registry struct {
	catalog   *Catalog
	cfg       *config.LLM
	providers map[Provider]fantasy.Provider
	models    sync.Map // catalog key -> fantasy.LanguageModel
	wrap      func(lm fantasy.LanguageModel, info *ModelInfo) fantasy.LanguageModel
	http      *http.Client // shared by every client (BYOK ones too)
}

// Wrap decorates every model the registry hands out (tracing). Call it
// before the first LanguageModel call.
func (r *Registry) Wrap(fn func(lm fantasy.LanguageModel, info *ModelInfo) fantasy.LanguageModel) {
	r.wrap = fn
}

// NewRegistry builds a provider client for every configured provider.
func NewRegistry(cfg *config.LLM, catalog *Catalog, httpClient *http.Client) (*Registry, error) {
	r := &Registry{catalog: catalog, cfg: cfg, providers: map[Provider]fantasy.Provider{}, http: httpClient}
	for _, p := range []Provider{
		ProviderOpenAI, ProviderGoogle, ProviderDeepSeek, ProviderXAI, ProviderOpenRouter,
		ProviderMiniMax, ProviderMiMoPlan, ProviderOllama, ProviderOpenAICompatible, ProviderAnthropicCompatible,
	} {
		if !providerConfigured(cfg, p) {
			continue
		}
		fp, err := newProvider(cfg, p, httpClient)
		if err != nil {
			return nil, fmt.Errorf("provider %s: %w", p, err)
		}
		r.providers[p] = fp
	}
	return r, nil
}

func alwaysResponses(string) bool { return true }

func newProvider(cfg *config.LLM, p Provider, hc *http.Client) (fantasy.Provider, error) {
	switch p {
	case ProviderOpenAI:
		return newOpenAIResponses(string(p), "", cfg.OpenAIAPIKey, hc)
	case ProviderXAI:
		return newOpenAIResponses(string(p), xaiBaseURL, cfg.XAIAPIKey, hc)
	case ProviderGoogle:
		if cfg.GoogleUseVertex {
			return google.New(google.WithHTTPClient(hc), google.WithUserAgent(userAgent),
				google.WithVertex(cfg.GoogleProject, cfg.GoogleLocation))
		}
		return newGemini(cfg.GoogleAPIKey, hc)
	case ProviderOpenRouter:
		return newOpenRouter(cfg.OpenRouterAPIKey, hc)
	case ProviderDeepSeek:
		return compat(string(p), deepseekBaseURL, cfg.DeepSeekAPIKey, hc)
	case ProviderMiMoPlan:
		return compat(string(p), mimoBaseURL, cfg.MiMoAPIKey, hc)
	case ProviderOllama:
		return compat(string(p), strings.TrimRight(cfg.OllamaBaseURL, "/")+"/v1", "ollama", hc)
	case ProviderOpenAICompatible:
		return compat(string(p), cfg.OpenAICompatibleBaseURL, cfg.OpenAICompatibleAPIKey, hc)
	case ProviderMiniMax:
		return newAnthropic(string(p), minimaxBaseURL, cfg.MiniMaxAPIKey, hc)
	case ProviderAnthropicCompatible:
		return newAnthropic(string(p), cfg.AnthropicCompatibleBaseURL, cfg.AnthropicCompatibleAPIKey, hc)
	}
	return nil, fmt.Errorf("unknown provider %q", p)
}

// newOpenAIResponses builds an OpenAI Responses API client named name;
// baseURL "" is OpenAI's.
func newOpenAIResponses(name, baseURL, apiKey string, hc *http.Client) (fantasy.Provider, error) {
	opts := []openai.Option{
		openai.WithAPIKey(apiKey),
		openai.WithHTTPClient(hc),
		openai.WithUseResponsesAPI(),
		openai.WithResponsesAPIFunc(alwaysResponses),
		openai.WithUserAgent(userAgent),
	}
	if name != openai.Name {
		opts = append(opts, openai.WithName(name))
	}
	if baseURL != "" {
		opts = append(opts, openai.WithBaseURL(baseURL))
	}
	return openai.New(opts...)
}

func newGemini(apiKey string, hc *http.Client) (fantasy.Provider, error) {
	return google.New(google.WithHTTPClient(hc), google.WithUserAgent(userAgent), google.WithGeminiAPIKey(apiKey))
}

func newOpenRouter(apiKey string, hc *http.Client) (fantasy.Provider, error) {
	return openrouter.New(
		openrouter.WithAPIKey(apiKey),
		openrouter.WithHTTPClient(hc),
		openrouter.WithUserAgent(userAgent),
		// Attribution so the OpenRouter dashboard credits IntentKit.
		openrouter.WithHeaders(map[string]string{
			"HTTP-Referer":            "https://github.com/crestalnetwork/intentkit",
			"X-OpenRouter-Title":      "IntentKit",
			"X-OpenRouter-Categories": "cloud-agent",
		}),
	)
}

// newAnthropic builds an Anthropic Messages API client named name;
// baseURL "" is Anthropic's.
func newAnthropic(name, baseURL, apiKey string, hc *http.Client) (fantasy.Provider, error) {
	opts := []anthropic.Option{
		anthropic.WithName(name),
		anthropic.WithAPIKey(apiKey),
		anthropic.WithHTTPClient(hc),
		anthropic.WithUserAgent(userAgent),
	}
	if baseURL != "" {
		opts = append(opts, anthropic.WithBaseURL(baseURL))
	}
	return anthropic.New(opts...)
}

func compat(name, baseURL, apiKey string, hc *http.Client) (fantasy.Provider, error) {
	return openaicompat.New(
		openaicompat.WithName(name),
		openaicompat.WithBaseURL(baseURL),
		openaicompat.WithAPIKey(apiKey),
		openaicompat.WithHTTPClient(hc),
		openaicompat.WithUserAgent(userAgent),
	)
}

// Catalog returns the model catalog.
func (r *Registry) Catalog() *Catalog {
	return r.catalog
}

// ProviderName returns the user-facing name of the provider serving m: for
// a BYOK row, the provider whose key it runs on.
func (r *Registry) ProviderName(m *ModelInfo) string {
	if m.BYOK != "" {
		return m.BYOK.Name()
	}
	switch m.Provider {
	case ProviderOpenAI:
		return "OpenAI"
	case ProviderGoogle:
		return "Google"
	case ProviderDeepSeek:
		return "DeepSeek"
	case ProviderXAI:
		return "xAI"
	case ProviderOpenRouter:
		return "OpenRouter"
	case ProviderMiniMax:
		return "MiniMax"
	case ProviderMiMoPlan:
		return "MiMo"
	case ProviderOllama:
		return "Ollama"
	case ProviderOpenAICompatible:
		return r.cfg.OpenAICompatibleProvider
	case ProviderAnthropicCompatible:
		return r.cfg.AnthropicCompatibleProvider
	}
	return string(m.Provider)
}

// LanguageModel returns the (cached, stateless) language model for info.
func (r *Registry) LanguageModel(ctx context.Context, info *ModelInfo) (fantasy.LanguageModel, error) {
	if info.BYOK != "" {
		return nil, fmt.Errorf("model %s runs on a team key: use BYOKLanguageModel", info.ID)
	}
	if lm, ok := r.models.Load(info.Key()); ok {
		return lm.(fantasy.LanguageModel), nil //nolint:forcetypeassert // only LanguageModel values are stored
	}
	p, ok := r.providers[info.Provider]
	if !ok {
		return nil, fmt.Errorf("provider %s is not configured", info.Provider)
	}
	lm, err := p.LanguageModel(ctx, info.APIID)
	if err != nil {
		return nil, err
	}
	if r.wrap != nil {
		lm = r.wrap(lm, info)
	}
	actual, _ := r.models.LoadOrStore(info.Key(), lm)
	return actual.(fantasy.LanguageModel), nil //nolint:forcetypeassert // only LanguageModel values are stored
}

// Override serves lm for info instead of a provider model (tests and
// custom model implementations).
func (r *Registry) Override(info *ModelInfo, lm fantasy.LanguageModel) {
	if r.wrap != nil {
		lm = r.wrap(lm, info)
	}
	r.models.Store(info.Key(), lm)
}
