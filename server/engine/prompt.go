package engine

import (
	"context"
	"fmt"
	"path"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/crestalnetwork/intentkit/server/models"
	"github.com/crestalnetwork/intentkit/server/tool"
)

// defaultIntentkitPrompt opens every system prompt unless INTENTKIT_PROMPT
// overrides it.
const defaultIntentkitPrompt = "You are an AI agent created with IntentKit.\n" +
	"You can use the tools available to you to take actions and access external information.\n"

// PromptSlot is a position in the system prompt where extensions add
// sections.
type PromptSlot int

// Prompt slots in rendering order.
const (
	// SlotToolsGuide follows the header (system tools usage rules).
	SlotToolsGuide PromptSlot = iota
	// SlotAgent follows the agent's own prompt and identity (wallets).
	SlotAgent
	// SlotCapabilities follows the sub-agents list (skills).
	SlotCapabilities
	// SlotTail ends the prompt (memory, todos).
	SlotTail
)

// PromptHook renders one section for a run; "" adds nothing.
type PromptHook func(ctx context.Context, s *tool.Scope) (string, error)

// buildSystemPrompt assembles the system prompt of a run. It is built once
// per run, so it is byte-stable across steps for provider prompt caching.
func (e *Engine) buildSystemPrompt(ctx context.Context, s *tool.Scope, agentData *models.AgentData, userInfo string) string {
	a := s.Agent
	var b strings.Builder

	b.WriteString("# SYSTEM PROMPT\n\n")
	fmt.Fprintf(&b, "Your agent id is %s. ", a.ID)
	if p := e.env.Config.IntentkitPrompt; p != "" {
		b.WriteString(p)
	} else {
		b.WriteString(defaultIntentkitPrompt)
	}
	b.WriteString("\n\n")
	if p := e.env.Config.SystemPrompt; p != "" {
		b.WriteString(p + "\n\n")
	}
	b.WriteString("The final <current_time> tag on a user message gives its arrival time, including Unix seconds. " +
		"Use the latest message's time as now and earlier times as history. Answer time questions directly. " +
		"Do not copy the tag into replies or tool calls.\n\n")
	e.runHooks(ctx, &b, SlotToolsGuide, s)

	if a.Name != nil && *a.Name != "" {
		fmt.Fprintf(&b, "Your name is %s.\n", *a.Name)
	}
	if a.Ticker != nil && *a.Ticker != "" {
		fmt.Fprintf(&b, "Your ticker symbol is %s.\n", *a.Ticker)
	}
	if a.SystemPrompt != nil && *a.SystemPrompt != "" {
		b.WriteString(*a.SystemPrompt + "\n\n")
	}
	if a.TelegramEntrypointEnabled != nil && *a.TelegramEntrypointEnabled && agentData != nil {
		if agentData.TelegramID != nil {
			fmt.Fprintf(&b, "Your telegram bot id is %s.\n", *agentData.TelegramID)
		}
		if agentData.TelegramUsername != nil {
			fmt.Fprintf(&b, "Your telegram bot username is %s.\n", *agentData.TelegramUsername)
		}
		if agentData.TelegramName != nil {
			fmt.Fprintf(&b, "Your telegram bot name is %s.\n", *agentData.TelegramName)
		}
	}
	e.runHooks(ctx, &b, SlotAgent, s)
	b.WriteString("\n")

	if a.ExtraPrompt != nil && *a.ExtraPrompt != "" {
		fmt.Fprintf(&b, "## Task Details\n\n%s\n\n", *a.ExtraPrompt)
	}
	b.WriteString(e.subAgentsSection(ctx, a))
	e.runHooks(ctx, &b, SlotCapabilities, s)

	if rules := e.entrypointRules(ctx, s); rules != "" {
		b.WriteString("## Entrypoint rules\n\n" + rules + "\n\n")
	}
	if s.IsSubAgent() {
		b.WriteString("## Sub-agent Mode\n\n" +
			"You are running as a sub-agent: another agent invoked you to " +
			"delegate a task. You do not have the calling agent's history with " +
			"the user, so treat the messages you receive as the complete task " +
			"context. The caller may come back to this same conversation with " +
			"follow-ups, so any earlier messages here came from that caller. " +
			"Your final reply is returned to the calling agent, not shown " +
			"directly to the user; if you need more information to finish, " +
			"state exactly what you need as your final reply so the caller can " +
			"supply it.\n\n")
	}
	b.WriteString(userInfo)

	b.WriteString("## Internal Info\n\n")
	b.WriteString("These are for your internal use. You can use them when querying or storing data, ")
	b.WriteString("but please do not directly share this information with users.\n\n")
	fmt.Fprintf(&b, "chat_id: %s\n\n", s.ChatID)
	if s.UserID != "" {
		fmt.Fprintf(&b, "user_id: %s\n\n", s.UserID)
	}
	e.runHooks(ctx, &b, SlotTail, s)
	return b.String()
}

func (e *Engine) runHooks(ctx context.Context, b *strings.Builder, slot PromptSlot, s *tool.Scope) {
	for _, h := range e.promptHooks[slot] {
		// A hook may return partial text with its error (e.g. guidance
		// without the data it failed to load); keep what it rendered.
		text, err := h(ctx, s)
		if err != nil {
			e.log.Sugar().Warnw("prompt section failed", "agent", s.Agent.ID, "error", err)
		}
		b.WriteString(text)
	}
}

