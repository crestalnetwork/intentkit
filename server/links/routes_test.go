package links

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/hack-fan/x/xerr"
	"github.com/labstack/echo/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// newEcho mounts the team routes with stand-in auth: the user comes from
// X-User, membership is checked like the API's middleware.
func newEcho(t *testing.T, s *Service, local bool) *echo.Echo {
	t.Helper()
	e := echo.New()
	e.HTTPErrorHandler = func(c *echo.Context, err error) {
		if x, ok := xerr.As(err); ok {
			_ = c.JSON(x.StatusCode(), map[string]string{"error": x.Key, "msg": x.Message})
			return
		}
		_ = c.JSON(http.StatusInternalServerError, map[string]string{"error": "ServerError"})
	}
	if local {
		RegisterLocal(e.Group(""), s.env)
		return e
	}
	user := func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c *echo.Context) error {
			c.Set("user_id", c.Request().Header.Get("X-User"))
			return next(c)
		}
	}
	member := func(next echo.HandlerFunc) echo.HandlerFunc {
		return user(func(c *echo.Context) error {
			if c.Param("team_id") != team || c.Request().Header.Get("X-User") == "stranger" {
				return xerr.New(http.StatusForbidden, "NotTeamMember", "not a member")
			}
			return next(c)
		})
	}
	RegisterTeam(e.Group(""), s.env, user, member, func(c *echo.Context) (string, string) {
		v, _ := c.Get("user_id").(string)
		return v, c.Param("team_id")
	})
	return e
}

func do(t *testing.T, e *echo.Echo, method, path, user, body string) (int, map[string]any) {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-User", user)
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	var out map[string]any
	if rec.Body.Len() > 0 {
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &out), rec.Body.String())
	}
	return rec.Code, out
}

func TestTeamRoutes(t *testing.T) {
	s, st, _ := setup(t, true)
	e := newEcho(t, s, false)

	code, out := do(t, e, http.MethodPost, "/teams/t1/lead/links/github/connect", member, "")
	assert.Equal(t, http.StatusForbidden, code)
	assert.Equal(t, "LinkForbidden", out["error"])
	code, out = do(t, e, http.MethodPost, "/teams/t1/lead/links/myspace/connect", member, "")
	assert.Equal(t, http.StatusBadRequest, code)
	assert.Equal(t, "InvalidLinkApp", out["error"])
	code, out = do(t, e, http.MethodPost, "/teams/t1/lead/links/twitter/connect", admin, "")
	assert.Equal(t, http.StatusBadGateway, code, "no OAuth2 config")
	assert.Equal(t, "LinkInitiationFailed", out["error"])

	code, out = do(t, e, http.MethodPost, "/teams/t1/lead/links/gmail/connect", member, "")
	require.Equal(t, http.StatusOK, code)
	acc := accountOf(out["url"].(string))
	st.set(acc, map[string]any{"status": "ACTIVE"})

	code, out = do(t, e, http.MethodPost, "/lead/links/complete", member, `{}`)
	assert.Equal(t, http.StatusUnprocessableEntity, code)
	assert.Equal(t, "ValidationError", out["error"])
	code, out = do(t, e, http.MethodPost, "/lead/links/complete", other, `{"connected_account_id":"`+acc+`"}`)
	assert.Equal(t, http.StatusBadRequest, code)
	assert.Equal(t, "InvalidLink", out["error"])
	code, out = do(t, e, http.MethodPost, "/lead/links/complete", member, `{"connected_account_id":"`+acc+`"}`)
	require.Equal(t, http.StatusOK, code)
	assert.Equal(t, map[string]any{"team_id": team, "app": "gmail"}, out)

	code, out = do(t, e, http.MethodGet, "/teams/t1/lead/links", member, "")
	require.Equal(t, http.StatusOK, code)
	assert.Equal(t, true, out["enabled"])
	gmail := out["apps"].([]any)[0].(map[string]any)
	links := gmail["links"].([]any)
	require.Len(t, links, 1)
	link := links[0].(map[string]any)
	assert.Equal(t, "active", link["status"])
	assert.Equal(t, member, link["user_id"])
	id := link["id"].(string)

	code, _ = do(t, e, http.MethodGet, "/teams/t1/lead/links", "stranger", "")
	assert.Equal(t, http.StatusForbidden, code)
	code, out = do(t, e, http.MethodDelete, "/teams/t1/lead/links/"+id, other, "")
	assert.Equal(t, http.StatusForbidden, code)
	assert.Equal(t, "LinkForbidden", out["error"])
	code, _ = do(t, e, http.MethodDelete, "/teams/t1/lead/links/"+id, member, "")
	assert.Equal(t, http.StatusNoContent, code)
	code, out = do(t, e, http.MethodDelete, "/teams/t1/lead/links/"+id, member, "")
	assert.Equal(t, http.StatusNotFound, code)
	assert.Equal(t, "LinkNotFound", out["error"])
}

func TestLocalRoutes(t *testing.T) {
	s, _, _ := setup(t, false)
	e := newEcho(t, s, true)
	code, out := do(t, e, http.MethodGet, "/lead/links", "", "")
	require.Equal(t, http.StatusOK, code)
	assert.Equal(t, false, out["enabled"])
	assert.Len(t, out["apps"], len(apps))
	code, out = do(t, e, http.MethodPost, "/lead/links/gmail/connect", "", "")
	assert.Equal(t, http.StatusBadRequest, code)
	assert.Equal(t, "ComposioNotConfigured", out["error"])
	code, out = do(t, e, http.MethodPost, "/lead/links/complete", "", `{"connected_account_id":"ca_x"}`)
	assert.Equal(t, http.StatusBadRequest, code)
	assert.Equal(t, "InvalidLink", out["error"])
}
