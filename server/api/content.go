package api

import (
	"net/http"
	"strconv"

	"github.com/labstack/echo/v5"

	"github.com/crestalnetwork/intentkit/server/content"
	"github.com/crestalnetwork/intentkit/server/models"
)

// Content lists (all activities, an agent's posts, ...) return the newest
// rows up to ?limit. The Python service ignored the limit the frontends
// send and returned every row; the cap keeps these lists bounded. Like the
// Python API, a bad limit is not an error: it falls back to the default.
const (
	defaultContentLimit = 100
	maxContentLimit     = 500
)

func contentLimit(c *echo.Context) int {
	n, err := strconv.Atoi(c.QueryParam("limit"))
	if err != nil || n < 1 {
		return defaultContentLimit
	}
	return min(n, maxContentLimit)
}

// writeActivities lists the latest activities of an agent (or all, "").
func (s *Server) writeActivities(c *echo.Context, agentID string) error {
	rows, err := content.ListActivities(c.Request().Context(), s.env.DB, agentID, contentLimit(c))
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, rows)
}

// writePosts lists the latest posts of an agent (or all, ""), without
// their bodies.
func (s *Server) writePosts(c *echo.Context, agentID string) error {
	rows, err := content.ListPostBriefs(c.Request().Context(), s.env.DB, agentID, contentLimit(c))
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, rows)
}

// writeActivityFeed returns a page (?limit 1-100, ?cursor) of a team's
// activity feed.
func (s *Server) writeActivityFeed(c *echo.Context, teamID string) error {
	limit, err := pageLimit(c, 20)
	if err != nil {
		return err
	}
	page, err := content.ActivityFeed(c.Request().Context(), s.env.DB, teamID, limit, c.QueryParam("cursor"))
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, page)
}

// writePostFeed returns a page of a team's post feed.
func (s *Server) writePostFeed(c *echo.Context, teamID string) error {
	limit, err := pageLimit(c, 20)
	if err != nil {
		return err
	}
	page, err := content.PostFeed(c.Request().Context(), s.env.DB, teamID, limit, c.QueryParam("cursor"))
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, page)
}

// localContentRoutes serve the local API's content, subscriptions, skills,
// memory and WeChat routes (all as the system team).
func (s *Server) localContentRoutes(g *echo.Group) {
	db := s.env.DB
	sys := models.SystemID
	// withAgent resolves the :aid path parameter (id or slug).
	withAgent := func(fn func(c *echo.Context, agentID string) error) echo.HandlerFunc {
		return func(c *echo.Context) error {
			a, err := s.loadAgent(c.Request().Context(), c.Param("aid"))
			if err != nil {
				return err
			}
			return fn(c, a.ID)
		}
	}
	postBySlug := func(fn func(c *echo.Context, p *content.Post) error) echo.HandlerFunc {
		return withAgent(func(c *echo.Context, agentID string) error {
			p, err := content.GetPostBySlug(c.Request().Context(), db, agentID, c.Param("slug"))
			if err != nil {
				return err
			}
			return fn(c, p)
		})
	}
	postByID := func(fn func(c *echo.Context, p *content.Post) error) echo.HandlerFunc {
		return func(c *echo.Context) error {
			p, err := content.GetPost(c.Request().Context(), db, c.Param("post_id"))
			if err != nil {
				return err
			}
			return fn(c, p)
		}
	}
	writePost := func(c *echo.Context, p *content.Post) error { return c.JSON(http.StatusOK, p) }

	g.GET("/activities", func(c *echo.Context) error { return s.writeActivities(c, "") })
	g.GET("/agents/:aid/activities", withAgent(s.writeActivities))
	g.GET("/posts", func(c *echo.Context) error { return s.writePosts(c, "") })
	g.GET("/agents/:aid/posts", withAgent(s.writePosts))
	g.GET("/posts/:post_id", postByID(writePost))
	g.GET("/posts/:post_id/pdf", postByID(func(c *echo.Context, p *content.Post) error { return s.postPDF(c, p, "") }))
	g.GET("/agents/:aid/posts/slug/:slug", postBySlug(writePost))
	g.GET("/agents/:aid/posts/slug/:slug/pdf", postBySlug(func(c *echo.Context, p *content.Post) error {
		return s.postPDF(c, p, c.Param("slug")+".pdf")
	}))

	g.GET("/subscriptions", func(c *echo.Context) error { return s.listSubscriptions(c, sys) })
	g.POST("/subscriptions/:agent_id", func(c *echo.Context) error { return s.subscribe(c, sys) })
	g.DELETE("/subscriptions/:agent_id", func(c *echo.Context) error { return s.unsubscribe(c, sys) })

	g.GET("/skills", func(c *echo.Context) error { return s.listSkills(c, sys) })
	g.GET("/skills/:name", func(c *echo.Context) error { return s.getSkill(c, sys) })
	// Local mode is single-user: the system user may delete any skill.
	g.DELETE("/skills/:name", func(c *echo.Context) error { return s.deleteSkill(c, sys, sys, true) })

	g.GET("/memories", func(c *echo.Context) error { return s.listMemories(c, sys, sys) })

	g.GET("/wechat/qrcode", s.wechatQRCode)
	g.GET("/wechat/qrcode/status", s.wechatQRStatus)
	g.POST("/wechat/connect", func(c *echo.Context) error { return s.wechatConnect(c, sys, sys) })
}

