package lead

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/crestalnetwork/intentkit/server/content"
	"github.com/crestalnetwork/intentkit/server/models"
	"github.com/crestalnetwork/intentkit/server/systools"
	"github.com/crestalnetwork/intentkit/server/tool"
)

// leadTools holds every lead tool, built once per process and shared by
// the lead and its helpers.
type leadTools struct {
	// The lead's own tools.
	callAgent, teamInfo, listTeamAgents, listPublic, follow, unfollow *tool.Tool
	// agent-manager
	createAgent, getAgent, updateAgent, llms, toolsets *tool.Tool
	// skill-manager (listSkills is shared with agent-manager)
	listSkills, getSkill, createSkill, updateSkill, deleteSkill *tool.Tool
	// self-updater and user-manager
	getSelfInfo, updateSelf, updateUserProfile *tool.Tool
	// content-manager
	recentActivities, recentPosts, getPost *tool.Tool
	// task-manager
	listTasks, addTask, editTask, deleteTask *tool.Tool
}

func (l *Lead) newTools() *leadTools {
	t := &leadTools{
		callAgent:      l.callAgentTool(),
		teamInfo:       l.teamInfoTool(),
		listTeamAgents: l.listTeamAgentsTool(),
		listPublic:     l.listPublicAgentsTool(),
		follow:         l.followTool(),
		unfollow:       l.unfollowTool(),
	}
	l.agentManagerTools(t)
	l.skillTools(t)
	l.selfTools(t)
	l.contentTools(t)
	l.taskTools(t)
	return t
}

type leadCallInput struct {
	AgentID     string                   `json:"agent_id" description:"Target agent ID or slug"`
	Message     string                   `json:"message" description:"Message to send"`
	Attachments []systools.AttachmentRef `json:"attachments,omitempty" description:"Optional attachments (images, audio, videos, files) to forward to the sub-agent. Use when delegating tasks that need media from previous messages."`
	ChatID      string                   `json:"chat_id,omitempty" description:"Optional chat_id returned by an earlier call to the SAME agent (not your own chat_id). Pass it to continue that conversation: the agent keeps its history from the earlier calls, so send only the follow-up. Media is not forwarded again when continuing — pass attachments explicitly for new media. Omit it to start a fresh conversation with no history."`
}

// syntheticCaller binds a built-in helper's agent record and tools to its
// call, so the engine runs it without a database row.
type syntheticCaller struct {
	next  tool.AgentCaller
	agent *models.Agent
	tools []*tool.Tool
}

func (c syntheticCaller) CallAgent(ctx context.Context, req tool.CallRequest) ([]models.ChatMessage, error) {
	if req.AgentID == c.agent.ID {
		req.Agent, req.ExtraTools = c.agent, c.tools
	}
	return c.next.CallAgent(ctx, req)
}

// callAgentTool delegates to a built-in helper (by slug), a team agent, or
// a followed public agent. The shared call_agent logic (depth limit,
// resumable threads, media forwarding, result format) runs unchanged.
func (l *Lead) callAgentTool() *tool.Tool {
	return teamTool(tool.Spec{
		Name:  "lead_call_agent",
		Title: "Call Agent",
		Description: "Delegate a task to a sub-agent by sending it a message and receiving " +
			"its response. " + systools.ChatIDResultHint,
		Parallel: true,
	}, func(ctx context.Context, s *tool.Scope, teamID string, in leadCallInput) (tool.Result, error) {
		if d, ok := l.bySlug[in.AgentID]; ok {
			agent := l.agentFor(d, teamID)
			sub := *s
			if s.Caller != nil {
				sub.Caller = syntheticCaller{next: s.Caller, agent: agent, tools: d.tools}
			}
			return systools.CallAgent(tool.WithScope(ctx, &sub), agent.ID, in.Message, in.Attachments, in.ChatID)
		}
		target, err := findDelegate(ctx, l.env.DB, teamID, in.AgentID)
		if err != nil {
			return tool.Result{}, err
		}
		if target == nil {
			return tool.Result{}, fmt.Errorf("agent '%s' not found", in.AgentID)
		}
		if target.ArchivedAt != nil {
			return tool.Result{}, fmt.Errorf("agent '%s' is archived", in.AgentID)
		}
		// Own agents are always delegable; other teams' agents only when
		// public and followed, so follow/unfollow decides what is reachable.
		own := target.TeamID != nil && *target.TeamID == teamID
		followedPublic := target.Followed && target.Visibility != nil && *target.Visibility >= models.VisibilityPublic
		if !own && !followedPublic {
			return tool.Result{}, fmt.Errorf("agent '%s' is not accessible to this team. Use lead_follow_agent to follow it first", in.AgentID)
		}
		return systools.CallAgent(ctx, target.ID, in.Message, in.Attachments, in.ChatID)
	})
}

