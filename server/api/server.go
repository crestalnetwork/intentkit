// Package api serves the HTTP API.
//
// Local routes use the built-in system identity. Team routes authenticate
// with Supabase JWTs. Both modes share the metadata and public routes.
//
// Errors use {"error": key, "msg": message}. Streaming endpoints send one
// complete chat message per server-sent event.
package api

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/hack-fan/x/xerr"
	"github.com/labstack/echo/v5"
	"github.com/labstack/echo/v5/middleware"
	"go.uber.org/zap"
	"gorm.io/gorm"

	"github.com/crestalnetwork/intentkit/server/autonomous"
	"github.com/crestalnetwork/intentkit/server/engine"
	"github.com/crestalnetwork/intentkit/server/models"
	"github.com/crestalnetwork/intentkit/server/tool"
	"github.com/crestalnetwork/intentkit/server/tracing"
)

// Mode selects the route set.
type Mode string

// Modes.
const (
	ModeLocal Mode = "local"
	ModeTeam  Mode = "team"
)

// Server holds the API dependencies.
type Server struct {
	env    *tool.Env
	engine *engine.Engine
	log    *zap.Logger
	auth   *authenticator
	lead   LeadProvider
	// autonomous runs scheduled tasks on demand (nil disables the routes).
	autonomous *autonomous.Runner
}

// LeadProvider builds the team lead agent (implemented by the lead package).
type LeadProvider interface {
	// LeadRequest prepares a run on the team lead for a user.
	LeadRequest(ctx context.Context, teamID, userID string, req engine.Request) (engine.Request, error)
	// LeadAgent returns the lead's agent record for display.
	LeadAgent(ctx context.Context, teamID string) (*models.Agent, error)
	// Invalidate drops the team's cached lead after its inputs change.
	Invalidate(teamID string)
	// InstallURL is the consent page that installs a channel's app.
	InstallURL(teamID, channelType, userID string) (string, error)
	// CompleteOAuth finishes a Slack/Lark install for the signed-in admin.
	CompleteOAuth(ctx context.Context, userID, code, state string) (teamID, channelType string, err error)
}

// Options configure the server.
type Options struct {
	Env    *tool.Env
	Engine *engine.Engine
	Mode   Mode
	Lead   LeadProvider
	// Autonomous serves the scheduled task routes.
	Autonomous *autonomous.Runner
	// Webhooks are public platform callbacks (channel bots), by path.
	Webhooks map[string]http.HandlerFunc
}

// New builds the HTTP handler.
func New(o Options) (*echo.Echo, error) {
	s := &Server{env: o.Env, engine: o.Engine, log: o.Env.Log.Named("api"), lead: o.Lead, autonomous: o.Autonomous}
	if o.Mode == ModeTeam {
		a, err := newAuthenticator(o.Env)
		if err != nil {
			return nil, err
		}
		s.auth = a
	}
	e := echo.New()
	e.HTTPErrorHandler = s.handleError
	// Recover inside the request span so a panic is recorded as a 500.
	e.Use(s.requestLog, middleware.Recover())
	e.Use(middleware.CORSWithConfig(middleware.CORSConfig{
		AllowOrigins: []string{"*"},
		AllowMethods: []string{http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete, http.MethodOptions},
		AllowHeaders: []string{"*"},
	}))

	s.commonRoutes(e)
	for path, h := range o.Webhooks {
		e.POST(path, echo.WrapHandler(h))
	}
	switch o.Mode {
	case ModeTeam:
		s.teamRoutes(e)
	default:
		s.localRoutes(e)
	}
	return e, nil
}

// Errors.

// apiError renders as {"error": Key, "msg": Message}.
type apiError struct {
	Error string `json:"error"`
	Msg   string `json:"msg"`
}

func errBadRequest(key, msg string) error { return xerr.New(http.StatusBadRequest, key, msg) }
func errNotFound(key, msg string) error   { return xerr.New(http.StatusNotFound, key, msg) }
func errForbidden(key, msg string) error  { return xerr.New(http.StatusForbidden, key, msg) }

func (s *Server) handleError(c *echo.Context, err error) {
	if r, uErr := echo.UnwrapResponse(c.Response()); uErr == nil && r.Committed {
		return
	}
	status, body := http.StatusInternalServerError, apiError{Error: "ServerError", Msg: "Internal Server Error"}
	if e, ok := xerr.As(err); ok {
		status, body = e.StatusCode(), apiError{Error: e.Key, Msg: e.Message}
	} else if errors.Is(err, models.ErrNotFound) || errors.Is(err, gorm.ErrRecordNotFound) {
		status, body = http.StatusNotFound, apiError{Error: "NotFound", Msg: "Not Found"}
	} else if code := echo.StatusCode(err); code != 0 {
		status = code
		msg := http.StatusText(code)
		var he *echo.HTTPError
		if errors.As(err, &he) {
			msg = cmp.Or(he.Message, msg)
		}
		key := "BadRequest"
		if code >= 500 {
			key, msg = "ServerError", "Internal Server Error"
		}
		body = apiError{Error: key, Msg: msg}
	}
	if status >= 500 {
		tracing.Context(s.log, c.Request().Context()).Error("request failed",
			zap.String("route", c.Path()), zap.Int("status", status), zap.Error(err))
	}
	if c.Request().Method == http.MethodHead {
		_ = c.NoContent(status)
		return
	}
	_ = c.JSON(status, body)
}

func (s *Server) requestLog(next echo.HandlerFunc) echo.HandlerFunc {
	return func(c *echo.Context) error {
		path := c.Path()
		if path == "/health" || path == "/ready" || path == "" {
			return next(c)
		}
		start := time.Now()
		method := c.Request().Method
		switch method {
		case http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete,
			http.MethodHead, http.MethodOptions, http.MethodConnect, http.MethodTrace:
		default:
			method = "_OTHER"
		}
		ctx, end := tracing.StartHTTP(c.Request().Context(), method, path)
		c.SetRequest(c.Request().WithContext(ctx))
		err := next(c)
		if err != nil {
			// Echo normally handles errors after middleware unwinds. Render
			// the error here to capture the final status and correlate its log.
			c.Echo().HTTPErrorHandler(c, err)
		}
		status := http.StatusOK
		if res, unwrapErr := echo.UnwrapResponse(c.Response()); unwrapErr == nil && res.Committed {
			status = res.Status
		}
		end(status)
		d := time.Since(start)
		if err != nil || d > 5*time.Second && !strings.HasSuffix(path, "/messages") {
			tracing.Context(s.log, ctx).Info("request", zap.String("method", method), zap.String("route", path),
				zap.Int("status", status), zap.Duration("elapsed", d), zap.Error(err))
		}
		return nil
	}
}

// bind decodes the JSON body into v, mapping decode failures to 422.
func bind(c *echo.Context, v any) error {
	if err := c.Bind(v); err != nil {
		return xerr.New(http.StatusUnprocessableEntity, "ValidationError", err.Error())
	}
	return nil
}

func validation(msg string) error {
	return xerr.New(http.StatusUnprocessableEntity, "ValidationError", msg)
}
