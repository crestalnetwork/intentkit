package api

import (
	"net/http"

	"github.com/labstack/echo/v5"
	"go.uber.org/zap"

	"github.com/crestalnetwork/intentkit/server/teams"
	"github.com/crestalnetwork/intentkit/server/users"
)

// userRoutes serve the signed-in user's profile, teams and linked
// identities (team API).
func (s *Server) userRoutes(e *echo.Echo) {
	svc := users.New(s.env)
	u := e.Group("/user", s.requireUser)

	// The profile is synced from Supabase on a cache miss.
	u.GET("", func(c *echo.Context) error {
		b, err := svc.Profile(c.Request().Context(), userOf(c))
		if err != nil {
			return err
		}
		return c.JSONBlob(http.StatusOK, b)
	})
	u.GET("/teams", func(c *echo.Context) error {
		rows, err := teams.TeamsOf(c.Request().Context(), s.env.DB, userOf(c))
		if err != nil {
			return err
		}
		return c.JSON(http.StatusOK, rows)
	})
	u.GET("/linked-accounts", func(c *echo.Context) error {
		return c.JSON(http.StatusOK, users.LinkedProviders(svc.Identities(c.Request().Context(), userOf(c))))
	})
	u.PATCH("/profile", func(c *echo.Context) error {
		var req struct {
			Name   *string `json:"name"`
			Avatar *string `json:"avatar"`
		}
		if err := bind(c, &req); err != nil {
			return err
		}
		fields := map[string]any{}
		if req.Name != nil {
			if err := checkName("name", *req.Name); err != nil {
				return err
			}
			fields["name"] = *req.Name
		}
		if req.Avatar != nil {
			// An empty string clears the avatar.
			if *req.Avatar == "" {
				fields["avatar"] = nil
			} else {
				fields["avatar"] = *req.Avatar
			}
		}
		if len(fields) == 0 {
			return errBadRequest("NoFieldsToUpdate", "No fields to update")
		}
		ctx := c.Request().Context()
		user, err := users.Patch(ctx, s.env.DB, userOf(c), fields)
		if err != nil {
			return err
		}
		// Write through: the next profile read needs no Supabase sync.
		b, err := svc.Cache(ctx, user)
		if err != nil {
			return err
		}
		return c.JSONBlob(http.StatusOK, b)
	})
	u.POST("/upload-avatar", func(c *echo.Context) error { return s.uploadPicture(c, "avatars/user/") })
	// Called after the user links an identity: re-sync, and a newly linked
	// Google account moves the user's first team from no plan to free.
	u.POST("/post-link-sync", func(c *echo.Context) error {
		ctx := c.Request().Context()
		uid := userOf(c)
		user, err := svc.Sync(ctx, uid)
		if err != nil {
			return err
		}
		if _, ok := user.LinkedAccounts.Data["google"]; ok {
			if upgraded, err := teams.UpgradeFirstTeam(ctx, s.env.DB, uid); err != nil {
				return err
			} else if upgraded {
				s.log.Info("upgraded first team to the free plan after Google link", zap.String("user", uid))
			}
		}
		b, err := svc.Cache(ctx, user)
		if err != nil {
			return err
		}
		return c.JSONBlob(http.StatusOK, b)
	})
}
