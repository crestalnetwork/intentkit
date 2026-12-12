package api

import (
	"net/http"

	"github.com/labstack/echo/v5"
	"go.uber.org/zap"

	"github.com/crestalnetwork/intentkit/server/content"
	"github.com/crestalnetwork/intentkit/server/models"
)

var errShareNotFound = errNotFound("NotFound", "Share link not found or expired")

// publicRoutes serve the unauthenticated /public API (both modes): public
// agents, the public feed and share links.
func (s *Server) publicRoutes(e *echo.Echo) {
	db := s.env.DB
	g := e.Group("/public")

	g.GET("/agents", func(c *echo.Context) error {
		var agents []models.Agent
		if err := db.WithContext(c.Request().Context()).
			Where("visibility >= ? AND archived_at IS NULL", models.VisibilityPublic).
			Order("created_at DESC").Find(&agents).Error; err != nil {
			return err
		}
		return s.writeAgents(c, agents)
	})
	g.GET("/timeline", func(c *echo.Context) error { return s.writeActivityFeed(c, models.PublicTeamID) })
	g.GET("/posts", func(c *echo.Context) error { return s.writePostFeed(c, models.PublicTeamID) })
	// A post is public while its agent is published and not archived.
	g.GET("/posts/:post_id", func(c *echo.Context) error {
		p, err := content.GetPost(c.Request().Context(), db, c.Param("post_id"))
		if err != nil {
			return err
		}
		if !p.Public() {
			return content.ErrPostNotFound
		}
		return c.JSON(http.StatusOK, p)
	})
	g.GET("/share-links/:id", func(c *echo.Context) error {
		ctx := c.Request().Context()
		id := c.Param("id")
		view, err := content.SharedView(ctx, db, id)
		if err != nil {
			return err
		}
		if view == nil {
			return errShareNotFound
		}
		if err := content.CountShareView(ctx, db, id); err != nil {
			s.log.Warn("count share link view", zap.Error(err))
		}
		return c.JSON(http.StatusOK, view)
	})
	// Only post shares have a PDF.
	g.GET("/share-links/:id/pdf", func(c *echo.Context) error {
		ctx := c.Request().Context()
		link, err := content.GetShareLink(ctx, db, c.Param("id"))
		if err != nil {
			return err
		}
		if link == nil || link.TargetType != models.ShareTargetPost {
			return errShareNotFound
		}
		p, err := content.GetPost(ctx, db, link.TargetID)
		if err != nil {
			return err
		}
		return s.postPDF(c, p, "")
	})
}
