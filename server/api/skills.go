package api

import (
	"net/http"

	"github.com/labstack/echo/v5"

	"github.com/crestalnetwork/intentkit/server/models"
	"github.com/crestalnetwork/intentkit/server/skills"
)

// Team skills are viewed and deleted here; they are written only through
// the team lead's skill manager, which reviews the content first.

func (s *Server) listSkills(c *echo.Context, teamID string) error {
	rows, err := skills.List(c.Request().Context(), s.env.DB, teamID)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, rows)
}

func (s *Server) getSkill(c *echo.Context, teamID string) error {
	sk, err := skills.Get(c.Request().Context(), s.env.DB, teamID, c.Param("name"))
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, sk)
}

// deleteSkill deletes a skill as actor; the skill's author or a team admin
// may, while no active agent uses it.
func (s *Server) deleteSkill(c *echo.Context, teamID, actor string, actorIsAdmin bool) error {
	if err := skills.Delete(c.Request().Context(), s.env.DB, teamID, c.Param("name"), actor, actorIsAdmin); err != nil {
		return err
	}
	// The lead is built with the lead_enabled skills.
	s.invalidateLead(teamID)
	return c.NoContent(http.StatusNoContent)
}

func (s *Server) teamSkillRoutes(t *echo.Group, member echo.MiddlewareFunc) {
	t.GET("/skills", func(c *echo.Context) error { return s.listSkills(c, teamOf(c)) }, member)
	t.GET("/skills/:name", func(c *echo.Context) error { return s.getSkill(c, teamOf(c)) }, member)
	t.DELETE("/skills/:name", func(c *echo.Context) error {
		role, _ := c.Get(ctxRole).(string)
		admin := models.RoleLevel(role) >= models.RoleLevel(models.RoleAdmin)
		return s.deleteSkill(c, teamOf(c), userOf(c), admin)
	}, member)
}

// invalidateLead drops the team's cached lead agent (its roster, skills or
// owner changed).
func (s *Server) invalidateLead(teamID string) {
	if s.lead != nil {
		s.lead.Invalidate(teamID)
	}
}
