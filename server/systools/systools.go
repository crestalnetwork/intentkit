// Package systools implements the built-in tools every agent gets
// (current time, UI cards, todos, sub-agent calls, skills, posts and
// activities, web search, long-term memory) and the system prompt sections
// that go with them.
//
// Built-in tools are not toolsets: they are bound by agent configuration
// (sub_agents, skills, enable_post ...) and filtered per run by the scope's
// policy flags (team_only, interactive_only, needs_memory).
package systools

import (
	"github.com/crestalnetwork/intentkit/server/engine"
	"github.com/crestalnetwork/intentkit/server/tool"
)

// Tools returns the built-in tools for a run.
func Tools(s *tool.Scope) []*tool.Tool {
	a := s.Agent
	out := []*tool.Tool{currentTime, uiShowCard, uiAskUser, writeTodos, recordMemory, searchMemory}
	if a.SubAgents.Valid && len(a.SubAgents.Data) > 0 {
		out = append(out, callAgent)
	}
	if a.Skills.Valid && len(a.Skills.Data) > 0 {
		out = append(out, loadSkill)
	}
	if a.IsActivityEnabled() {
		out = append(out, createActivity, recentActivities)
	}
	if a.IsPostEnabled() {
		out = append(out, createPost, getPost, recentPosts)
	}
	if a.IsSearchInternet() {
		out = append(out, searchTools(s)...)
	}
	return out
}

// PromptHooks returns the prompt sections owned by the built-in tools.
func PromptHooks() map[engine.PromptSlot][]engine.PromptHook {
	return map[engine.PromptSlot][]engine.PromptHook{
		engine.SlotToolsGuide:   {toolsGuideSection},
		engine.SlotCapabilities: {skillsSection},
		engine.SlotTail:         {memorySection, todosSection},
	}
}
