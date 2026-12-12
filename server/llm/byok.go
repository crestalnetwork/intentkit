package llm

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"charm.land/fantasy"
	"charm.land/fantasy/providers/vercel"
	"github.com/goccy/go-yaml"
)

// BYOK (bring your own key): a team stores its own API key for a provider
// and runs catalog models on it. The models stay the catalog's: a row is
// offered on the provider of its own kind (OpenRouter, OpenAI and Google
// rows) and on every provider its catalog.yaml byok routes name. The BYOK
// row is a copy of that row with the id "byok:<provider>:<row id>", the
// provider's model id and the provider kind it runs as.

// BYOKProvider is a provider a team can bring its own key for.
type BYOKProvider string

// BYOK providers.
const (
	BYOKOpenRouter BYOKProvider = "openrouter"
	BYOKVercel     BYOKProvider = "vercel"
	BYOKOpenAI     BYOKProvider = "openai"
	BYOKAnthropic  BYOKProvider = "anthropic"
	BYOKGemini     BYOKProvider = "gemini"
	BYOKOpenCodeGo BYOKProvider = "opencode_go"
)

// byokSpec describes a BYOK provider.
type byokSpec struct {
	provider BYOKProvider
	name     string
	// keyURL is where users create a key.
	keyURL string
	// checkURL is a cheap authenticated read telling a valid key from a
	// rejected one; auth puts the key on its request.
	checkURL string
	auth     func(req *http.Request, key string)
	// kinds maps a route's api (catalog.yaml) to the provider kind it runs
	// as; "" is the default api.
	kinds map[string]Provider
}

// openCodeGoBaseURL is the OpenCode Go API root; a variable for tests.
var openCodeGoBaseURL = "https://opencode.ai/inference/go"

const openCodeSessionHeader = "x-opencode-session"

func bearer(req *http.Request, key string) { req.Header.Set("Authorization", "Bearer "+key) }

// byokSpecs lists the BYOK providers in display order; a variable for tests.
var byokSpecs = []byokSpec{
	{BYOKOpenRouter, "OpenRouter", "https://openrouter.ai/settings/keys",
		"https://openrouter.ai/api/v1/key", bearer, map[string]Provider{"": ProviderOpenRouter}},
	{BYOKVercel, "Vercel AI Gateway", "https://vercel.com/docs/ai-gateway/authentication",
		"https://ai-gateway.vercel.sh/v1/credits", bearer, map[string]Provider{"": ProviderVercel}},
	{BYOKOpenAI, "OpenAI", "https://platform.openai.com/api-keys",
		"https://api.openai.com/v1/models", bearer, map[string]Provider{"": ProviderOpenAI}},
	{BYOKAnthropic, "Anthropic", "https://platform.claude.com/settings/keys",
		"https://api.anthropic.com/v1/models", func(req *http.Request, key string) {
			req.Header.Set("x-api-key", key)
			req.Header.Set("anthropic-version", "2023-06-01")
		}, map[string]Provider{"": ProviderAnthropic}},
	{BYOKGemini, "Google Gemini", "https://aistudio.google.com/apikey",
		"https://generativelanguage.googleapis.com/v1beta/models?pageSize=1", func(req *http.Request, key string) {
			req.Header.Set("x-goog-api-key", key)
		}, map[string]Provider{"": ProviderGoogle}},
	// OpenCode Go serves each model on one wire protocol
	// (https://opencode.ai/docs/go/) and refuses requests without a session.
	{BYOKOpenCodeGo, "OpenCode Go", "https://opencode.ai/docs/go/",
		openCodeGoBaseURL + "/v1/models", func(req *http.Request, key string) {
			bearer(req, key)
			req.Header.Set(openCodeSessionHeader, "intentkit-key-check")
		}, map[string]Provider{
			"": ProviderOpenCodeGo, "chat": ProviderOpenCodeGo,
			"responses": ProviderOpenCodeGoResponses, "anthropic": ProviderOpenCodeGoAnthropic,
		}},
}

// BYOKProviders lists the BYOK providers in display order.
var BYOKProviders = func() []BYOKProvider {
	out := make([]BYOKProvider, len(byokSpecs))
	for i, s := range byokSpecs {
		out[i] = s.provider
	}
	return out
}()

func (p BYOKProvider) spec() (byokSpec, bool) {
	i := slices.IndexFunc(byokSpecs, func(s byokSpec) bool { return s.provider == p })
	if i < 0 {
		return byokSpec{}, false
	}
	return byokSpecs[i], true
}