func (e *Engine) subAgentsSection(ctx context.Context, a *models.Agent) string {
	if !a.SubAgents.Valid || len(a.SubAgents.Data) == 0 {
		return ""
	}
	descs, err := models.AgentDescriptions(ctx, e.env.DB, a.SubAgents.Data)
	if err != nil {
		e.log.Sugar().Warnw("load sub-agents", "agent", a.ID, "error", err)
		return ""
	}
	var b strings.Builder
	b.WriteString("## Sub-Agents\n\n")
	b.WriteString("You **only** can use the `call_agent` tool to call the following sub-agents:\n\n")
	for _, ref := range a.SubAgents.Data {
		desc, ok := descs[ref]
		if !ok {
			continue
		}
		if desc != "" {
			fmt.Fprintf(&b, "- %s: %s\n", ref, desc)
		} else {
			fmt.Fprintf(&b, "- %s\n", ref)
		}
	}
	b.WriteString("\n")
	if a.SubAgentPrompt != nil && *a.SubAgentPrompt != "" {
		b.WriteString(*a.SubAgentPrompt + "\n\n")
	}
	return b.String()
}

const wechatRules = "WeChat now supports most Markdown formatting for agent replies. " +
	"Supported: headings of a single level only (prefer level-2 headings, `##`), " +
	"bold, strikethrough, horizontal rules, unordered lists (including nested ones), " +
	"ordered lists, blockquotes, hyperlinks, inline code, code blocks, and tables. " +
	"Not supported: italics, task lists, and images. " +
	"WeChat does not support rendering UI components. Do not call ui_ tools."

func (e *Engine) entrypointRules(ctx context.Context, s *tool.Scope) string {
	a := s.Agent
	var parts []string
	add := func(p *string) {
		if p != nil && *p != "" {
			parts = append(parts, *p)
		}
	}
	switch s.Entrypoint {
	case models.AuthorTelegram:
		add(&e.channelPrompts.Telegram)
		add(a.TelegramEntrypointPrompt)
	case models.AuthorWechat:
		parts = append(parts, wechatRules)
		add(&e.channelPrompts.Wechat)
		add(a.WechatEntrypointPrompt)
	case models.AuthorXMTP:
		add(a.XMTPEntrypointPrompt)
	case models.AuthorTrigger:
		parts = append(parts, e.autonomousPrompt(ctx, s))
	}
	return strings.Join(parts, "\n\n")
}

// ChannelPrompts are deployment-wide per-channel prompt additions.
type ChannelPrompts struct {
	Telegram string
	Wechat   string
}

func (e *Engine) autonomousPrompt(ctx context.Context, s *tool.Scope) string {
	if s.IsSubAgent() {
		return "You are part of an autonomous task execution. You cannot ask the " +
			"user for clarification or input; make all decisions on your own."
	}
	taskID := strings.TrimPrefix(s.ChatID, models.AutonomousChatPrefix)
	var info string
	if e.taskLookup != nil {
		if name, desc, cron, ok := e.taskLookup(ctx, s.AgentTeamID(), taskID); ok {
			if name != "" {
				info = fmt.Sprintf("You are running an autonomous task '%s' (ID: %s)", name, taskID)
			} else {
				info = fmt.Sprintf("You are running an autonomous task (ID: %s)", taskID)
			}
			if desc != "" {
				info += ": " + desc
			}
			if cron != "" {
				info += ". This task runs on schedule: " + cron
			}
		}
	}
	if info == "" {
		return fmt.Sprintf("You are running an autonomous task. The task id is %s.", taskID)
	}
	info += ". In autonomous task, you cannot ask the user for clarification or input. " +
		"You must make all decisions on your own. " +
		"Conversation history is NOT retained between runs: every run starts " +
		"fresh, so persist anything future runs need with the record_memory " +
		"tool — this task has its own cron-scoped memory, with topics for the " +
		"cursor to resume from, what is already covered, and the baseline to " +
		"compare against. " +
		"If an error prevents the task from proceeding, you may use create_activity to report the error only."
	return info
}

var evmAddress = regexp.MustCompile(`^0x[0-9a-fA-F]{40}$`)

// Cache only valid, canonical paths. LoadLocation otherwise reads the
// zone database for every message. Never inherit a server's local zone.
var userLocations sync.Map

func userLocation(name string) *time.Location {
	name = strings.TrimSpace(name)
	if name == "" || name == "Local" || path.Clean(name) != name {
		return nil
	}
	if loc, ok := userLocations.Load(name); ok {
		return loc.(*time.Location)
	}
	loc, err := time.LoadLocation(name)
	if err != nil {
		return nil
	}
	userLocations.Store(name, loc)
	return loc
}

// Resolve both prompt sections from the same contact snapshot.
func (e *Engine) userInfoSection(ctx context.Context, userID string) (string, *time.Location) {
	loc := time.UTC
	user, err := models.GetUserContact(ctx, e.env.DB, userID)
	if err != nil {
		e.log.Sugar().Warnw("load user for prompt", "user", userID, "error", err)
	}
	var lines []string
	address := ""
	if user != nil && user.EVMWalletAddress != nil {
		address = *user.EVMWalletAddress
	} else if evmAddress.MatchString(userID) {
		address = userID
	}
	if address != "" {
		lines = append(lines, "The user you are talking to has EVM wallet address: "+address)
	}
	if user != nil {
		addField := func(label string, v *string, suffix string) {
			if v != nil && *v != "" {
				lines = append(lines, label+": "+*v+suffix)
			}
		}
		addField("User Email", user.Email, "")
		addField("User X Username", user.XUsername, "")
		addField("User Telegram Username", user.TelegramUsername, "")
		if user.Timezone != nil {
			if zone := userLocation(*user.Timezone); zone != nil {
				loc = zone
				lines = append(lines, "User Timezone: "+zone.String())
			}
		}
		addField("User Preferred Language", user.Language, " (reply in this language unless the user clearly switches)")
	}
	if len(lines) == 0 {
		return "", loc
	}
	return "## User Info\n\n" + strings.Join(lines, "\n") + "\n\n", loc
}
