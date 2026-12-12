package links

import (
	"net/http"
	"strings"

	"github.com/hack-fan/x/xerr"
	"github.com/labstack/echo/v5"
	"go.uber.org/zap"

	"github.com/crestalnetwork/intentkit/server/models"
	"github.com/crestalnetwork/intentkit/server/tool"
)

// Identity returns the authenticated user and the team of a team-API
// request (set by the auth and role middleware; no team on routes outside
// /teams/:team_id).
type Identity func(c *echo.Context) (userID, teamID string)

// RegisterLocal mounts the Links routes of the local API on g (the root
// group). The local deployment has one implicit user and its lead lives on
// the synthetic system team, so there are no role checks (levels are
// still recorded):
//
//	GET    /lead/links                list apps and linked accounts
//	POST   /lead/links/:app/connect   start linking; returns {"url"}
//	DELETE /lead/links/:link_id       unlink
//	POST   /lead/links/complete       finish after the OAuth callback
func RegisterLocal(g *echo.Group, env *tool.Env) {
	h := handlers{s: For(env), verify: false,
		who: func(*echo.Context) (string, string) { return models.SystemID, models.SystemID }}
	g.GET("/lead/links", h.list)
	g.POST("/lead/links/complete", h.complete)
	g.POST("/lead/links/:app/connect", h.connect)
	g.DELETE("/lead/links/:link_id", h.remove)
}

// RegisterTeam mounts the Links routes of the team API on g (the root
// group, as the complete route is not team-scoped). user authenticates the
// caller, member also requires membership of :team_id. Level checks
// (admin for team-level apps, owner or admin to unlink a personal account)
// happen in the service.
//
//	GET    /teams/:team_id/lead/links                member
//	POST   /teams/:team_id/lead/links/:app/connect   member
//	DELETE /teams/:team_id/lead/links/:link_id       member
//	POST   /lead/links/complete                      user
//
// The complete route is not team-scoped: the callback carries only the
// Composio account id, whose pending row names the team.
func RegisterTeam(g *echo.Group, env *tool.Env, user, member echo.MiddlewareFunc, who Identity) {
	h := handlers{s: For(env), verify: true, who: who}
	g.GET("/teams/:team_id/lead/links", h.list, member)
	g.POST("/teams/:team_id/lead/links/:app/connect", h.connect, member)
	g.DELETE("/teams/:team_id/lead/links/:link_id", h.remove, member)
	g.POST("/lead/links/complete", h.complete, user)
}

type handlers struct {
	s *Service
	// verify enables the role checks (team API).
	verify bool
	who    Identity
}

// orFail passes API errors through and replaces any other failure (an
// upstream or database error, logged) with a generic one.
func (h handlers) orFail(err error, status int, key, msg string) error {
	if _, ok := xerr.As(err); ok {
		return err
	}
	h.s.log.Error(msg, zap.Error(err))
	return xerr.New(status, key, msg)
}

func (h handlers) list(c *echo.Context) error {
	user, team := h.who(c)
	page, err := h.s.List(c.Request().Context(), team, user)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, page)
}

func (h handlers) connect(c *echo.Context) error {
	user, team := h.who(c)
	url, err := h.s.Connect(c.Request().Context(), team, c.Param("app"), user, h.verify)
	if err != nil {
		return h.orFail(err, http.StatusBadGateway, "LinkInitiationFailed", "Could not start the link flow. Please try again.")
	}
	return c.JSON(http.StatusOK, map[string]string{"url": url})
}

func (h handlers) remove(c *echo.Context) error {
	user, team := h.who(c)
	if err := h.s.Delete(c.Request().Context(), team, c.Param("link_id"), user, h.verify); err != nil {
		return err
	}
	return c.NoContent(http.StatusNoContent)
}

type completeRequest struct {
	ConnectedAccountID string `json:"connected_account_id"`
}

// completeResponse names the team and app the link bound, so the SPA can
// route back.
type completeResponse struct {
	TeamID string `json:"team_id"`
	App    string `json:"app"`
}

func (h handlers) complete(c *echo.Context) error {
	var req completeRequest
	if err := c.Bind(&req); err != nil {
		return xerr.New(http.StatusUnprocessableEntity, "ValidationError", err.Error())
	}
	req.ConnectedAccountID = strings.TrimSpace(req.ConnectedAccountID)
	if req.ConnectedAccountID == "" {
		return xerr.New(http.StatusUnprocessableEntity, "ValidationError", "connected_account_id is required")
	}
	user, _ := h.who(c)
	link, err := h.s.Complete(c.Request().Context(), user, req.ConnectedAccountID, h.verify)
	if err != nil {
		return h.orFail(err, http.StatusBadRequest, "LinkFailed", "Could not complete the link. Please try again.")
	}
	return c.JSON(http.StatusOK, completeResponse{TeamID: link.TeamID, App: link.App})
}
