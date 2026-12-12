package lead

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/hack-fan/x/xerr"
	"gorm.io/gorm"

	"github.com/crestalnetwork/intentkit/server/models"
	"github.com/crestalnetwork/intentkit/server/teams"
)

// rosterColumns are the agent columns roster views need (never the
// prompts, which can be large).
var rosterColumns = []string{"id", "slug", "name", "description", "model", "visibility", "owner", "team_id", "created_at", "updated_at"}

func qualified(table string) []string {
	out := make([]string, len(rosterColumns))
	for i, c := range rosterColumns {
		out[i] = table + "." + c
	}
	return out
}

// TeamAgents returns the team's live agents (roster columns only),
// recently updated first, so a capped roster keeps the active ones.
func TeamAgents(ctx context.Context, db *gorm.DB, teamID string) ([]models.Agent, error) {
	rows := []models.Agent{}
	err := db.WithContext(ctx).Select(rosterColumns).
		Where("team_id = ? AND archived_at IS NULL", teamID).
		Order("updated_at DESC").Find(&rows).Error
	return rows, err
}

// rosterRow is a roster agent with the size of the whole roster.
type rosterRow struct {
	models.Agent
	Total int
}

// rosterAgents returns the first limit agents of TeamAgents and the total
// count, for the capped prompt roster.
func rosterAgents(ctx context.Context, db *gorm.DB, teamID string, limit int) ([]models.Agent, int, error) {
	var rows []rosterRow
	err := db.WithContext(ctx).Model(&models.Agent{}).Select(append(rosterColumns, "count(*) OVER () AS total")).
		Where("team_id = ? AND archived_at IS NULL", teamID).
		Order("updated_at DESC").Limit(limit).Scan(&rows).Error
	if err != nil || len(rows) == 0 {
		return nil, 0, err
	}
	out := make([]models.Agent, len(rows))
	for i := range rows {
		out[i] = rows[i].Agent
	}
	return out, rows[0].Total, nil
}

// followedExternalAgents returns up to limit live public agents of other
// teams the team follows, most recently followed first. A team auto-follows
// its own agents for the feed; those are in the roster.
func followedExternalAgents(ctx context.Context, db *gorm.DB, teamID string, limit int) ([]models.Agent, error) {
	rows := []models.Agent{}
	err := db.WithContext(ctx).Table("agents").Select(qualified("agents")).
		Joins("JOIN team_subscriptions ts ON ts.agent_id = agents.id").
		Where("ts.team_id = ? AND agents.team_id <> ? AND agents.visibility >= ? AND agents.archived_at IS NULL",
			teamID, teamID, models.VisibilityPublic).
		Order("ts.subscribed_at DESC").Limit(limit).Find(&rows).Error
	return rows, err
}

// publicAgentRow is a public agent with whether the team follows it.
type publicAgentRow struct {
	models.Agent
	Followed bool
}

// publicAgents lists live public agents across the platform, newest first,
// optionally filtered by a case-insensitive name/description substring.
func publicAgents(ctx context.Context, db *gorm.DB, teamID, search string, limit int) ([]publicAgentRow, error) {
	rows := []publicAgentRow{}
	q := db.WithContext(ctx).Table("agents").Select(append(qualified("agents"), "ts.agent_id IS NOT NULL AS followed")).
		Joins("LEFT JOIN team_subscriptions ts ON ts.agent_id = agents.id AND ts.team_id = ?", teamID).
		Where("agents.visibility >= ? AND agents.archived_at IS NULL", models.VisibilityPublic)
	if search != "" {
		like := "%" + search + "%"
		q = q.Where("agents.name ILIKE ? OR agents.description ILIKE ?", like, like)
	}
	err := q.Order("agents.created_at DESC").Limit(limit).Scan(&rows).Error
	return rows, err
}

// delegate is what lead_call_agent needs to know about a target agent.
type delegate struct {
	ID         string
	Name       *string
	TeamID     *string
	Visibility *int
	ArchivedAt *time.Time
	Followed   bool
}

