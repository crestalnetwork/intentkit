package api

import (
	"bytes"
	"context"
	"crypto/md5" //nolint:gosec // ETag, not security
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"

	"github.com/hack-fan/x/xerr"
	"github.com/labstack/echo/v5"

	"github.com/crestalnetwork/intentkit/server/agents"
	"github.com/crestalnetwork/intentkit/server/models"
	"github.com/crestalnetwork/intentkit/server/tool"
)

// privateAgentFields are never shown outside the agent's editor.
var privateAgentFields = []string{
	"system_prompt", "telegram_entrypoint_prompt", "telegram_config",
	"discord_config", "xmtp_entrypoint_prompt", "wechat_entrypoint_prompt",
}

// agentView renders an agent for API responses. Private fields are removed
// unless full is set (editor, lead info). Legacy clients read "tools": it
// lists the tools selected for the agent.
func (s *Server) agentView(ctx context.Context, a *models.Agent, full bool) (map[string]any, error) {
	var data *models.AgentData
	if !full {
		var err error
		if data, err = models.GetAgentData(ctx, s.env.DB, a.ID); err != nil {
			return nil, err
		}
	}
	return s.renderAgent(a, full, data)
}

// renderAgent builds the agent JSON; data (may be nil) supplies the
// linked Telegram bot of the public view.
func (s *Server) renderAgent(a *models.Agent, full bool, data *models.AgentData) (map[string]any, error) {
	b, err := json.Marshal(a)
	if err != nil {
		return nil, err
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, err
	}
	m["model"] = s.env.LLM.Catalog().Resolve(a.Model)
	var tools []string
	for _, name := range a.Toolsets.Data {
		if ts, ok := tool.Get(name); ok {
			for _, t := range ts.Selected(a) {
				tools = append(tools, t.Name)
			}
		}
	}
	m["tools"] = tools
	// The token itself never renders (models.SecretConfig).
	tok, _ := a.TelegramConfig.Data["token"].(string)
	m["has_telegram_self_key"] = tok != ""
	if !full {
		for _, k := range privateAgentFields {
			delete(m, k)
		}
		m["linked_telegram_username"] = nil
		m["linked_telegram_name"] = nil
		if data != nil {
			m["linked_telegram_username"] = data.TelegramUsername
			m["linked_telegram_name"] = data.TelegramName
		}
		accept := false
		if info, err := s.env.LLM.Catalog().Get(a.Model); err == nil {
			accept = info.SupportsImage
		}
		m["accept_image_input"] = accept
	}
	return m, nil
}

func (s *Server) writeAgent(c *echo.Context, status int, a *models.Agent) error {
	v, err := s.agentView(c.Request().Context(), a, false)
	if err != nil {
		return err
	}
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	sum := md5.Sum(b) //nolint:gosec // ETag
	c.Response().Header().Set("ETag", `"`+hex.EncodeToString(sum[:])+`"`)
	return c.JSONBlob(status, b)
}

func (s *Server) writeAgents(c *echo.Context, agents []models.Agent) error {
	ids := make([]string, len(agents))
	for i := range agents {
		ids[i] = agents[i].ID
	}
	// One query for every agent's data instead of one per agent.
	var rows []models.AgentData
	if len(ids) > 0 {
		if err := s.env.DB.WithContext(c.Request().Context()).Where("id IN ?", ids).Find(&rows).Error; err != nil {
			return err
		}
	}
	byID := make(map[string]*models.AgentData, len(rows))
	for i := range rows {
		byID[rows[i].ID] = &rows[i]
	}
	out := make([]map[string]any, 0, len(agents))
	for i := range agents {
		v, err := s.renderAgent(&agents[i], false, byID[agents[i].ID])
		if err != nil {
			return err
		}
		out = append(out, v)
	}
	return c.JSON(http.StatusOK, out)
}