// Valid reports whether p is a known BYOK provider.
func (p BYOKProvider) Valid() bool {
	_, ok := p.spec()
	return ok
}

// Name is the provider's display name.
func (p BYOKProvider) Name() string {
	if s, ok := p.spec(); ok {
		return s.name
	}
	return string(p)
}

// KeyURL is where a user creates a key for p.
func (p BYOKProvider) KeyURL() string {
	s, _ := p.spec()
	return s.keyURL
}

// ownBYOK returns the BYOK provider serving rows of kind under their own
// api id (OpenRouter, OpenAI and Google rows).
func ownBYOK(kind Provider) (BYOKProvider, bool) {
	for _, s := range byokSpecs {
		if s.kinds[""] == kind {
			return s.provider, true
		}
	}
	return "", false
}

// BYOKRoute is how a BYOK provider serves a catalog model. In catalog.yaml
// a bare string is the model id on the provider's default protocol.
type BYOKRoute struct {
	// APIID is the provider's model id.
	APIID string `yaml:"id"`
	// API is the wire protocol on OpenCode Go: "chat" (default),
	// "responses" or "anthropic".
	API string `yaml:"api"`
}

// UnmarshalYAML accepts a bare model id or an {id, api} mapping.
func (r *BYOKRoute) UnmarshalYAML(b []byte) error {
	var id string
	if err := yaml.Unmarshal(b, &id); err == nil {
		*r = BYOKRoute{APIID: id}
		return nil
	}
	type plain BYOKRoute
	return yaml.Unmarshal(b, (*plain)(r))
}

const byokPrefix = "byok:"

// byokID returns the id of the BYOK row serving the row baseID on p.
func byokID(p BYOKProvider, baseID string) string {
	return byokPrefix + string(p) + ":" + baseID
}

// IsBYOK reports whether id names a BYOK row (valid or not).
func IsBYOK(id string) bool { return strings.HasPrefix(id, byokPrefix) }

// ParseBYOKID splits a BYOK row id into its provider and base row id.
func ParseBYOKID(id string) (p BYOKProvider, baseID string, ok bool) {
	rest, ok := strings.CutPrefix(id, byokPrefix)
	if !ok {
		return "", "", false
	}
	name, base, ok := strings.Cut(rest, ":")
	if !ok || base == "" || !BYOKProvider(name).Valid() {
		return "", "", false
	}
	return BYOKProvider(name), base, true
}

// byokRows holds the BYOK rows derived from the catalog's enabled rows.
type byokRows struct {
	rows       map[string]*ModelInfo         // by id
	byProvider map[BYOKProvider][]*ModelInfo // sorted by base key
	// base and index resolve the base part of an unknown BYOK id (an api
	// id, a legacy id) like platform ids resolve.
	base  map[string]*ModelInfo
	index map[string][]string
}

func deriveBYOK(base map[string]*ModelInfo) (byokRows, error) {
	out := byokRows{
		rows: map[string]*ModelInfo{}, byProvider: map[BYOKProvider][]*ModelInfo{},
		base: base, index: buildIndex(base),
	}
	for _, key := range slices.Sorted(maps.Keys(base)) {
		m := base[key]
		routes := maps.Clone(m.BYOKRoutes)
		if p, ok := ownBYOK(m.Provider); ok {
			if _, set := routes[p]; !set {
				if routes == nil {
					routes = map[BYOKProvider]BYOKRoute{}
				}
				routes[p] = BYOKRoute{APIID: m.APIID}
			}
		}
		for p, r := range routes {
			row, err := m.byokRow(p, r)
			if err != nil {
				return out, fmt.Errorf("llm catalog %s: %w", m.ID, err)
			}
			if _, dup := out.rows[row.ID]; dup {
				return out, fmt.Errorf("llm catalog: duplicate byok row %s", row.ID)
			}
			out.rows[row.ID] = row
			out.byProvider[p] = append(out.byProvider[p], row)
		}
	}
	return out, nil
}

