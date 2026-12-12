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

// localRoutes serve the single-user local API: no auth, everything belongs
// to the built-in "system" user and team.
func (s *Server) localRoutes(e *echo.Echo) {
	g := e.Group("", s.requireUser)
	sys := models.SystemID

	g.GET("/agents", func(c *echo.Context) error {
		var agents []models.Agent
		if err := s.env.DB.WithContext(c.Request().Context()).
			Where("team_id = ? AND archived_at IS NULL", sys).Order("created_at DESC").Find(&agents).Error; err != nil {
			return err
		}
		return s.writeAgents(c, agents)
	})
	g.POST("/agents", func(c *echo.Context) error { return s.createAgent(c, sys, sys) })
	g.POST("/agents/upload-picture", func(c *echo.Context) error { return s.uploadPicture(c, "avatars/") })
	g.GET("/agents/:agent_id", func(c *echo.Context) error {
		a, err := s.loadAgent(c.Request().Context(), c.Param("agent_id"))
		if err != nil {
			return err
		}
		return s.writeAgent(c, http.StatusOK, a)
	})
	g.GET("/agents/:agent_id/editable", func(c *echo.Context) error {
		a, err := s.loadAgent(c.Request().Context(), c.Param("agent_id"))
		if err != nil {
			return err
		}
		v, err := s.agentView(c.Request().Context(), a, true)
		if err != nil {
			return err
		}
		return c.JSON(http.StatusOK, v)
	})
	g.PATCH("/agents/:agent_id", func(c *echo.Context) error {
		a, err := s.loadAgent(c.Request().Context(), c.Param("agent_id"))
		if err != nil {
			return err
		}
		return s.updateAgent(c, a, false)
	})
	g.PUT("/agents/:agent_id", func(c *echo.Context) error {
		a, err := s.loadAgent(c.Request().Context(), c.Param("agent_id"))
		if err != nil {
			return err
		}
		return s.updateAgent(c, a, true)
	})
	g.PUT("/agents/:agent_id/archive", func(c *echo.Context) error {
		a, err := s.loadAgent(c.Request().Context(), c.Param("agent_id"))
		if err != nil {
			return err
		}
		return s.archiveAgent(c, a)
	})
	g.PUT("/agents/:agent_id/reactivate", func(c *echo.Context) error {
		a, err := s.loadAgent(c.Request().Context(), c.Param("agent_id"))
		if err != nil {
			return err
		}
		return s.reactivateAgent(c, a)
	})

	threads := chatThreads{s: s}
	// agentRef resolves the :aid path parameter (id or slug) to an id.
	agentRef := func(c *echo.Context) (string, error) {
		a, err := s.loadAgent(c.Request().Context(), c.Param("aid"))
		if err != nil {
			return "", err
		}
		return a.ID, nil
	}
	withAgent := func(fn func(c *echo.Context, agentID string) error) echo.HandlerFunc {
		return func(c *echo.Context) error {
			id, err := agentRef(c)
			if err != nil {
				return err
			}
			return fn(c, id)
		}
	}
	g.GET("/agents/:aid/chats", withAgent(threads.list))
	g.POST("/agents/:aid/chats", withAgent(threads.create))
	g.PATCH("/agents/:aid/chats/:chat_id", withAgent(threads.update))
	g.DELETE("/agents/:aid/chats/:chat_id", withAgent(threads.remove))
	g.GET("/agents/:aid/chats/:chat_id/messages", withAgent(func(c *echo.Context, id string) error {
		return threads.messages(c, id)
	}))
	g.POST("/agents/:aid/chats/:chat_id/messages/retry", withAgent(threads.retry))
	g.POST("/agents/:aid/chats/:chat_id/messages", withAgent(func(c *echo.Context, id string) error {
		return threads.send(c, id, sys, nil)
	}))
	g.POST("/agents/:aid/chats/:chat_id/cancel", withAgent(threads.cancel))
	if s.autonomous != nil {
		autonomous.RegisterLocal(g, s.autonomous)
	}
	links.RegisterLocal(g, s.env)
	wallets.RegisterLocal(g, s.env)

	if s.lead != nil {
		leadID := lead.AgentID(sys)
		prepare := func(c *echo.Context) func(engine.Request) (engine.Request, error) {
			return func(r engine.Request) (engine.Request, error) {
				return s.lead.LeadRequest(c.Request().Context(), sys, userOf(c), r)
			}
		}
		g.GET("/lead/info", func(c *echo.Context) error { return s.leadInfo(c, sys) })
		g.GET("/lead/chats", func(c *echo.Context) error { return threads.list(c, leadID) })
		g.POST("/lead/chats", func(c *echo.Context) error { return threads.create(c, leadID) })
		g.PATCH("/lead/chats/:chat_id", func(c *echo.Context) error { return threads.update(c, leadID) })
		g.DELETE("/lead/chats/:chat_id", func(c *echo.Context) error { return threads.remove(c, leadID) })
		g.GET("/lead/chats/:chat_id/messages", func(c *echo.Context) error { return threads.messages(c, leadID) })
		g.POST("/lead/chats/:chat_id/messages", func(c *echo.Context) error { return threads.send(c, leadID, sys, prepare(c)) })
		g.POST("/lead/chats/:chat_id/cancel", func(c *echo.Context) error { return threads.cancel(c, leadID) })
	}
	s.leadLocalChannelRoutes(g)

	s.localContentRoutes(g)
	s.publicRoutes(e)
}

func (s *Server) leadInfo(c *echo.Context, team string) error {
	a, err := s.lead.LeadAgent(c.Request().Context(), team)
	if err != nil {
		return err
	}
	v, err := s.agentView(c.Request().Context(), a, true)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, v)
}