func readFields(c *echo.Context) (agents.Fields, error) {
	const maxBody = 1 << 20
	body, err := io.ReadAll(io.LimitReader(c.Request().Body, maxBody+1))
	if err != nil {
		return nil, err
	}
	if len(body) > maxBody {
		return nil, xerr.New(http.StatusRequestEntityTooLarge, "RequestTooLarge", "Agent configuration exceeds 1 MiB")
	}
	f := agents.Fields{}
	// An empty POST creates an agent with defaults. A replacement must
	// explicitly send an object because omitted fields are reset.
	if c.Request().Method == http.MethodPost && len(bytes.TrimSpace(body)) == 0 {
		return f, nil
	}
	if err := json.Unmarshal(body, &f); err != nil || f == nil {
		return nil, validation("Request body must be a JSON object")
	}
	return f, nil
}

// createAgent inserts a new agent owned by owner in team.
func (s *Server) createAgent(c *echo.Context, owner, team string) error {
	f, err := readFields(c)
	if err != nil {
		return err
	}
	a, err := agents.Create(c.Request().Context(), s.env, owner, team, f)
	if err != nil {
		return err
	}
	return s.writeAgent(c, http.StatusCreated, a)
}

// updateAgent applies a patch (or full override) to an existing agent.
func (s *Server) updateAgent(c *echo.Context, a *models.Agent, override bool) error {
	f, err := readFields(c)
	if err != nil {
		return err
	}
	a, err = agents.Update(c.Request().Context(), s.env, a, f, override)
	if err != nil {
		return err
	}
	return s.writeAgent(c, http.StatusOK, a)
}

func (s *Server) archiveAgent(c *echo.Context, a *models.Agent) error {
	if err := agents.Archive(c.Request().Context(), s.env, a); err != nil {
		return err
	}
	return c.NoContent(http.StatusNoContent)
}

func (s *Server) reactivateAgent(c *echo.Context, a *models.Agent) error {
	if err := agents.Reactivate(c.Request().Context(), s.env, a); err != nil {
		return err
	}
	return c.NoContent(http.StatusNoContent)
}

func (s *Server) publishAgent(c *echo.Context, a *models.Agent) error {
	var info agents.PublicInfo
	if err := bind(c, &info); err != nil {
		return err
	}
	a, err := agents.Publish(c.Request().Context(), s.env, a, info)
	if err != nil {
		return err
	}
	return s.writeAgent(c, http.StatusOK, a)
}

func (s *Server) unpublishAgent(c *echo.Context, a *models.Agent) error {
	a, err := agents.Unpublish(c.Request().Context(), s.env, a)
	if err != nil {
		return err
	}
	return s.writeAgent(c, http.StatusOK, a)
}

// uploadPicture stores an agent or team image and returns its path.
func (s *Server) uploadPicture(c *echo.Context, prefix string) error {
	if s.env.Storage == nil {
		return errBadRequest("StorageNotConfigured", "File storage is not configured")
	}
	fh, err := c.FormFile("file")
	if err != nil {
		return errBadRequest("BadRequest", "Missing file")
	}
	if fh.Size > 5<<20 {
		return errBadRequest("BadRequest", "File too large (max 5MB)")
	}
	f, err := fh.Open()
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, 5<<20+1))
	if err != nil {
		return err
	}
	ct := http.DetectContentType(data)
	ext := map[string]string{"image/jpeg": "jpg", "image/png": "png", "image/gif": "gif", "image/webp": "webp"}[ct]
	if ext == "" {
		return errBadRequest("BadRequest", "File must be a JPEG, PNG, GIF or WebP image")
	}
	url, err := s.env.Storage.Put(c.Request().Context(), fmt.Sprintf("%s%s.%s", prefix, models.NewID(), ext), data, ct)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, map[string]string{"path": s.env.Storage.Relative(url)})
}

// loadAgent resolves an agent by id or slug.
func (s *Server) loadAgent(ctx context.Context, ref string) (*models.Agent, error) {
	a, err := models.GetAgentByIDOrSlug(ctx, s.env.DB, ref)
	if errors.Is(err, models.ErrNotFound) {
		return nil, errNotFound("AgentNotFound", fmt.Sprintf("Agent '%s' not found", ref))
	}
	return a, err
}