func (l *Lead) teamInfoTool() *tool.Tool {
	return teamTool(tool.Spec{
		Name:  "lead_get_team_info",
		Title: "Get Team Info",
		Description: "Get team information including name, avatar, all members with their roles, " +
			"and public-agent quota usage (max allowed and current count).",
		Parallel: true,
	}, func(ctx context.Context, _ *tool.Scope, teamID string, _ tool.NoInput) (tool.Result, error) {
		info, err := getTeamInfo(ctx, l.env.DB, teamID)
		if err != nil {
			return tool.Result{}, err
		}
		return tool.JSON(map[string]any{"team": info})
	})
}

type agentSummary struct {
	ID          string    `json:"id"`
	Name        *string   `json:"name"`
	Slug        *string   `json:"slug"`
	Description *string   `json:"description"`
	Model       string    `json:"model"`
	Visibility  *int      `json:"visibility"`
	Owner       *string   `json:"owner"`
	UpdatedAt   time.Time `json:"updated_at"`
	CreatedAt   time.Time `json:"created_at"`
}

func (l *Lead) listTeamAgentsTool() *tool.Tool {
	return teamTool(tool.Spec{
		Name:  "lead_list_team_agents",
		Title: "List Team Agents",
		Description: "List all agents in the team with summary info: id, name, slug, " +
			"description, model, visibility, owner, updated_at, created_at. " +
			"Use lead_get_team_agent for the full config.",
		Parallel: true,
	}, func(ctx context.Context, _ *tool.Scope, teamID string, _ tool.NoInput) (tool.Result, error) {
		list, err := TeamAgents(ctx, l.env.DB, teamID)
		if err != nil {
			return tool.Result{}, err
		}
		out := make([]agentSummary, len(list))
		for i, a := range list {
			out[i] = agentSummary{ID: a.ID, Name: a.Name, Slug: a.Slug, Description: a.Description, Model: a.Model,
				Visibility: a.Visibility, Owner: a.Owner, UpdatedAt: a.UpdatedAt, CreatedAt: a.CreatedAt}
		}
		return tool.JSON(map[string]any{"agents": out})
	})
}

type listPublicInput struct {
	Search string `json:"search,omitempty" description:"Optional case-insensitive substring to filter by name or description."`
	Limit  int    `json:"limit,omitempty" description:"Maximum number of agents to return (1-100, default 30)."`
}

type publicAgentSummary struct {
	ID          string  `json:"id"`
	Name        *string `json:"name"`
	Slug        *string `json:"slug"`
	Description *string `json:"description"`
	Model       string  `json:"model"`
	Owner       *string `json:"owner"`
	Followed    bool    `json:"followed"`
}