// findDelegate resolves an agent id or slug with whether the team follows
// it, reading only the columns the access check needs.
func findDelegate(ctx context.Context, db *gorm.DB, teamID, ref string) (*delegate, error) {
	var rows []delegate
	err := db.WithContext(ctx).Model(&models.Agent{}).
		Select("id, name, team_id, visibility, archived_at, EXISTS (SELECT 1 FROM team_subscriptions ts WHERE ts.team_id = ? AND ts.agent_id = agents.id) AS followed", teamID).
		Where("id = ? OR slug = ?", ref, ref).
		// An id match wins over a slug match (a slug may equal another
		// agent's id). Order needs a clause.OrderBy: a bare Expr is ignored.
		Order(models.IDFirst(ref)).
		Limit(1).Scan(&rows).Error
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	return &rows[0], nil
}

// agentInTeam loads an agent of the team: 404 when missing, 403 when it
// belongs to another team.
func agentInTeam(ctx context.Context, db *gorm.DB, agentID, teamID string) (*models.Agent, error) {
	a, err := models.GetAgent(ctx, db, agentID)
	if errors.Is(err, models.ErrNotFound) {
		return nil, xerr.New(http.StatusNotFound, "AgentNotFound", fmt.Sprintf("Agent '%s' not found", agentID))
	}
	if err != nil {
		return nil, err
	}
	if a.TeamIDOr("") != teamID {
		return nil, xerr.New(http.StatusForbidden, "Forbidden", "Agent does not belong to this team")
	}
	return a, nil
}

// teamInfo is the team with its members and public-agent quota usage.
type teamInfo struct {
	ID                      string         `json:"id"`
	Name                    string         `json:"name"`
	Avatar                  *string        `json:"avatar"`
	CreatedAt               time.Time      `json:"created_at"`
	Members                 []teams.Member `gorm:"-" json:"members"`
	PublicAgentLimit        int            `json:"public_agent_limit"`
	CurrentPublicAgentCount int64          `json:"current_public_agent_count"`
}

func getTeamInfo(ctx context.Context, db *gorm.DB, teamID string) (*teamInfo, error) {
	var rows []teamInfo
	err := db.WithContext(ctx).Model(&models.Team{}).
		Select(`id, name, avatar, created_at, public_agent_limit,
			(SELECT count(*) FROM agents WHERE team_id = teams.id AND visibility >= ? AND archived_at IS NULL) AS current_public_agent_count`,
			models.VisibilityPublic).
		Where("id = ?", teamID).Limit(1).Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, xerr.New(http.StatusNotFound, "TeamNotFound", fmt.Sprintf("Team '%s' not found", teamID))
	}
	info := &rows[0]
	if info.Members, err = teams.Members(ctx, db, teamID); err != nil {
		return nil, err
	}
	return info, nil
}

// teamLead is the per-team input of a lead build that lives outside the
// agents table.
type teamLead struct {
	// Config holds the team's lead overrides (name, avatar, personality)
	// as stored; absent keys fall back to the defaults.
	Config models.JSONB[map[string]any]
	Owner  *string
	// Skills are the lead_enabled team skills, by name.
	Skills models.StringArray
}

// loadTeamLead reads the lead config, the owner and the lead-enabled
// skills in one round trip (one row even for an unknown team).
func loadTeamLead(ctx context.Context, db *gorm.DB, teamID string) (*teamLead, error) {
	var t teamLead
	err := db.WithContext(ctx).Raw(`SELECT
		(SELECT lead_agent FROM teams WHERE id = @team) AS config,
		(SELECT user_id FROM team_members WHERE team_id = @team AND role = @owner ORDER BY joined_at LIMIT 1) AS owner,
		(SELECT array_agg(name ORDER BY name) FROM team_skills WHERE team_id = @team AND lead_enabled) AS skills`,
		map[string]any{"team": teamID, "owner": models.RoleOwner}).Scan(&t).Error
	if err != nil {
		return nil, err
	}
	return &t, nil
}

// leadConfig returns the team's lead overrides.
func leadConfig(ctx context.Context, db *gorm.DB, teamID string) (map[string]any, error) {
	t, err := loadTeamLead(ctx, db, teamID)
	if err != nil {
		return nil, err
	}
	return t.Config.Data, nil
}

// configString returns cfg[key] when it is a string, else def.
func configString(cfg map[string]any, key, def string) string {
	if s, ok := cfg[key].(string); ok {
		return s
	}
	return def
}
