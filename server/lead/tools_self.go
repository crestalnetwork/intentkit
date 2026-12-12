package lead

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/crestalnetwork/intentkit/server/models"
	"github.com/crestalnetwork/intentkit/server/systools"
	"github.com/crestalnetwork/intentkit/server/tool"
	"github.com/crestalnetwork/intentkit/server/users"
)

func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) > n {
		return string(r[:n])
	}
	return s
}

type updateSelfInput struct {
	Name        *string `json:"name,omitempty" description:"New display name (max 50 chars)"`
	Avatar      *string `json:"avatar,omitempty" description:"New avatar URL"`
	Personality *string `json:"personality,omitempty" description:"New personality description"`
}

type updateProfileInput struct {
	Name     *string `json:"name,omitempty" description:"New display name (max 50 chars). Omit to keep unchanged."`
	Timezone *string `json:"timezone,omitempty" description:"IANA timezone identifier (e.g. 'Asia/Shanghai', 'America/New_York'). Convert offsets like 'GMT+8' to the corresponding IANA name first. Omit to keep unchanged. Pass an empty string to clear."`
	Language *string `json:"language,omitempty" description:"Preferred language as a BCP 47 tag (e.g. 'zh-CN', 'en', 'ja'). Omit to keep unchanged. Pass an empty string to clear."`
}

func (l *Lead) selfTools(t *leadTools) {
	t.getSelfInfo = teamTool(tool.Spec{
		Name:        "lead_get_self_info",
		Title:       "Get Self Info",
		Description: "Get the lead agent's current name, avatar, personality, and memory.",
		Parallel:    true,
	}, func(ctx context.Context, _ *tool.Scope, teamID string, _ tool.NoInput) (tool.Result, error) {
		cfg, err := leadConfig(ctx, l.env.DB, teamID)
		if err != nil {
			return tool.Result{}, err
		}
		// The lead's own memory is its team-scope block.
		memory, err := systools.MemoryBlock(ctx, l.env.DB, AgentID(teamID), models.MemoryScopeTeam, teamID)
		if err != nil {
			return tool.Result{}, err
		}
		out := map[string]any{
			"name":        configString(cfg, "name", DefaultName),
			"avatar":      nil,
			"personality": configString(cfg, "personality", DefaultPersonality),
			"memory":      nil,
		}
		if v, ok := cfg["avatar"].(string); ok {
			out["avatar"] = v
		}
		if memory != "" {
			out["memory"] = memory
		}
		return tool.JSON(out)
	})

	t.updateSelf = teamTool(tool.Spec{
		Name:  "lead_update_self",
		Title: "Update Self",
		Description: "Update the lead agent's name, avatar, or personality. " +
			"Only provide the fields you want to change.",
	}, func(ctx context.Context, _ *tool.Scope, teamID string, in updateSelfInput) (tool.Result, error) {
		updates := map[string]string{}
		fields := []string{}
		if in.Name != nil {
			updates["name"] = truncate(*in.Name, 50)
			fields = append(fields, "name")
		}
		if in.Avatar != nil {
			updates["avatar"] = truncate(*in.Avatar, 1000)
			fields = append(fields, "avatar")
		}
		if in.Personality != nil {
			updates["personality"] = truncate(*in.Personality, 20000)
			fields = append(fields, "personality")
		}
		if len(updates) == 0 {
			return tool.JSON(map[string]any{"message": "No fields provided to update.", "updated_fields": fields})
		}
		b, err := json.Marshal(updates)
		if err != nil {
			return tool.Result{}, err
		}
		// Atomic merge, so concurrent updates of different fields both land.
		if err := l.env.DB.WithContext(ctx).Exec(
			`UPDATE teams SET lead_agent = COALESCE(lead_agent, '{}'::jsonb) || ?::jsonb, updated_at = now() WHERE id = ?`,
			string(b), teamID).Error; err != nil {
			return tool.Result{}, err
		}
		l.Invalidate(teamID)
		return tool.JSON(map[string]any{
			"message":        "Lead agent updated: " + strings.Join(fields, ", ") + ".",
			"updated_fields": fields,
		})
	})

	t.updateUserProfile = tool.New(tool.Spec{
		Name:  "lead_update_user_profile",
		Title: "Update User Profile",
		Description: "Update the current user's profile. Supported fields: name, timezone, " +
			"language. Only provide the fields you want to change. The user is " +
			"always taken from the current conversation context — never accept a " +
			"user id as input.",
	}, func(ctx context.Context, in updateProfileInput) (tool.Result, error) {
		s := tool.ScopeFrom(ctx)
		if s.UserID == "" {
			return tool.Result{}, errors.New("no user_id in context")
		}
		updates := map[string]any{}
		fields := []string{}
		if in.Name != nil {
			if name := strings.TrimSpace(*in.Name); name != "" {
				updates["name"] = truncate(name, 50)
				fields = append(fields, "name")
			}
		}
		if in.Timezone != nil {
			tz := strings.TrimSpace(*in.Timezone)
			if tz == "" {
				updates["timezone"] = nil
			} else {
				if _, err := time.LoadLocation(tz); err != nil || tz == "Local" {
					return tool.Result{}, fmt.Errorf("invalid IANA timezone: %q. Use a name like 'Asia/Shanghai' or 'America/New_York'", *in.Timezone)
				}
				updates["timezone"] = tz
			}
			fields = append(fields, "timezone")
		}
		if in.Language != nil {
			if lang := strings.TrimSpace(*in.Language); lang == "" {
				updates["language"] = nil
			} else {
				updates["language"] = truncate(lang, 32)
			}
			fields = append(fields, "language")
		}
		if len(updates) == 0 {
			return tool.JSON(map[string]any{"message": "No fields provided to update.", "updated_fields": fields})
		}
		if _, err := users.Patch(ctx, l.env.DB, s.UserID, updates); err != nil {
			return tool.Result{}, err
		}
		users.New(l.env).Invalidate(ctx, s.UserID)
		return tool.JSON(map[string]any{
			"message":        "User profile updated: " + strings.Join(fields, ", ") + ".",
			"updated_fields": fields,
		})
	})
}
