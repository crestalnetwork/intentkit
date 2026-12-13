package lead

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"

	"github.com/crestalnetwork/intentkit/server/agents"
	"github.com/crestalnetwork/intentkit/server/models"
	"github.com/crestalnetwork/intentkit/server/tool"
)

// Agent tool inputs: pointer fields are optional, nil means "not provided"
// (an explicit null cannot clear a field, as in the Python tools). The
// schema generator does not follow embedded structs, so the shared fields
// are repeated.

type createAgentInput struct {
	Name            string    `json:"name" description:"Display name of the agent"`
	Slug            string    `json:"slug" description:"URL-friendly slug (3-20 characters: lowercase letters, digits, hyphens)"`
	SystemPrompt    string    `json:"system_prompt" description:"System prompt defining the agent's purpose, personality, principles, and behavior. Markdown; use level 2+ headings (##, ###) for sections, level 1 headings are not allowed."`
	Description     *string   `json:"description,omitempty" description:"Short public summary of what the agent does (max 1000 characters); shown in agent listings and used to describe it when wired as a sub-agent."`
	Model           *string   `json:"model,omitempty" description:"LLM model ID"`
	ReasoningEffort *string   `json:"reasoning_effort,omitempty" enum:"none,minimal,low,medium,high,xhigh,max" description:"Reasoning effort; unset follows the model default"`
	Toolsets        *[]string `json:"toolsets,omitempty" description:"Names of the toolsets to enable, from lead_list_available_tools. Enabling a toolset enables all of its tools."`
	Skills          *[]string `json:"skills,omitempty" description:"Names of team skills the agent can load on demand (from lead_list_skills; system skills cannot be assigned)"`
	SearchInternet  *bool     `json:"search_internet,omitempty" description:"Enable internet search"`
	EnableActivity  *bool     `json:"enable_activity,omitempty" description:"Enable activity tools"`
	EnablePost      *bool     `json:"enable_post,omitempty" description:"Enable post tools"`
	SubAgents       *[]string `json:"sub_agents,omitempty" description:"Sub-agent IDs or slugs"`
	SubAgentPrompt  *string   `json:"sub_agent_prompt,omitempty" description:"Instructions for sub-agents"`
	legacyTools
}

type updateAgentInput struct {
	AgentID                   string         `json:"agent_id" description:"The ID of the agent to update"`
	Name                      *string        `json:"name,omitempty" description:"Display name"`
	SystemPrompt              *string        `json:"system_prompt,omitempty" description:"System prompt defining the agent's purpose, personality, principles, and behavior. Markdown; use level 2+ headings (##, ###) for sections, level 1 headings are not allowed."`
	Slug                      *string        `json:"slug,omitempty" description:"URL-friendly slug"`
	Description               *string        `json:"description,omitempty" description:"Short public summary of what the agent does (max 1000 characters); shown in agent listings and used to describe it when wired as a sub-agent."`
	Model                     *string        `json:"model,omitempty" description:"LLM model ID"`
	ReasoningEffort           *string        `json:"reasoning_effort,omitempty" enum:"none,minimal,low,medium,high,xhigh,max" description:"Reasoning effort; unset follows the model default"`
	Toolsets                  *[]string      `json:"toolsets,omitempty" description:"Names of the toolsets to enable, from lead_list_available_tools. Enabling a toolset enables all of its tools."`
	Skills                    *[]string      `json:"skills,omitempty" description:"Names of team skills the agent can load on demand (from lead_list_skills; system skills cannot be assigned)"`
	SearchInternet            *bool          `json:"search_internet,omitempty" description:"Enable internet search"`
	EnableActivity            *bool          `json:"enable_activity,omitempty" description:"Enable activity tools"`
	EnablePost                *bool          `json:"enable_post,omitempty" description:"Enable post tools"`
	SubAgents                 *[]string      `json:"sub_agents,omitempty" description:"Sub-agent IDs or slugs"`
	SubAgentPrompt            *string        `json:"sub_agent_prompt,omitempty" description:"Instructions for sub-agents"`
	TelegramEntrypointEnabled *bool          `json:"telegram_entrypoint_enabled,omitempty" description:"Enable telegram bot"`
	TelegramEntrypointPrompt  *string        `json:"telegram_entrypoint_prompt,omitempty" description:"Extra prompt for telegram"`
	TelegramConfig            map[string]any `json:"telegram_config,omitempty" description:"Telegram config"`
	DiscordEntrypointEnabled  *bool          `json:"discord_entrypoint_enabled,omitempty" description:"Enable discord bot"`
	DiscordConfig             map[string]any `json:"discord_config,omitempty" description:"Discord config"`
	XMTPEntrypointPrompt      *string        `json:"xmtp_entrypoint_prompt,omitempty" description:"Extra prompt for XMTP"`
	WechatEntrypointPrompt    *string        `json:"wechat_entrypoint_prompt,omitempty" description:"Extra prompt for WeChat"`
	legacyTools
}

