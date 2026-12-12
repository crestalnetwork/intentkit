package api

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/labstack/echo/v5"
	"go.uber.org/zap"

	"github.com/crestalnetwork/intentkit/server/llm"
	"github.com/crestalnetwork/intentkit/server/models"
)

// byokRoutes serve a team's own LLM provider keys (BYOK, bring your own
// key): the team's agents run catalog models on them (llm/byok.go) and the
// model calls are not billed in credits. Members see which providers have a
// key, never the key; admins set and remove keys.
func (s *Server) byokRoutes(t *echo.Group, member, admin echo.MiddlewareFunc) {
	t.GET("/byok", s.listBYOK, member)
	t.PUT("/byok/:provider", s.setBYOKKey, admin)
	t.DELETE("/byok/:provider", s.removeBYOKKey, admin)
	t.GET("/llms", s.listTeamModels, member)
}

// byokView is one BYOK provider as the team sees it.
type byokView struct {
	Provider   llm.BYOKProvider `json:"provider"`
	Name       string           `json:"name"`
	KeyURL     string           `json:"key_url"`
	Configured bool             `json:"configured"`
	// KeyHint is the key's last characters.
	KeyHint   string     `json:"key_hint,omitempty"`
	UpdatedAt *time.Time `json:"updated_at,omitempty"`
	// Models are the names of the catalog models the provider serves.
	Models []string `json:"models"`
	// AgentCount counts the team's agents running on this provider.
	AgentCount int `json:"agent_count"`
}

func (s *Server) byokView(p llm.BYOKProvider, k *models.TeamLLMKey, agents int) byokView {
	v := byokView{Provider: p, Name: p.Name(), KeyURL: p.KeyURL(), AgentCount: agents, Models: []string{}}
	for _, m := range s.env.LLM.Catalog().BYOKModels(p) {
		v.Models = append(v.Models, m.Name)
	}
	if k != nil {
		v.Configured, v.KeyHint, v.UpdatedAt = true, keyHint(string(k.APIKey)), &k.UpdatedAt
	}
	return v
}

// keyHint shows the last four characters of a key long enough to keep the
// rest secret.
func keyHint(key string) string {
	if len(key) < 16 {
		return ""
	}
	return "…" + key[len(key)-4:]
}

// byokAgentCounts counts a team's live agents per BYOK provider their
// model runs on.
func (s *Server) byokAgentCounts(ctx context.Context, teamID string) (map[llm.BYOKProvider]int, error) {
	byModel, err := models.CountAgentsByModel(ctx, s.env.DB, teamID)
	out := map[llm.BYOKProvider]int{}
	for id, n := range byModel {
		if p, _, ok := llm.ParseBYOKID(id); ok {
			out[p] += n
		}
	}
	return out, err
}

func (s *Server) listBYOK(c *echo.Context) error {
	ctx, team := c.Request().Context(), teamOf(c)
	keys, err := models.ListTeamLLMKeys(ctx, s.env.DB, team)
	if err != nil {
		return err
	}
	agents, err := s.byokAgentCounts(ctx, team)
	if err != nil {
		return err
	}
	out := make([]byokView, 0, len(llm.BYOKProviders))
	for _, p := range llm.BYOKProviders {
		var key *models.TeamLLMKey
		if i := slices.IndexFunc(keys, func(k models.TeamLLMKey) bool { return k.Provider == string(p) }); i >= 0 {
			key = &keys[i]
		}
		out = append(out, s.byokView(p, key, agents[p]))
	}
	return c.JSON(http.StatusOK, out)
}

func (s *Server) setBYOKKey(c *echo.Context) error {
	ctx := c.Request().Context()
	p, err := byokProvider(c)
	if err != nil {
		return err
	}
	var req struct {
		APIKey string `json:"api_key"`
	}
	if err := bind(c, &req); err != nil {
		return err
	}
	key := strings.TrimSpace(req.APIKey)
	if len(key) < 8 || len(key) > 1024 || strings.ContainsAny(key, " \t\r\n") {
		return validation("api_key must be 8 to 1024 characters without spaces")
	}
	switch err := llm.CheckBYOKKey(ctx, s.env.HTTP, p, key); {
	case errors.Is(err, llm.ErrBYOKKeyRejected):
		return errHTTP(http.StatusUnprocessableEntity, "BYOKKeyRejected", p.Name()+" rejected this API key")
	case err != nil:
		// Inconclusive (outage, rate limit): keep the key; a bad one fails
		// the agent's run with a clear message.
		s.log.Warn("byok key check inconclusive", zap.String("provider", string(p)), zap.Error(err))
	}
	k := &models.TeamLLMKey{TeamID: teamOf(c), Provider: string(p), APIKey: models.Secret(key), UpdatedBy: userOf(c)}
	if err := models.SaveTeamLLMKey(ctx, s.env.DB, k); err != nil {
		return err
	}
	agents, err := s.byokAgentCounts(ctx, k.TeamID)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, s.byokView(p, k, agents[p]))
}

func (s *Server) removeBYOKKey(c *echo.Context) error {
	p, err := byokProvider(c)
	if err != nil {
		return err
	}
	found, err := models.DeleteTeamLLMKey(c.Request().Context(), s.env.DB, teamOf(c), string(p))
	if err != nil {
		return err
	}
	if !found {
		return errNotFound("BYOKKeyNotFound", "No "+p.Name()+" key is set")
	}
	return c.NoContent(http.StatusNoContent)
}

func byokProvider(c *echo.Context) (llm.BYOKProvider, error) {
	p := llm.BYOKProvider(c.Param("provider"))
	if !p.Valid() {
		return "", errNotFound("BYOKProviderNotFound", "Unknown BYOK provider")
	}
	return p, nil
}

// listTeamModels lists the models a team's agents can choose: the
// platform's, then the BYOK rows of each provider the team has a key for.
func (s *Server) listTeamModels(c *echo.Context) error {
	keys, err := models.TeamLLMKeyProviders(c.Request().Context(), s.env.DB, teamOf(c))
	if err != nil {
		return err
	}
	cat := s.env.LLM.Catalog()
	out := s.modelViews(nil, cat.All())
	for _, p := range llm.BYOKProviders {
		if slices.Contains(keys, string(p)) {
			out = s.modelViews(out, cat.BYOKModels(p))
		}
	}
	return c.JSON(http.StatusOK, out)
}
