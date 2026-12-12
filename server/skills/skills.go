// Package skills manages team skills: named markdown instruction packs a
// team writes for its agents. The web API views and deletes them; the
// team lead's skill manager creates and edits them.
//
// Every write drops the team's cached skill catalog (systools); callers
// also refresh the team lead, which is built with the lead_enabled skills.
package skills

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/hack-fan/x/xerr"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/crestalnetwork/intentkit/server/models"
	"github.com/crestalnetwork/intentkit/server/systools"
)

// Limits.
const (
	NameMaxLength        = 64
	DescriptionMaxLength = 300
	ContentMaxLength     = 20000
)

var namePattern = regexp.MustCompile(`^[a-z][a-z0-9]*(-[a-z0-9]+)*$`)

// AgentRef is an active agent that enables a skill.
type AgentRef struct {
	ID   string  `json:"id"`
	Slug *string `json:"slug"`
	Name *string `json:"name"`
}

// WithUsage is a skill (content omitted in listings) with the team's
// active agents that enable it.
type WithUsage struct {
	models.TeamSkill
	UsedBy []AgentRef `json:"used_by"`
}

func notFound(name string) error {
	return xerr.New(http.StatusNotFound, "SkillNotFound", fmt.Sprintf("Skill '%s' not found", name))
}

// users maps skill names to the team's active agents enabling them, in
// creation order; with name set only that skill's users are read.
func users(ctx context.Context, db *gorm.DB, teamID, name string) (map[string][]AgentRef, error) {
	q := db.WithContext(ctx).Model(&models.Agent{}).Select("id, slug, name, skills").
		Where("team_id = ? AND archived_at IS NULL AND skills IS NOT NULL", teamID)
	if name != "" {
		q = q.Where("skills @> ?::jsonb", jsonArray(name))
	}
	var rows []struct {
		ID     string
		Slug   *string
		Name   *string
		Skills models.JSONB[[]string]
	}
	if err := q.Order("created_at").Scan(&rows).Error; err != nil {
		return nil, err
	}
	out := map[string][]AgentRef{}
	for _, r := range rows {
		seen := map[string]bool{}
		for _, s := range r.Skills.Data {
			if seen[s] {
				continue
			}
			seen[s] = true
			out[s] = append(out[s], AgentRef{ID: r.ID, Slug: r.Slug, Name: r.Name})
		}
	}
	return out, nil
}

func jsonArray(s string) string {
	b, _ := json.Marshal([]string{s})
	return string(b)
}

func refs(list []AgentRef) []AgentRef {
	if list == nil {
		return []AgentRef{}
	}
	return list
}

// List returns a team's skills (without content) by name, with their users.
func List(ctx context.Context, db *gorm.DB, teamID string) ([]WithUsage, error) {
	briefs, err := models.ListTeamSkillBriefs(ctx, db, teamID)
	if err != nil {
		return nil, err
	}
	used, err := users(ctx, db, teamID, "")
	if err != nil {
		return nil, err
	}
	out := make([]WithUsage, len(briefs))
	for i, s := range briefs {
		out[i] = WithUsage{TeamSkill: s, UsedBy: refs(used[s.Name])}
	}
	return out, nil
}

// Get returns one skill with its content and users.
func Get(ctx context.Context, db *gorm.DB, teamID, name string) (*WithUsage, error) {
	s, err := models.GetTeamSkill(ctx, db, teamID, name)
	if err != nil {
		return nil, err
	}
	if s == nil {
		return nil, notFound(name)
	}
	used, err := users(ctx, db, teamID, name)
	if err != nil {
		return nil, err
	}
	return &WithUsage{TeamSkill: *s, UsedBy: refs(used[name])}, nil
}

func validation(msg string) error {
	return xerr.New(http.StatusUnprocessableEntity, "ValidationError", msg)
}

func checkText(field, v string, max int) error {
	if n := utf8.RuneCountInString(v); n < 1 || n > max {
		return validation(fmt.Sprintf("Field '%s' must be 1 to %d characters", field, max))
	}
	return nil
}

// Input is a skill's writable content.
type Input struct {
	Description string `json:"description"`
	Content     string `json:"content"`
	LeadEnabled bool   `json:"lead_enabled"`
}