// legacyTools accepts the per-tool "tools" list older prompts produce as
// toolsets. The schema generator skips unexported embedded fields, so it is
// not advertised.
type legacyTools struct {
	Tools *[]string `json:"tools,omitempty"`
}

// resolveToolsets maps names to toolsets: toolset names as is, legacy tool
// names to the toolset owning them. Unknown names are refused.
func resolveToolsets(names []string) ([]string, error) {
	var out, unknown []string
	for _, n := range names {
		if _, ok := tool.Get(n); ok {
			out = append(out, n)
		} else if ts, ok := tool.ToolsetOf(n); ok {
			out = append(out, ts)
		} else {
			unknown = append(unknown, n)
		}
	}
	if len(unknown) > 0 {
		return nil, fmt.Errorf("unknown toolsets: %s. Call lead_list_available_tools for valid names", strings.Join(unknown, ", "))
	}
	known, _ := tool.Normalize(out)
	if known == nil {
		known = []string{}
	}
	return known, nil
}

// toFields renders a tool input as agent fields: every provided (non-nil)
// field, with toolsets resolved and the given keys dropped.
func toFields(in any, drop ...string) (agents.Fields, error) {
	b, err := json.Marshal(in)
	if err != nil {
		return nil, err
	}
	f := agents.Fields{}
	if err := json.Unmarshal(b, &f); err != nil {
		return nil, err
	}
	for _, k := range drop {
		delete(f, k)
	}
	if raw, ok := f["tools"]; ok {
		if _, set := f["toolsets"]; !set {
			f["toolsets"] = raw
		}
		delete(f, "tools")
	}
	if raw, ok := f["toolsets"]; ok {
		var names []string
		if err := json.Unmarshal(raw, &names); err != nil {
			return nil, err
		}
		resolved, err := resolveToolsets(names)
		if err != nil {
			return nil, err
		}
		f["toolsets"], _ = json.Marshal(resolved)
	}
	return f, nil
}

func checkLen(field string, v *string, maxLen int) error {
	if v != nil && len([]rune(*v)) > maxLen {
		return fmt.Errorf("validation error: %s must be at most %d characters", field, maxLen)
	}
	return nil
}

func (l *Lead) agentManagerTools(t *leadTools) {
	// The catalog and the toolsets are fixed for the process lifetime.
	modelList := sync.OnceValue(l.modelSummaries)
	toolsets := sync.OnceValue(l.toolsetsText)
	t.createAgent = teamTool(tool.Spec{
		Name:  "lead_create_team_agent",
		Title: "Create Team Agent",
		Description: "Create a new agent for the team. The agent takes effect immediately. " +
			"Auto-sets team_id and owner from context, visibility defaults to TEAM.",
	}, func(ctx context.Context, s *tool.Scope, teamID string, in createAgentInput) (tool.Result, error) {
		// The Python tool's tighter limits; agents.Validate checks the rest.
		if n := len([]rune(in.Slug)); n < 3 || n > 20 {
			return tool.Result{}, errors.New("validation error: slug must be 3 to 20 characters")
		}
		if err := checkLen("description", in.Description, 1000); err != nil {
			return tool.Result{}, err
		}
		f, err := toFields(in)
		if err != nil {
			return tool.Result{}, err
		}
		owner := s.UserID
		if owner == "" {
			var err error
			if owner, err = models.TeamOwner(ctx, l.env.DB, teamID); err != nil {
				return tool.Result{}, fmt.Errorf("no user to own the agent: %w", err)
			}
		}
		a, err := agents.Create(ctx, l.env, owner, teamID, f)
		if err != nil {
			return tool.Result{}, err
		}
		return tool.JSON(map[string]any{
			"agent_id": a.ID,
			"name":     a.Name,
			"message":  fmt.Sprintf("Agent '%s' created successfully and ready to use.", deref(a.Name)),
		})
	})

	t.updateAgent = teamTool(tool.Spec{
		Name:  "lead_update_team_agent",
		Title: "Update Team Agent",
		Description: "Update a team agent with partial changes. Only provided fields will be updated. " +
			"Changes take effect immediately. " +
			"The update function is efficient and safe, only updating fields you explicitly provide.",
	}, func(ctx context.Context, _ *tool.Scope, teamID string, in updateAgentInput) (tool.Result, error) {
		if err := checkLen("description", in.Description, 1000); err != nil {
			return tool.Result{}, err
		}
		a, err := agentInTeam(ctx, l.env.DB, in.AgentID, teamID)
		if err != nil {
			return tool.Result{}, err
		}
		f, err := toFields(in, "agent_id")
		if err != nil {
			return tool.Result{}, err
		}
		// agents.Update invalidates the lead's roster through OnChange.
		a, err = agents.Update(ctx, l.env, a, f, false)
		if err != nil {
			return tool.Result{}, err
		}
		return tool.JSON(map[string]any{
			"agent_id": a.ID,
			"message":  fmt.Sprintf("Agent '%s' updated successfully; changes are already live.", deref(a.Name)),
		})
	})

	t.getAgent = teamTool(tool.Spec{
		Name:  "lead_get_team_agent",
		Title: "Get Team Agent",
		Description: "Get the full configuration of a team agent by its ID. " +
			"Returns all agent fields including tools, prompts, and settings.",
		Parallel: true,
	}, func(ctx context.Context, _ *tool.Scope, teamID string, in struct {
		AgentID string `json:"agent_id" description:"The ID of the agent to retrieve"`
	}) (tool.Result, error) {
		a, err := agentInTeam(ctx, l.env.DB, in.AgentID, teamID)
		if err != nil {
			return tool.Result{}, err
		}
		return tool.JSON(map[string]any{"agent": a})
	})

	t.llms = tool.New(tool.Spec{
		Name:  "lead_get_available_llms",
		Title: "Get Available LLMs",
		Description: "Retrieve available LLM models with details including intelligence, speed, " +
			"pricing, context length, and capabilities. Useful for choosing the right " +
			"model when creating or updating agents.",
		Parallel: true,
	}, func(context.Context, tool.NoInput) (tool.Result, error) {
		return tool.JSON(map[string]any{"models": modelList()})
	})

	t.toolsets = tool.New(tool.Spec{
		Name:  "lead_list_available_tools",
		Title: "List Available Tools",
		Description: "List all available toolsets organized by category, with the tools each " +
			"contains. Agents enable whole toolsets by name.",
		Parallel: true,
	}, func(context.Context, tool.NoInput) (tool.Result, error) {
		return tool.JSON(map[string]string{"tools_text": toolsets()})
	})
}

