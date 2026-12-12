package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/MicahParks/keyfunc/v3"
	"github.com/golang-jwt/jwt/v5"
	"github.com/hack-fan/x/xerr"
	"github.com/labstack/echo/v5"

	"github.com/crestalnetwork/intentkit/server/models"
	"github.com/crestalnetwork/intentkit/server/tool"
)

// authenticator verifies Supabase access tokens.
type authenticator struct {
	env    *tool.Env
	secret []byte
	jwks   keyfunc.Keyfunc
}

func newAuthenticator(env *tool.Env) (*authenticator, error) {
	a := &authenticator{env: env}
	cfg := env.Config.Auth
	if cfg.SupabaseJWTSecret != "" {
		a.secret = []byte(cfg.SupabaseJWTSecret)
		return a, nil
	}
	url := cfg.SupabaseJWKSURL
	if url == "" && cfg.SupabaseURL != "" {
		url = strings.TrimRight(cfg.SupabaseURL, "/") + "/auth/v1/.well-known/jwks.json"
	}
	if url == "" {
		// Only the debug token works; useful for local development.
		return a, nil
	}
	kf, err := keyfunc.NewDefaultCtx(context.Background(), []string{url})
	if err != nil {
		return nil, fmt.Errorf("load JWKS: %w", err)
	}
	a.jwks = kf
	return a, nil
}

var errNotAuthenticated = xerr.New(http.StatusUnauthorized, "BadRequest", "Not authenticated")

// userID verifies the bearer token and returns its subject.
func (a *authenticator) userID(r *http.Request) (string, error) {
	h := r.Header.Get("Authorization")
	scheme, token, ok := strings.Cut(h, " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") || token == "" {
		return "", errNotAuthenticated
	}
	if token == "debug" && a.env.Config.Debug {
		return models.SystemID, nil
	}
	var keyFunc jwt.Keyfunc
	opts := []jwt.ParserOption{jwt.WithAudience("authenticated"), jwt.WithExpirationRequired()}
	switch {
	case a.secret != nil:
		keyFunc = func(*jwt.Token) (any, error) { return a.secret, nil }
		opts = append(opts, jwt.WithValidMethods([]string{"HS256"}))
	case a.jwks != nil:
		keyFunc = a.jwks.Keyfunc
	default:
		return "", xerr.New(http.StatusInternalServerError, "ConfigMissing", "authentication is not configured")
	}
	claims := jwt.RegisteredClaims{}
	_, err := jwt.ParseWithClaims(token, &claims, keyFunc, opts...)
	if errors.Is(err, jwt.ErrTokenExpired) {
		return "", xerr.New(http.StatusUnauthorized, "TokenExpired", "Token has expired")
	}
	if err != nil || claims.Subject == "" {
		return "", xerr.New(http.StatusUnauthorized, "InvalidToken", "Invalid token")
	}
	return claims.Subject, nil
}

// Context keys.
const (
	ctxUser = "user_id"
	ctxTeam = "team_id"
	ctxRole = "role"
)

func userOf(c *echo.Context) string {
	v, _ := c.Get(ctxUser).(string)
	return v
}

func teamOf(c *echo.Context) string {
	v, _ := c.Get(ctxTeam).(string)
	return v
}

// requireUser authenticates the request (team mode) or acts as the system
// user (local mode).
func (s *Server) requireUser(next echo.HandlerFunc) echo.HandlerFunc {
	return func(c *echo.Context) error {
		if s.auth == nil {
			c.Set(ctxUser, models.SystemID)
			return next(c)
		}
		uid, err := s.auth.userID(c.Request())
		if err != nil {
			return err
		}
		c.Set(ctxUser, uid)
		return next(c)
	}
}

// optionalUser sets the user when a valid token is present.
func (s *Server) optionalUser(next echo.HandlerFunc) echo.HandlerFunc {
	return func(c *echo.Context) error {
		if s.auth == nil {
			c.Set(ctxUser, models.SystemID)
			return next(c)
		}
		if uid, err := s.auth.userID(c.Request()); err == nil {
			c.Set(ctxUser, uid)
		}
		return next(c)
	}
}

const roleCacheTTL = time.Hour

// requireRole checks the user's role in the team named by the :team_id
// path parameter (cached in Redis).
func (s *Server) requireRole(minRole string) echo.MiddlewareFunc {
	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return s.requireUser(func(c *echo.Context) error {
			team := c.Param("team_id")
			role, err := s.memberRole(c.Request().Context(), team, userOf(c))
			if err != nil {
				return err
			}
			if role == "" {
				return errForbidden("NotTeamMember", "You are not a member of this team")
			}
			if models.RoleLevel(role) < models.RoleLevel(minRole) {
				return errForbidden("NotTeamAdmin", "This action requires the team admin role")
			}
			c.Set(ctxTeam, team)
			c.Set(ctxRole, role)
			return next(c)
		})
	}
}

func roleKey(team, user string) string { return "intentkit:team_role:" + team + ":" + user }

func (s *Server) memberRole(ctx context.Context, team, user string) (string, error) {
	if s.env.Redis != nil {
		if v, err := s.env.Redis.Get(ctx, roleKey(team, user)).Result(); err == nil {
			return v, nil
		}
	}
	role, err := models.MemberRole(ctx, s.env.DB, team, user)
	if err != nil {
		return "", err
	}
	if role != "" && s.env.Redis != nil {
		_ = s.env.Redis.Set(ctx, roleKey(team, user), role, roleCacheTTL).Err()
	}
	return role, nil
}

// invalidateRole drops a cached role after membership changes.
func (s *Server) invalidateRole(ctx context.Context, team, user string) {
	if s.env.Redis != nil {
		_ = s.env.Redis.Del(ctx, roleKey(team, user)).Err()
	}
}