// Create adds a skill authored by userID. The name must be new in the
// team and not a system skill's.
func Create(ctx context.Context, db *gorm.DB, teamID, userID, name string, in Input) (*models.TeamSkill, error) {
	if len(name) < 2 || len(name) > NameMaxLength || !namePattern.MatchString(name) {
		return nil, validation("Field 'name' must be 2 to 64 characters of kebab-case (e.g. 'weekly-report')")
	}
	if err := checkText("description", in.Description, DescriptionMaxLength); err != nil {
		return nil, err
	}
	if err := checkText("content", in.Content, ContentMaxLength); err != nil {
		return nil, err
	}
	if _, ok := systools.SystemSkills()[name]; ok {
		return nil, xerr.New(http.StatusConflict, "SkillNameReserved",
			fmt.Sprintf("'%s' is the name of a built-in system skill; choose another name.", name))
	}
	now := time.Now().UTC()
	s := &models.TeamSkill{
		ID: models.NewID(), TeamID: teamID, Name: name, Description: in.Description, Content: in.Content,
		LeadEnabled: in.LeadEnabled, CreatedBy: userID, UpdatedBy: userID, CreatedAt: now, UpdatedAt: now,
	}
	res := db.WithContext(ctx).Clauses(clause.OnConflict{DoNothing: true}).Create(s)
	if res.Error != nil {
		return nil, res.Error
	}
	if res.RowsAffected == 0 {
		return nil, xerr.New(http.StatusConflict, "SkillExists", fmt.Sprintf("The team already has a skill named '%s'", name))
	}
	systools.InvalidateTeamSkills(teamID)
	return s, nil
}

// Patch is a partial skill update; nil fields are kept. The name is
// immutable.
type Patch struct {
	Description *string `json:"description"`
	Content     *string `json:"content"`
	LeadEnabled *bool   `json:"lead_enabled"`
}

// Update applies a patch to a skill as userID.
func Update(ctx context.Context, db *gorm.DB, teamID, name, userID string, p Patch) (*models.TeamSkill, error) {
	values := map[string]any{"updated_by": userID, "updated_at": time.Now().UTC()}
	if p.Description != nil {
		if err := checkText("description", *p.Description, DescriptionMaxLength); err != nil {
			return nil, err
		}
		values["description"] = *p.Description
	}
	if p.Content != nil {
		if err := checkText("content", *p.Content, ContentMaxLength); err != nil {
			return nil, err
		}
		values["content"] = *p.Content
	}
	if p.LeadEnabled != nil {
		values["lead_enabled"] = *p.LeadEnabled
	}
	res := db.WithContext(ctx).Model(&models.TeamSkill{}).Where("team_id = ? AND name = ?", teamID, name).Updates(values)
	if res.Error != nil {
		return nil, res.Error
	}
	if res.RowsAffected == 0 {
		return nil, notFound(name)
	}
	systools.InvalidateTeamSkills(teamID)
	return models.GetTeamSkill(ctx, db, teamID, name)
}

func agentLabel(r AgentRef) string {
	handle := r.ID
	if r.Slug != nil && *r.Slug != "" {
		handle = *r.Slug
	}
	label := handle
	if r.Name != nil && *r.Name != "" {
		label = *r.Name
	}
	if label == handle {
		return label
	}
	return label + " (" + handle + ")"
}

// Delete removes a skill. Only its author or a team admin may delete it,
// and only while no active agent enables it. The row is locked while the
// users are checked.
func Delete(ctx context.Context, db *gorm.DB, teamID, name, actorID string, actorIsAdmin bool) error {
	err := db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var rows []models.TeamSkill
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Omit("content").
			Where("team_id = ? AND name = ?", teamID, name).Limit(1).Find(&rows).Error; err != nil {
			return err
		}
		if len(rows) == 0 {
			return notFound(name)
		}
		if !actorIsAdmin && rows[0].CreatedBy != actorID {
			return xerr.New(http.StatusForbidden, "SkillDeleteForbidden", "Only the skill's author or a team admin can delete it")
		}
		used, err := users(ctx, tx, teamID, name)
		if err != nil {
			return err
		}
		if list := used[name]; len(list) > 0 {
			labels := make([]string, len(list))
			for i, r := range list {
				labels[i] = agentLabel(r)
			}
			return xerr.New(http.StatusConflict, "SkillInUse", fmt.Sprintf(
				"Skill '%s' is still used by these agents: %s. Remove it from them first.", name, strings.Join(labels, ", ")))
		}
		return tx.Delete(&models.TeamSkill{}, "id = ?", rows[0].ID).Error
	})
	if err != nil {
		return err
	}
	systools.InvalidateTeamSkills(teamID)
	return nil
}
