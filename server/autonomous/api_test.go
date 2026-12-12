package autonomous

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"charm.land/fantasy"
	"github.com/hack-fan/x/xerr"
	"github.com/labstack/echo/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/crestalnetwork/intentkit/server/internal/fakellm"
	"github.com/crestalnetwork/intentkit/server/models"
)

// testServer mounts both route sets like the api package does.
func testServer(t *testing.T, f *fixture, r *Runner) *echo.Echo {
	t.Helper()
	e := echo.New()
	e.HTTPErrorHandler = func(c *echo.Context, err error) {
		status, body := http.StatusInternalServerError, map[string]string{"error": "ServerError", "msg": err.Error()}
		if xe, ok := xerr.As(err); ok {
			status, body = xe.StatusCode(), map[string]string{"error": xe.Key, "msg": xe.Message}
		}
		_ = c.JSON(status, body)
	}
	RegisterLocal(e.Group(""), r)
	member := func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c *echo.Context) error {
			if c.Param("team_id") != "t1" {
				return xerr.New(http.StatusForbidden, "NotTeamMember", "You are not a member of this team")
			}
			return next(c)
		}
	}
	RegisterTeam(e.Group("/teams/:team_id"), r, member, func(*echo.Context) (string, string) { return "u1", "t1" })
	return e
}

func do(e *echo.Echo, method, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	return rec
}

func decodeBody[T any](t *testing.T, rec *httptest.ResponseRecorder) T {
	t.Helper()
	var v T
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &v), rec.Body.String())
	return v
}

func TestTeamAPI(t *testing.T) {
	f := newFixture(t)
	fm := &fakellm.Model{Script: func(int, fantasy.Call) []fantasy.StreamPart { return fakellm.TextParts("ok") }}
	r := NewRunner(f.env, f.withEngine(t, fm))
	e := testServer(t, f, r)

	rec := do(e, http.MethodPost, "/teams/t1/autonomous",
		`{"name":"Digest","cron":"0 9 * * *","prompt":"p","target_agent_id":"a1","enabled":true}`)
	require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
	created := decodeBody[map[string]any](t, rec)
	id := created["id"].(string)
	assert.Equal(t, models.AutonomousChatPrefix+id, created["chat_id"])
	assert.Equal(t, "u1", created["created_by"])
	assert.Equal(t, "waiting", created["status"])
	assert.NotNil(t, created["next_run_time"])
	assert.Equal(t, map[string]any{"id": "a1", "name": "Agent a1", "picture": nil, "slug": nil}, created["target_agent"])
	for _, k := range []string{"team_id", "description", "created_at", "updated_at", "enabled", "prompt", "cron"} {
		assert.Contains(t, created, k)
	}

	rec = do(e, http.MethodPost, "/teams/t1/autonomous", `{"cron":"* * * * *","prompt":"p"}`)
	assert.Equal(t, http.StatusBadRequest, rec.Code)
	assert.Equal(t, "InvalidAutonomousInterval", decodeBody[map[string]string](t, rec)["error"])
	rec = do(e, http.MethodPost, "/teams/t1/autonomous", `{"cron":"0 9 * * *","prompt":"p","enabled":"yes"}`)
	assert.Equal(t, http.StatusUnprocessableEntity, rec.Code)
	rec = do(e, http.MethodGet, "/teams/t2/autonomous", "")
	assert.Equal(t, http.StatusForbidden, rec.Code)

	rec = do(e, http.MethodGet, "/teams/t1/autonomous", "")
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Len(t, decodeBody[[]map[string]any](t, rec), 1)

	// PATCH: an explicit null un-pins the target agent.
	rec = do(e, http.MethodPatch, "/teams/t1/autonomous/"+id, `{"target_agent_id":null,"description":"d"}`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	patched := decodeBody[map[string]any](t, rec)
	assert.Nil(t, patched["target_agent_id"])
	assert.Nil(t, patched["target_agent"])
	assert.Equal(t, "d", patched["description"])
	assert.Equal(t, "Digest", patched["name"])

	rec = do(e, http.MethodGet, "/teams/t1/autonomous/missing", "")
	assert.Equal(t, http.StatusNotFound, rec.Code)
	assert.Equal(t, "TaskNotFound", decodeBody[map[string]string](t, rec)["error"])

	// Manual run of the (now lead-orchestrated) task, then its log.
	r.Lead = fakeLead{}
	rec = do(e, http.MethodPost, "/teams/t1/autonomous/"+id+"/execute", "")
	require.Equal(t, http.StatusAccepted, rec.Code, rec.Body.String())
	assert.Empty(t, rec.Body.String())
	r.Wait()
	rec = do(e, http.MethodGet, "/teams/t1/autonomous/"+id+"/executions?limit=1", "")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	page := decodeBody[ExecutionPage](t, rec)
	require.Len(t, page.Data, 1)
	assert.False(t, page.HasMore)
	assert.Nil(t, page.NextCursor)
	ex := page.Data[0]
	assert.Equal(t, models.ExecutionSuccess, ex.Status)
	assert.Equal(t, "u1", *ex.TriggeredBy)
	rec = do(e, http.MethodGet, "/teams/t1/autonomous/"+id+"/executions/"+ex.ID+"/messages", "")
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Len(t, decodeBody[[]models.ChatMessage](t, rec), 2)
	rec = do(e, http.MethodGet, "/teams/t1/autonomous/"+id+"/executions?limit=0", "")
	assert.Equal(t, http.StatusUnprocessableEntity, rec.Code)

	// A second run while one is in progress is refused.
	require.NoError(t, f.db.Create(newExecution(&models.AutonomousTask{ID: id, TeamID: "t1"}, models.ExecutionTriggerManual, nil)).Error)
	rec = do(e, http.MethodPost, "/teams/t1/autonomous/"+id+"/execute", "")
	assert.Equal(t, http.StatusConflict, rec.Code)
	assert.Equal(t, "AutonomousTaskRunning", decodeBody[map[string]string](t, rec)["error"])

	rec = do(e, http.MethodDelete, "/teams/t1/autonomous/"+id, "")
	assert.Equal(t, http.StatusNoContent, rec.Code)
	rec = do(e, http.MethodDelete, "/teams/t1/autonomous/"+id, "")
	assert.Equal(t, http.StatusNotFound, rec.Code)
}

func TestLocalAPI(t *testing.T) {
	f := newFixture(t)
	e := testServer(t, f, NewRunner(f.env, nil))
	rec := do(e, http.MethodPost, "/autonomous", `{"cron":"0 9 * * *","prompt":"p","target_agent_id":null}`)
	require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
	created := decodeBody[map[string]any](t, rec)
	assert.Equal(t, models.SystemID, created["team_id"])
	assert.Equal(t, models.SystemID, created["created_by"])
	assert.Nil(t, created["target_agent_id"])

	// Agents of other teams cannot be targeted.
	rec = do(e, http.MethodPost, "/autonomous", `{"cron":"0 9 * * *","prompt":"p","target_agent_id":"a1"}`)
	assert.Equal(t, http.StatusBadRequest, rec.Code)

	rec = do(e, http.MethodGet, "/autonomous", "")
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Len(t, decodeBody[[]map[string]any](t, rec), 1)
	rec = do(e, http.MethodGet, "/teams/t1/autonomous", "")
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Empty(t, decodeBody[[]map[string]any](t, rec), "team routes see their own team only")
}
