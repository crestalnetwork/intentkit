package api

import (
	"net/http"

	"github.com/labstack/echo/v5"

	"github.com/crestalnetwork/intentkit/server/autonomous"
	"github.com/crestalnetwork/intentkit/server/engine"
	"github.com/crestalnetwork/intentkit/server/lead"
	"github.com/crestalnetwork/intentkit/server/links"
	"github.com/crestalnetwork/intentkit/server/models"
	"github.com/crestalnetwork/intentkit/server/wallets"
)

// teamRoutes serve the multi-team API authenticated with Supabase tokens.
func (s *Server) teamRoutes(e *echo.Echo) {
	member := s.requireRole(models.RoleMember)
	admin := s.requireRole(models.RoleAdmin)

	// Public or own agents, optionally authenticated.
	e.GET("/agents/:agent_id", func(c *echo.Context) error {
		ctx := c.Request().Context()
		a, err := s.loadAgent(ctx, c.Param("agent_id"))
		if err != nil {
			return err
		}
		if !a.IsPublic() {
			uid := userOf(c)
			if uid == "" || a.TeamID == nil {
				return errNotFound("AgentNotFound", "Agent not found")
			}
			role, err := s.memberRole(ctx, *a.TeamID, uid)
			if err != nil {
				return err
			}
			if role == "" {
				return errNotFound("AgentNotFound", "Agent not found")
			}
		}
		return s.writeAgent(c, http.StatusOK, a)
	}, s.optionalUser)

	t := e.Group("/teams/:team_id")
	t.GET("/agents", func(c *echo.Context) error {
		var agents []models.Agent
		if err := s.env.DB.WithContext(c.Request().Context()).
			Where("team_id = ? AND archived_at IS NULL", teamOf(c)).Order("created_at DESC").Find(&agents).Error; err != nil {
			return err
		}
		return s.writeAgents(c, agents)
	}, member)
	t.POST("/agents", func(c *echo.Context) error { return s.createAgent(c, userOf(c), teamOf(c)) }, member)
	t.POST("/upload-picture", func(c *echo.Context) error { return s.uploadPicture(c, "teams/"+teamOf(c)+"/") }, admin)
	t.GET("/agents/:agent_id", s.withTeamAgent(func(c *echo.Context, a *models.Agent) error {
		return s.writeAgent(c, http.StatusOK, a)
	}, true), member)
	t.GET("/agents/:agent_id/editable", s.withTeamAgent(func(c *echo.Context, a *models.Agent) error {
		v, err := s.agentView(c.Request().Context(), a, true)
		if err != nil {
			return err
		}
		return c.JSON(http.StatusOK, v)
	}, false), member)
	t.PATCH("/agents/:agent_id", s.withTeamAgent(func(c *echo.Context, a *models.Agent) error {
		return s.updateAgent(c, a, false)
	}, false), member)
	t.PUT("/agents/:agent_id/archive", s.withTeamAgent(s.archiveAgent, false), member)
	t.PUT("/agents/:agent_id/reactivate", s.withTeamAgent(s.reactivateAgent, false), member)
	t.PUT("/agents/:agent_id/publish", s.withTeamAgent(s.publishAgent, false), member)
	t.PUT("/agents/:agent_id/unpublish", s.withTeamAgent(s.unpublishAgent, false), member)

	threads := chatThreads{s: s}
	accessible := func(fn func(c *echo.Context, agentID string) error) echo.HandlerFunc {
		return s.withTeamAgent(func(c *echo.Context, a *models.Agent) error { return fn(c, a.ID) }, true)
	}
	t.GET("/agents/:agent_id/chats", accessible(threads.list), member)
	t.POST("/agents/:agent_id/chats", accessible(threads.create), member)
	t.PATCH("/agents/:agent_id/chats/:chat_id", accessible(threads.update), member)
	t.DELETE("/agents/:agent_id/chats/:chat_id", accessible(threads.remove), member)
	t.GET("/agents/:agent_id/chats/:chat_id/messages", accessible(func(c *echo.Context, id string) error {
		return threads.messages(c, id)
	}), member)
	t.POST("/agents/:agent_id/chats/:chat_id/messages/retry", accessible(threads.retry), member)
	t.POST("/agents/:agent_id/chats/:chat_id/messages", accessible(func(c *echo.Context, id string) error {
		return threads.send(c, id, teamOf(c), nil)
	}), member)
	t.POST("/agents/:agent_id/chats/:chat_id/cancel", accessible(threads.cancel), member)
	if s.autonomous != nil {
		autonomous.RegisterTeam(t, s.autonomous, member, func(c *echo.Context) (string, string) { return userOf(c), teamOf(c) })
	}
	links.RegisterTeam(e.Group(""), s.env, s.requireUser, member, func(c *echo.Context) (string, string) { return userOf(c), teamOf(c) })
	wallets.RegisterTeam(t, s.env, member, admin, func(c *echo.Context) (string, string) { return userOf(c), teamOf(c) })
	s.byokRoutes(t, member, admin)

	if s.lead != nil {
		leadID := func(c *echo.Context) string { return lead.AgentID(teamOf(c)) }
		prepare := func(c *echo.Context) func(engine.Request) (engine.Request, error) {
			return func(r engine.Request) (engine.Request, error) {
				return s.lead.LeadRequest(c.Request().Context(), teamOf(c), userOf(c), r)
			}
		}
		t.GET("/lead/info", func(c *echo.Context) error { return s.leadInfo(c, teamOf(c)) }, member)
		t.GET("/lead/chats", func(c *echo.Context) error { return threads.list(c, leadID(c)) }, member)
		t.POST("/lead/chats", func(c *echo.Context) error { return threads.create(c, leadID(c)) }, member)
		t.PATCH("/lead/chats/:chat_id", func(c *echo.Context) error { return threads.update(c, leadID(c)) }, member)
		t.DELETE("/lead/chats/:chat_id", func(c *echo.Context) error { return threads.remove(c, leadID(c)) }, member)
		t.GET("/lead/chats/:chat_id/messages", func(c *echo.Context) error { return threads.messages(c, leadID(c)) }, member)
		t.POST("/lead/chats/:chat_id/messages", func(c *echo.Context) error {
			return threads.send(c, leadID(c), teamOf(c), prepare(c))
		}, member)
		t.POST("/lead/chats/:chat_id/cancel", func(c *echo.Context) error { return threads.cancel(c, leadID(c)) }, member)
	}
	s.leadTeamChannelRoutes(e, t, member, admin)

	s.userRoutes(e)
	s.teamManagementRoutes(e, member, admin)
	s.publicRoutes(e)
}

// withTeamAgent loads the :agent_id agent for a team route. With
// allowPublic, public agents of other teams are accessible (chat), else
// only the team's own agents (management).
func (s *Server) withTeamAgent(fn func(c *echo.Context, a *models.Agent) error, allowPublic bool) echo.HandlerFunc {
	return func(c *echo.Context) error {
		a, err := s.loadAgent(c.Request().Context(), c.Param("agent_id"))
		if err != nil {
			return err
		}
		own := a.TeamID != nil && *a.TeamID == teamOf(c)
		if !own && (!allowPublic || !a.IsPublic()) {
			return errNotFound("AgentNotFound", "Agent not found")
		}
		return fn(c, a)
	}
}
