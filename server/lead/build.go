package lead

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/hack-fan/x/xerr"

	"github.com/crestalnetwork/intentkit/server/models"
	"github.com/crestalnetwork/intentkit/server/systools"
)

// build assembles a team's lead agent: identity from the team's lead
// config, the team roster and followed agents injected into the prompt,
// every system skill plus the team's lead_enabled skills.
func (l *Lead) build(ctx context.Context, teamID string) (*models.Agent, error) {
	db := l.env.DB
	t, err := loadTeamLead(ctx, db, teamID)
	if err != nil {
		return nil, err
	}
	if t.Owner == nil {
		return nil, xerr.New(http.StatusInternalServerError, "TeamOwnerNotFound", fmt.Sprintf("Team '%s' has no owner", teamID))
	}
	roster, total, err := rosterAgents(ctx, db, teamID, teamAgentsPromptCap)
	if err != nil {
		return nil, err
	}
	followed, err := followedExternalAgents(ctx, db, teamID, followedAgentsPromptCap)
	if err != nil {
		return nil, err
	}
	cat := l.env.LLM.Catalog()
	model := cat.PickLead()
	if model == nil {
		return nil, xerr.New(http.StatusInternalServerError, "ModelNotFound", "No model is configured for the team lead")
	}

	cfg := t.Config.Data
	rules := l.static + teamAgentsSection(roster, total) + followedAgentsSection(followed)
	prompt := composeSystemPrompt(leadPurpose, configString(cfg, "personality", DefaultPersonality), leadPrinciples, rules)
	name := configString(cfg, "name", DefaultName)
	now := time.Now().UTC()
	a := &models.Agent{
		ID:             AgentID(teamID),
		Owner:          t.Owner,
		TeamID:         &teamID,
		Name:           &name,
		Model:          cat.SelectionID(model),
		SystemPrompt:   &prompt,
		SearchInternet: new(true),
		EnableActivity: new(false),
		EnablePost:     new(false),
		CreatedAt:      now,
		UpdatedAt:      now,
	}
	if avatar := configString(cfg, "avatar", ""); avatar != "" {
		a.Picture = &avatar
	}
	// Every system skill, then the team's lead_enabled skills.
	if skills := append(systools.SystemSkillNames(), t.Skills...); len(skills) > 0 {
		a.Skills = models.NewJSONB(skills)
	}
	return a, nil
}