func (m *ModelInfo) byokRow(p BYOKProvider, r BYOKRoute) (*ModelInfo, error) {
	s, ok := p.spec()
	if !ok {
		return nil, fmt.Errorf("unknown byok provider %q", p)
	}
	kind, ok := s.kinds[r.API]
	if !ok {
		return nil, fmt.Errorf("byok provider %s has no api %q", p, r.API)
	}
	if r.APIID == "" {
		return nil, fmt.Errorf("byok route %s has no id", p)
	}
	row := *m
	row.ID, row.APIID, row.Provider, row.BYOK = byokID(p, m.ID), r.APIID, kind, p
	row.LegacyIDs, row.BYOKRoutes = nil, nil
	if kind != ProviderOpenRouter {
		row.OriginProvider = "" // an OpenRouter upstream pin
	}
	return &row, nil
}

func (b byokRows) get(id string) (*ModelInfo, bool) {
	if m, ok := b.rows[id]; ok {
		return m, true
	}
	p, baseID, ok := ParseBYOKID(id)
	if !ok {
		return nil, false
	}
	for _, key := range b.index[baseID] {
		if m, ok := b.rows[byokID(p, b.base[key].ID)]; ok {
			return m, true
		}
	}
	return nil, false
}

// BYOKModels returns the rows p serves on a team key.
func (c *Catalog) BYOKModels(p BYOKProvider) []*ModelInfo {
	return c.byok.byProvider[p]
}

// BYOKLanguageModel returns the language model of a BYOK row on a team's
// key. The client is built per call on the shared HTTP client (cheap), so a
// replaced or removed key never lingers in a cache.
func (r *Registry) BYOKLanguageModel(ctx context.Context, info *ModelInfo, apiKey string) (fantasy.LanguageModel, error) {
	if info.BYOK == "" {
		return nil, fmt.Errorf("model %s is not a byok model", info.ID)
	}
	p, err := r.byokProvider(info.Provider, apiKey)
	if err != nil {
		return nil, fmt.Errorf("byok provider %s: %w", info.BYOK, err)
	}
	lm, err := p.LanguageModel(ctx, info.APIID)
	if err != nil {
		return nil, err
	}
	if r.wrap != nil {
		lm = r.wrap(lm, info)
	}
	return lm, nil
}

func (r *Registry) byokProvider(kind Provider, key string) (fantasy.Provider, error) {
	switch kind {
	case ProviderOpenRouter:
		return newOpenRouter(key, r.http)
	case ProviderOpenAI:
		return newOpenAIResponses(string(kind), "", key, r.http)
	case ProviderGoogle:
		return newGemini(key, r.http)
	case ProviderAnthropic:
		return newAnthropic(string(kind), "", key, r.http)
	case ProviderVercel:
		return vercel.New(vercel.WithAPIKey(key), vercel.WithHTTPClient(r.http), vercel.WithUserAgent(userAgent))
	case ProviderOpenCodeGo:
		return compat(string(kind), openCodeGoBaseURL+"/openai/v1", key, r.http)
	case ProviderOpenCodeGoResponses:
		return newOpenAIResponses(string(kind), openCodeGoBaseURL+"/openai/v1", key, r.http)
	case ProviderOpenCodeGoAnthropic:
		return newAnthropic(string(kind), openCodeGoBaseURL+"/anthropic", key, r.http)
	}
	return nil, fmt.Errorf("provider %s does not run byok models", kind)
}

// ErrBYOKKeyRejected is returned by CheckBYOKKey when the provider refuses
// the key.
var ErrBYOKKeyRejected = errors.New("the provider rejected this API key")

// CheckBYOKKey asks p whether key is valid. It returns ErrBYOKKeyRejected
// when the provider refuses it, nil when it accepts it, and another error
// when the answer is inconclusive (network, provider outage, rate limit).
func CheckBYOKKey(ctx context.Context, hc *http.Client, p BYOKProvider, key string) error {
	s, ok := p.spec()
	if !ok {
		return fmt.Errorf("unknown byok provider %q", p)
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.checkURL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", userAgent)
	s.auth(req, key)
	resp, err := hc.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
	switch {
	case resp.StatusCode < 300:
		return nil
	case resp.StatusCode == http.StatusUnauthorized,
		// Gemini answers an unknown key with 400 API_KEY_INVALID and a key
		// restricted to other Google APIs with 403.
		p == BYOKGemini && (resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusForbidden):
		return ErrBYOKKeyRejected
	}
	// Elsewhere 403 can be a key scoped away from the read but able to
	// chat (OpenAI restricted keys): inconclusive.
	return fmt.Errorf("%s key check: status %d", p, resp.StatusCode)
}
