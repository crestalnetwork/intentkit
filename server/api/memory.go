package api

import (
	"net/http"

	"github.com/labstack/echo/v5"

	"github.com/crestalnetwork/intentkit/server/content"
	"github.com/crestalnetwork/intentkit/server/lead"
	"github.com/crestalnetwork/intentkit/server/models"
	"github.com/crestalnetwork/intentkit/server/systools"
)

// memoryView is a topic summary with its agent's display info.
type memoryView struct {
	systools.AccountMemory
	content.AgentInfo
}

// listMemories lists the team's memory and the user's own memory, one row
// per agent and topic. Read-only by design: memory reaches prompts only
// through record_memory.
func (s *Server) listMemories(c *echo.Context, teamID, userID string) error {
	ctx := c.Request().Context()
	db := s.env.DB
	rows, err := systools.ListAccountMemories(ctx, db, teamID, userID)
	if err != nil {
		return err
	}
	out := make([]memoryView, len(rows))
	if len(rows) == 0 {
		return c.JSON(http.StatusOK, out)
	}
	ids := make([]string, len(rows))
	for i, r := range rows {
		ids[i] = r.AgentID
	}
	var agents []struct {
		ID      string
		Name    *string
		Picture *string
	}
	if err := db.WithContext(ctx).Model(&models.Agent{}).Select("id, name, picture").
		Where("id IN ?", ids).Scan(&agents).Error; err != nil {
		return err
	}
	infos := make(map[string]content.AgentInfo, len(agents)+1)
	for _, a := range agents {
		infos[a.ID] = content.AgentInfo{AgentName: a.Name, AgentPicture: a.Picture}
	}
	// The team lead is synthetic (no agents row): its identity lives in the
	// team's lead config.
	leadID := models.LeadAgentID(teamID)
	for _, r := range rows {
		if r.AgentID != leadID {
			continue
		}
		var team struct {
			LeadAgent models.JSONB[models.LeadAgentConfig]
		}
		if err := db.WithContext(ctx).Model(&models.Team{}).Select("lead_agent").
			Where("id = ?", teamID).Scan(&team).Error; err != nil {
			return err
		}
		cfg := team.LeadAgent.Data
		name := lead.DefaultName
		info := content.AgentInfo{AgentName: &name}
		if cfg.Name != "" {
			info.AgentName = &cfg.Name
		}
		if cfg.Avatar != "" {
			info.AgentPicture = &cfg.Avatar
		}
		infos[leadID] = info
		break
	}
	for i, r := range rows {
		out[i] = memoryView{AccountMemory: r, AgentInfo: infos[r.AgentID]}
	}
	return c.JSON(http.StatusOK, out)
}
