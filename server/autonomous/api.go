package autonomous

import (
	"context"
	"net/http"
	"strconv"

	"github.com/labstack/echo/v5"
	"gorm.io/gorm"

	"github.com/crestalnetwork/intentkit/server/models"
)

// Identity returns the authenticated user and the team of a team-API
// request (set by the role middleware).
type Identity func(c *echo.Context) (userID, teamID string)

// RegisterLocal mounts the local (single-user) API on g. Everything
// belongs to the built-in "system" user and team:
//
//	GET    /autonomous
//	POST   /autonomous
//	GET    /autonomous/:task_id
//	PATCH  /autonomous/:task_id
//	DELETE /autonomous/:task_id
//	POST   /autonomous/:task_id/execute
//	GET    /autonomous/:task_id/executions
//	GET    /autonomous/:task_id/executions/:execution_id/messages
func RegisterLocal(g *echo.Group, r *Runner) {
	h := handlers{r: r, who: func(*echo.Context) (string, string) { return models.SystemID, models.SystemID }}
	h.mount(g)
}

// RegisterTeam mounts the same routes on g, the "/teams/:team_id" group,
// for team members.
func RegisterTeam(g *echo.Group, r *Runner, member echo.MiddlewareFunc, who Identity) {
	h := handlers{r: r, who: who}
	h.mount(g, member)
}

type handlers struct {
	r   *Runner
	who Identity
}

func (h handlers) team(c *echo.Context) string {
	_, team := h.who(c)
	return team
}

func (h handlers) user(c *echo.Context) string {
	user, _ := h.who(c)
	return user
}

func (h handlers) mount(g *echo.Group, m ...echo.MiddlewareFunc) {
	g.GET("/autonomous", h.list, m...)
	g.POST("/autonomous", h.add, m...)
	g.GET("/autonomous/:task_id", h.get, m...)
	g.PATCH("/autonomous/:task_id", h.update, m...)
	g.DELETE("/autonomous/:task_id", h.remove, m...)
	g.POST("/autonomous/:task_id/execute", h.execute, m...)
	g.GET("/autonomous/:task_id/executions", h.executions, m...)
	g.GET("/autonomous/:task_id/executions/:execution_id/messages", h.messages, m...)
}

func (h handlers) db() *gorm.DB { return h.r.env.DB }

// bind decodes the JSON body into v, mapping failures to 422.
func bind(c *echo.Context, v any) error {
	if err := c.Bind(v); err != nil {
		return invalid(err.Error())
	}
	return nil
}

// AgentInfo is the display info of a task's target agent.
type AgentInfo struct {
	ID      string  `json:"id"`
	Name    *string `json:"name"`
	Picture *string `json:"picture"`
	Slug    *string `json:"slug"`
}

// TaskView is a task as the API returns it.
type TaskView struct {
	models.AutonomousTask
	ChatID      string     `json:"chat_id"`
	TargetAgent *AgentInfo `json:"target_agent"`
}

// Views renders tasks with their chat id and target agent info (one query).
func Views(ctx context.Context, db *gorm.DB, tasks []models.AutonomousTask) ([]TaskView, error) {
	out := make([]TaskView, len(tasks))
	var ids []string
	for i := range tasks {
		out[i] = TaskView{AutonomousTask: tasks[i], ChatID: tasks[i].ChatID()}
		if id := tasks[i].TargetAgentID; id != nil {
			ids = append(ids, *id)
		}
	}
	if len(ids) == 0 {
		return out, nil
	}
	var infos []AgentInfo
	if err := db.WithContext(ctx).Model(&models.Agent{}).Select("id", "name", "picture", "slug").
		Where("id IN ?", ids).Find(&infos).Error; err != nil {
		return nil, err
	}
	byID := make(map[string]*AgentInfo, len(infos))
	for i := range infos {
		byID[infos[i].ID] = &infos[i]
	}
	for i := range out {
		if id := out[i].TargetAgentID; id != nil {
			out[i].TargetAgent = byID[*id]
		}
	}
	return out, nil
}

func (h handlers) writeTask(c *echo.Context, status int, t *models.AutonomousTask) error {
	views, err := Views(c.Request().Context(), h.db(), []models.AutonomousTask{*t})
	if err != nil {
		return err
	}
	return c.JSON(status, views[0])
}

func (h handlers) list(c *echo.Context) error {
	ctx := c.Request().Context()
	tasks, err := List(ctx, h.db(), h.team(c))
	if err != nil {
		return err
	}
	views, err := Views(ctx, h.db(), tasks)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, views)
}

func (h handlers) get(c *echo.Context) error {
	t, err := Get(c.Request().Context(), h.db(), h.team(c), c.Param("task_id"))
	if err != nil {
		return err
	}
	return h.writeTask(c, http.StatusOK, t)
}

func (h handlers) add(c *echo.Context) error {
	var in TaskInput
	if err := bind(c, &in); err != nil {
		return err
	}
	t, err := Add(c.Request().Context(), h.r.env, h.team(c), h.user(c), in)
	if err != nil {
		return err
	}
	return h.writeTask(c, http.StatusCreated, t)
}

func (h handlers) update(c *echo.Context) error {
	var in TaskPatch
	if err := bind(c, &in); err != nil {
		return err
	}
	t, err := Update(c.Request().Context(), h.r.env, h.team(c), c.Param("task_id"), in)
	if err != nil {
		return err
	}
	return h.writeTask(c, http.StatusOK, t)
}

func (h handlers) remove(c *echo.Context) error {
	if err := Delete(c.Request().Context(), h.r.env, h.team(c), c.Param("task_id")); err != nil {
		return err
	}
	return c.NoContent(http.StatusNoContent)
}

// execute triggers one manual run (also of a disabled task); 409 while a
// run is in progress. Poll the executions to follow it.
func (h handlers) execute(c *echo.Context) error {
	if _, err := h.r.RunNow(c.Request().Context(), h.team(c), c.Param("task_id"), h.user(c)); err != nil {
		return err
	}
	return c.NoContent(http.StatusAccepted)
}

func (h handlers) executions(c *echo.Context) error {
	limit := 20
	if raw := c.QueryParam("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > 100 {
			return invalid("Field 'query -> limit' must be between 1 and 100")
		}
		limit = n
	}
	page, err := ListExecutions(c.Request().Context(), h.db(), h.team(c), c.Param("task_id"), c.QueryParam("cursor"), limit)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, page)
}

func (h handlers) messages(c *echo.Context) error {
	msgs, err := ExecutionMessages(c.Request().Context(), h.db(), h.team(c), c.Param("task_id"), c.Param("execution_id"))
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, msgs)
}