func (l *Lead) listPublicAgentsTool() *tool.Tool {
	return teamTool(tool.Spec{
		Name:  "lead_list_public_agents",
		Title: "List Public Agents",
		Description: "Browse public agents from across the platform (not just this team). " +
			"Use this to discover agents the team can follow. Each result shows " +
			"whether this team already follows it. Follow useful ones with " +
			"lead_follow_agent so they become available for delegation.",
		Parallel: true,
	}, func(ctx context.Context, _ *tool.Scope, teamID string, in listPublicInput) (tool.Result, error) {
		if in.Limit == 0 {
			in.Limit = 30
		}
		if in.Limit < 1 || in.Limit > 100 {
			return tool.Result{}, errors.New("validation error: limit must be between 1 and 100")
		}
		list, err := publicAgents(ctx, l.env.DB, teamID, in.Search, in.Limit)
		if err != nil {
			return tool.Result{}, err
		}
		out := make([]publicAgentSummary, len(list))
		for i, a := range list {
			out[i] = publicAgentSummary{ID: a.ID, Name: a.Name, Slug: a.Slug, Description: a.Description,
				Model: a.Model, Owner: a.Owner, Followed: a.Followed}
		}
		return tool.JSON(map[string]any{"agents": out})
	})
}

type followInput struct {
	AgentID string `json:"agent_id" description:"ID or slug of the public agent to follow. Use lead_list_public_agents to discover agents."`
}

func (l *Lead) followTool() *tool.Tool {
	return teamTool(tool.Spec{
		Name:  "lead_follow_agent",
		Title: "Follow Agent",
		Description: "Follow a public agent (by ID or slug) so it becomes available to the " +
			"lead for delegation, just like a team agent. Followed agents are " +
			"injected into the lead's system prompt and can be called via " +
			"lead_call_agent. Following also brings the agent's posts and " +
			"activities into the team feed.",
	}, func(ctx context.Context, _ *tool.Scope, teamID string, in followInput) (tool.Result, error) {
		target, err := findDelegate(ctx, l.env.DB, teamID, in.AgentID)
		if err != nil {
			return tool.Result{}, err
		}
		if target == nil {
			return tool.Result{}, fmt.Errorf("agent '%s' not found", in.AgentID)
		}
		if _, err := content.Subscribe(ctx, l.env.DB, teamID, target.ID); err != nil {
			return tool.Result{}, err
		}
		// The next turn rebuilds the prompt with the followed agent.
		l.Invalidate(teamID)
		name := target.ID
		if target.Name != nil && *target.Name != "" {
			name = *target.Name
		}
		return tool.JSON(map[string]any{
			"agent_id": target.ID,
			"name":     target.Name,
			"message":  fmt.Sprintf("Now following '%s'. You can delegate to it via lead_call_agent.", name),
		})
	})
}

type unfollowInput struct {
	AgentID string `json:"agent_id" description:"ID or slug of the agent to unfollow. Use lead_list_public_agents to see which agents are followed."`
}

func (l *Lead) unfollowTool() *tool.Tool {
	return teamTool(tool.Spec{
		Name:  "lead_unfollow_agent",
		Title: "Unfollow Agent",
		Description: "Unfollow an agent (by ID or slug) the team currently follows. The " +
			"agent is removed from the lead's system prompt and its posts and " +
			"activities stop appearing in the team feed. Has no effect on the " +
			"team's own agents.",
	}, func(ctx context.Context, _ *tool.Scope, teamID string, in unfollowInput) (tool.Result, error) {
		target, err := findDelegate(ctx, l.env.DB, teamID, in.AgentID)
		if err != nil {
			return tool.Result{}, err
		}
		// Fall back to the raw value so a follow of a since-deleted agent
		// can still be cleared by id.
		id := in.AgentID
		if target != nil {
			// Own agents are auto-followed for the feed; unfollowing would
			// drop their feed history.
			if target.TeamID != nil && *target.TeamID == teamID {
				return tool.Result{}, fmt.Errorf("'%s' is one of your own team's agents and cannot be unfollowed", in.AgentID)
			}
			id = target.ID
		}
		if err := content.Unsubscribe(ctx, l.env.DB, teamID, id); err != nil {
			return tool.Result{}, err
		}
		l.Invalidate(teamID)
		return tool.JSON(map[string]any{"agent_id": id, "message": fmt.Sprintf("No longer following '%s'.", id)})
	})
}