type modelSummary struct {
	ID                 string   `json:"id"`
	Name               string   `json:"name"`
	Provider           string   `json:"provider"`
	ContextLength      int      `json:"context_length"`
	OutputLength       int      `json:"output_length"`
	Intelligence       int      `json:"intelligence"`
	Speed              int      `json:"speed"`
	InputPrice         string   `json:"input_price"`
	OutputPrice        string   `json:"output_price"`
	SupportsImageInput bool     `json:"supports_image_input"`
	SupportsAudioInput bool     `json:"supports_audio_input"`
	SupportsVideoInput bool     `json:"supports_video_input"`
	SupportsFileInput  bool     `json:"supports_file_input"`
	ReasoningEffort    *string  `json:"reasoning_effort"`
	ReasoningLevels    []string `json:"reasoning_levels"`
}

func (l *Lead) modelSummaries() []modelSummary {
	cat := l.env.LLM.Catalog()
	all := cat.All()
	out := make([]modelSummary, 0, len(all))
	for _, m := range all {
		s := modelSummary{
			ID: cat.SelectionID(m), Name: m.Name, Provider: string(m.Provider),
			ContextLength: m.ContextLength, OutputLength: m.OutputLength,
			Intelligence: m.Intelligence, Speed: m.Speed,
			InputPrice:         "$" + m.InputPrice.String() + "/1M",
			OutputPrice:        "$" + m.OutputPrice.String() + "/1M",
			SupportsImageInput: m.SupportsImage, SupportsAudioInput: m.SupportsAudio,
			SupportsVideoInput: m.SupportsVideo, SupportsFileInput: m.SupportsFile,
		}
		if m.ReasoningEffort != "" {
			e := string(m.ReasoningEffort)
			s.ReasoningEffort = &e
		}
		for _, lv := range m.ReasoningLevels {
			s.ReasoningLevels = append(s.ReasoningLevels, string(lv))
		}
		out = append(out, s)
	}
	return out
}

// toolsetsText lists the deployment's available toolsets grouped by
// primary tag, each with its tools.
func (l *Lead) toolsetsText() string {
	groups := map[string][]*tool.Toolset{}
	for _, ts := range tool.All() {
		if !ts.IsAvailable(l.env) {
			continue
		}
		g := "Other"
		if len(ts.Tags) > 0 {
			g = ts.Tags[0]
		}
		groups[g] = append(groups[g], ts)
	}
	if len(groups) == 0 {
		return "No tools available"
	}
	names := make([]string, 0, len(groups))
	for g := range groups {
		names = append(names, g)
	}
	sort.Strings(names)
	var b strings.Builder
	b.WriteString("Available Toolsets by Category (enable by toolset name):\n\n")
	for _, g := range names {
		b.WriteString("#### " + g + "\n\n")
		for _, ts := range groups[g] {
			fmt.Fprintf(&b, "- **%s** (%s): %s", ts.Name, ts.Title, ts.Description)
			if ts.Wallet {
				b.WriteString(" [requires a team wallet]")
			}
			b.WriteString("\n")
			tools := append([]*tool.Tool(nil), ts.Tools...)
			sort.Slice(tools, func(i, j int) bool { return tools[i].Name < tools[j].Name })
			for _, t := range tools {
				fmt.Fprintf(&b, "  - `%s`: %s\n", t.Name, t.Description)
			}
		}
		b.WriteString("\n")
	}
	return strings.TrimRight(b.String(), "\n")
}