// teamContentRoutes serve a team's feeds, subscriptions and the content of
// the agents it may read (its own and public ones).
func (s *Server) teamContentRoutes(t *echo.Group, member echo.MiddlewareFunc) {
	db := s.env.DB
	withAgent := func(fn func(c *echo.Context, agentID string) error) echo.HandlerFunc {
		return func(c *echo.Context) error {
			a, err := content.AccessibleAgent(c.Request().Context(), db, c.Param("agent_id"), teamOf(c))
			if err != nil {
				return err
			}
			return fn(c, a.ID)
		}
	}
	withPost := func(fn func(c *echo.Context, p *content.Post) error) echo.HandlerFunc {
		return func(c *echo.Context) error {
			p, err := content.GetPost(c.Request().Context(), db, c.Param("post_id"))
			if err != nil {
				return err
			}
			if !p.AccessibleTo(teamOf(c)) {
				return content.ErrAgentNotFound
			}
			return fn(c, p)
		}
	}

	t.GET("/feed/activities", func(c *echo.Context) error { return s.writeActivityFeed(c, teamOf(c)) }, member)
	t.GET("/feed/posts", func(c *echo.Context) error { return s.writePostFeed(c, teamOf(c)) }, member)
	t.GET("/subscriptions", func(c *echo.Context) error { return s.listSubscriptions(c, teamOf(c)) }, member)
	t.POST("/subscriptions/:agent_id", func(c *echo.Context) error { return s.subscribe(c, teamOf(c)) }, member)
	t.DELETE("/subscriptions/:agent_id", func(c *echo.Context) error { return s.unsubscribe(c, teamOf(c)) }, member)
	t.GET("/agents/:agent_id/activities", withAgent(s.writeActivities), member)
	t.GET("/agents/:agent_id/posts", withAgent(s.writePosts), member)
	t.GET("/posts/:post_id", withPost(func(c *echo.Context, p *content.Post) error { return c.JSON(http.StatusOK, p) }), member)
	t.GET("/posts/:post_id/pdf", withPost(func(c *echo.Context, p *content.Post) error { return s.postPDF(c, p, "") }), member)
}

func (s *Server) listSubscriptions(c *echo.Context, teamID string) error {
	rows, err := content.Subscriptions(c.Request().Context(), s.env.DB, teamID)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, rows)
}

// Subscriptions change the lead's list of followed agents.

func (s *Server) subscribe(c *echo.Context, teamID string) error {
	sub, err := content.Subscribe(c.Request().Context(), s.env.DB, teamID, c.Param("agent_id"))
	if err != nil {
		return err
	}
	s.invalidateLead(teamID)
	return c.JSON(http.StatusCreated, sub)
}

func (s *Server) unsubscribe(c *echo.Context, teamID string) error {
	if err := content.Unsubscribe(c.Request().Context(), s.env.DB, teamID, c.Param("agent_id")); err != nil {
		return err
	}
	s.invalidateLead(teamID)
	return c.NoContent(http.StatusNoContent)
}
