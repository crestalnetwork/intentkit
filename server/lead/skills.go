package lead

import (
	"context"
	"errors"
	"fmt"

	"github.com/crestalnetwork/intentkit/server/models"
	"github.com/crestalnetwork/intentkit/server/skills"
	"github.com/crestalnetwork/intentkit/server/systools"
	"github.com/crestalnetwork/intentkit/server/tool"
)

// Team skills are written only through the lead's skill-manager (which
// reviews the content first); agents opt in by name. Every write also
// refreshes the lead, whose skill list holds the lead_enabled ones.

func (l *Lead) skillTools(t *leadTools) {
	// Skills record their author: writes need a member.
	requireUser := func(s *tool.Scope) error {
		if s.UserID == "" {
			return errors.New("skills can only be managed on behalf of a team member")
		}
		return nil
	}

	t.listSkills = teamTool(tool.Spec{
		Name:  "lead_list_skills",
		Title: "List Skills",
		Description: "List the team's skills (name, description, lead_enabled, author, and " +
			"the agents using each) plus the built-in system skills, which only " +
			"the team lead uses and cannot be assigned to agents.",
		Parallel: true,
	}, func(ctx context.Context, _ *tool.Scope, teamID string, _ tool.NoInput) (tool.Result, error) {
		list, err := skills.List(ctx, l.env.DB, teamID)
		if err != nil {
			return tool.Result{}, err
		}
		type teamSkill struct {
			Name        string   `json:"name"`
			Description string   `json:"description"`
			LeadEnabled bool     `json:"lead_enabled"`
			CreatedBy   string   `json:"created_by"`
			UsedBy      []string `json:"used_by"`
		}
		type systemSkill struct {
			Name        string `json:"name"`
			Description string `json:"description"`
		}
		teamOut := make([]teamSkill, len(list))
		for i, s := range list {
			used := make([]string, len(s.UsedBy))
			for j, u := range s.UsedBy {
				used[j] = u.ID
				if u.Slug != nil && *u.Slug != "" {
					used[j] = *u.Slug
				}
			}
			teamOut[i] = teamSkill{Name: s.Name, Description: s.Description, LeadEnabled: s.LeadEnabled, CreatedBy: s.CreatedBy, UsedBy: used}
		}
		sys := systools.SystemSkills()
		sysOut := []systemSkill{}
		for _, n := range systools.SystemSkillNames() {
			sysOut = append(sysOut, systemSkill{Name: n, Description: sys[n].Description})
		}
		return tool.JSON(map[string]any{"team_skills": teamOut, "system_skills": sysOut})
	})

	t.getSkill = teamTool(tool.Spec{
		Name:  "lead_get_skill",
		Title: "Get Skill",
		Description: "Get one team skill in full: its content, settings, author, and the " +
			"agents using it.",
		Parallel: true,
	}, func(ctx context.Context, _ *tool.Scope, teamID string, in struct {
		Name string `json:"name" description:"The team skill's name"`
	}) (tool.Result, error) {
		s, err := skills.Get(ctx, l.env.DB, teamID, in.Name)
		if err != nil {
			return tool.Result{}, err
		}
		return tool.JSON(map[string]any{
			"id": s.ID, "name": s.Name, "description": s.Description, "content": s.Content,
			"lead_enabled": s.LeadEnabled, "created_by": s.CreatedBy, "updated_by": s.UpdatedBy,
			"created_at": s.CreatedAt, "updated_at": s.UpdatedAt, "used_by": s.UsedBy,
		})
	})

	t.createSkill = teamTool(tool.Spec{
		Name:  "lead_create_skill",
		Title: "Create Skill",
		Description: "Create a team skill. Only call this after the content passed your " +
			"review and the user confirmed the final name, description, content, " +
			"and lead_enabled.",
	}, func(ctx context.Context, s *tool.Scope, teamID string, in struct {
		Name        string `json:"name" description:"Unique kebab-case name within the team, e.g. 'weekly-report'. Cannot be changed once created."`
		Description string `json:"description" description:"One or two sentences saying what the skill does and when to use it. This is all an agent sees before loading the skill."`
		Content     string `json:"content" description:"The skill's instructions, in markdown."`
		LeadEnabled bool   `json:"lead_enabled,omitempty" description:"Also offer this skill to the team lead"`
	}) (tool.Result, error) {
		if err := requireUser(s); err != nil {
			return tool.Result{}, err
		}
		userID := s.UserID
		sk, err := skills.Create(ctx, l.env.DB, teamID, userID, in.Name,
			skills.Input{Description: in.Description, Content: in.Content, LeadEnabled: in.LeadEnabled})
		if err != nil {
			return tool.Result{}, err
		}
		l.Invalidate(teamID)
		return tool.Text(fmt.Sprintf("Skill '%s' created.", sk.Name)), nil
	})

	t.updateSkill = teamTool(tool.Spec{
		Name:  "lead_update_skill",
		Title: "Update Skill",
		Description: "Update a team skill. Only the fields you pass change; the name " +
			"cannot be changed. Changes take effect for every agent using it.",
	}, func(ctx context.Context, s *tool.Scope, teamID string, in struct {
		Name        string  `json:"name" description:"The name of the skill to update (immutable)"`
		Description *string `json:"description,omitempty" description:"One or two sentences saying what the skill does and when to use it. This is all an agent sees before loading the skill."`
		Content     *string `json:"content,omitempty" description:"The skill's instructions, in markdown."`
		LeadEnabled *bool   `json:"lead_enabled,omitempty" description:"Also offer this skill to the team lead"`
	}) (tool.Result, error) {
		if err := requireUser(s); err != nil {
			return tool.Result{}, err
		}
		userID := s.UserID
		sk, err := skills.Update(ctx, l.env.DB, teamID, in.Name, userID,
			skills.Patch{Description: in.Description, Content: in.Content, LeadEnabled: in.LeadEnabled})
		if err != nil {
			return tool.Result{}, err
		}
		l.Invalidate(teamID)
		return tool.Text(fmt.Sprintf("Skill '%s' updated; changes are already live.", sk.Name)), nil
	})

	t.deleteSkill = teamTool(tool.Spec{
		Name:  "lead_delete_skill",
		Title: "Delete Skill",
		Description: "Delete a team skill. Only its author or a team admin may delete it, " +
			"and only when no agent uses it; the error names the agents to " +
			"remove it from first.",
	}, func(ctx context.Context, s *tool.Scope, teamID string, in struct {
		Name string `json:"name" description:"The name of the skill to delete"`
	}) (tool.Result, error) {
		if err := requireUser(s); err != nil {
			return tool.Result{}, err
		}
		userID := s.UserID
		role, err := models.MemberRole(ctx, l.env.DB, teamID, userID)
		if err != nil {
			return tool.Result{}, err
		}
		admin := models.RoleLevel(role) >= models.RoleLevel(models.RoleAdmin)
		if err := skills.Delete(ctx, l.env.DB, teamID, in.Name, userID, admin); err != nil {
			return tool.Result{}, err
		}
		l.Invalidate(teamID)
		return tool.Text(fmt.Sprintf("Skill '%s' deleted.", in.Name)), nil
	})
}
