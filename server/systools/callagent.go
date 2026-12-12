package systools

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/crestalnetwork/intentkit/server/models"
	"github.com/crestalnetwork/intentkit/server/tool"
)

// MaxCallDepth bounds nested call_agent invocations.
const MaxCallDepth = 5

// ChatIDFieldDescription is the resume rule shared with the lead's caller.
const ChatIDFieldDescription = "Optional chat_id returned by an earlier call to the SAME agent (not your " +
	"own chat_id). Pass it to continue that conversation: the agent keeps its " +
	"history from the earlier calls, so send only the follow-up. Media is not " +
	"forwarded again when continuing — pass attachments explicitly for new " +
	"media. Omit it to start a fresh conversation with no history."

// ChatIDResultHint tells the model how to use the returned chat_id.
const ChatIDResultHint = "Each result ends with a chat_id: pass it back to continue that " +
	"conversation with the same agent, or omit it to start a new one."

// AttachmentRef references media to forward to another agent.
type AttachmentRef struct {
	Type string `json:"type" enum:"image,audio,video,file" description:"Attachment type: image, audio, video, or file"`
	URL  string `json:"url" description:"URL of the attachment"`
}

type callAgentInput struct {
	AgentID     string          `json:"agent_id" description:"Target agent ID or slug"`
	Message     string          `json:"message" description:"Message to send"`
	Attachments []AttachmentRef `json:"attachments,omitempty" description:"Optional attachments (images, audio, videos, files) to forward to the target agent. Use when delegating tasks that need media from previous messages."`
	ChatID      string          `json:"chat_id,omitempty" description:"Optional chat_id returned by an earlier call to the SAME agent (not your own chat_id). Pass it to continue that conversation: the agent keeps its history from the earlier calls, so send only the follow-up. Media is not forwarded again when continuing — pass attachments explicitly for new media. Omit it to start a fresh conversation with no history."`
}

var callAgent = tool.New(tool.Spec{
	Name:        "call_agent",
	Title:       "Call Agent",
	Description: "Delegate a task to another agent by sending it a message and receiving its response. " + ChatIDResultHint,
	Parallel:    true,
}, func(ctx context.Context, in callAgentInput) (tool.Result, error) {
	s := tool.ScopeFrom(ctx)
	target, err := models.GetAgentByIDOrSlug(ctx, s.Env.DB, in.AgentID)
	if errors.Is(err, models.ErrNotFound) {
		return tool.Result{}, fmt.Errorf("agent '%s' not found", in.AgentID)
	}
	if err != nil {
		return tool.Result{}, err
	}
	allowed := s.Agent.SubAgents.Data
	if !slices.Contains(allowed, in.AgentID) && !slices.Contains(allowed, target.ID) &&
		(target.Slug == nil || !slices.Contains(allowed, *target.Slug)) {
		return tool.Result{}, fmt.Errorf("agent '%s' is not one of your sub-agents", in.AgentID)
	}
	// Configs may predate visibility changes: another team's agent must be
	// public (and live) to be called.
	sameTeam := target.TeamID != nil && s.Agent.TeamID != nil && *target.TeamID == *s.Agent.TeamID
	if target.ArchivedAt != nil || !sameTeam && !target.IsPublic() {
		return tool.Result{}, fmt.Errorf("agent '%s' not found", in.AgentID)
	}
	return CallAgent(ctx, target.ID, in.Message, in.Attachments, in.ChatID)
})

// CallAgent runs a sub-agent call with the shared checks (depth, thread
// ownership, attachment forwarding) and formats the result. Callers check
// that the target is allowed.
func CallAgent(ctx context.Context, targetID, message string, refs []AttachmentRef, chatID string) (tool.Result, error) {
	s := tool.ScopeFrom(ctx)
	if s.Caller == nil {
		return tool.Result{}, errors.New("agent calls are not available in this context")
	}
	if s.CallDepth >= MaxCallDepth {
		return tool.Result{}, fmt.Errorf("maximum call_agent recursion depth (%d) exceeded; complete the task yourself instead of delegating further", MaxCallDepth)
	}
	resumed := chatID != ""
	chatID, err := resolveCallChatID(ctx, s, targetID, chatID)
	if err != nil {
		return tool.Result{}, err
	}
	var atts []models.Attachment
	switch {
	case len(refs) > 0:
		for _, r := range refs {
			u := r.URL
			atts = append(atts, models.Attachment{Type: r.Type, URL: &u})
		}
	case !resumed:
		// A fresh call forwards this turn's inbound media; a resumed one
		// already has it in its history.
		atts = s.StartAttachments
	}
	out, err := s.Caller.CallAgent(ctx, tool.CallRequest{AgentID: targetID, ChatID: chatID, Message: message, Attachments: atts})
	suffix := fmt.Sprintf("\n\n[chat_id: %s]", chatID)
	if err != nil {
		if ctx.Err() != nil {
			return tool.Result{}, ctx.Err()
		}
		return tool.Result{}, fmt.Errorf("agent '%s' did not finish: %v%s", targetID, err, suffix)
	}
	var all []models.Attachment
	for _, m := range out {
		all = append(all, m.Attachments.Data...)
	}
	if len(out) == 0 {
		return tool.Result{}, fmt.Errorf("no response received from agent '%s'%s", targetID, suffix)
	}
	last := out[len(out)-1]
	switch last.AuthorType {
	case models.AuthorAgent:
		return tool.Result{Text: last.Message + RenderAttachmentsAwareness(all) + suffix, Attachments: all}, nil
	case models.AuthorSystem:
		et := ""
		if last.ErrorType != nil {
			et = string(*last.ErrorType)
		}
		return tool.Result{}, fmt.Errorf("agent '%s' returned a system error (error_type: %s): %s%s", targetID, et, last.Message, suffix)
	}
	return tool.Result{}, fmt.Errorf("agent '%s' did not return an agent response. Last message type: %s%s", targetID, last.AuthorType, suffix)
}

// resolveCallChatID returns a fresh thread id, or validates a resumed one:
// it must be a call thread this agent opened with the target for the same
// user. Unknown and foreign threads get the same error.
func resolveCallChatID(ctx context.Context, s *tool.Scope, targetID, chatID string) (string, error) {
	if chatID == "" {
		return models.CallChatPrefix + models.NewID(), nil
	}
	refuse := fmt.Errorf("chat_id '%s' is not a conversation you started with agent '%s'", chatID, targetID)
	if !strings.HasPrefix(chatID, models.CallChatPrefix) {
		return "", refuse
	}
	first, err := models.FirstThreadMessage(ctx, s.Env.DB, targetID, chatID)
	if err != nil {
		return "", err
	}
	if first == nil || first.AuthorType != models.AuthorInternal || first.AuthorID != s.Agent.ID {
		return "", refuse
	}
	uid := ""
	if first.UserID != nil {
		uid = *first.UserID
	}
	if uid != s.UserID {
		return "", refuse
	}
	return chatID, nil
}

// RenderAttachmentsAwareness tells the calling model which attachments the
// sub-agent already delivered to the user, so it does not resend them.
func RenderAttachmentsAwareness(atts []models.Attachment) string {
	if len(atts) == 0 {
		return ""
	}
	lines := []string{"", "---", "",
		"The following attachments have already been sent to the user. " +
			"They are listed here for your awareness only — do not resend or " +
			"re-describe them to the user.", ""}
	for i, a := range atts {
		var frags []string
		if a.LeadText != nil && *a.LeadText != "" {
			frags = append(frags, fmt.Sprintf("lead_text=%q", *a.LeadText))
		}
		url := ""
		if a.URL != nil {
			url = *a.URL
		}
		switch a.Type {
		case models.AttachmentImage, models.AttachmentAudio, models.AttachmentVideo, models.AttachmentFile, models.AttachmentLink:
			if url != "" {
				frags = append(frags, "url="+url)
			}
		case models.AttachmentCard:
			for _, k := range []string{"title", "description", "label", "image_url"} {
				if v, ok := a.JSON[k].(string); ok && v != "" {
					frags = append(frags, fmt.Sprintf("%s=%q", k, v))
				}
			}
			if url != "" {
				frags = append(frags, "url="+url)
			}
		case models.AttachmentChoice:
			keys := make([]string, 0, len(a.JSON))
			for k := range a.JSON {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			var opts []string
			for _, k := range keys {
				if m, ok := a.JSON[k].(map[string]any); ok {
					opts = append(opts, fmt.Sprintf("%s=%q", k, m["title"]))
				}
			}
			if len(opts) > 0 {
				frags = append(frags, "options=["+strings.Join(opts, ", ")+"]")
			}
		}
		body := "(no details)"
		if len(frags) > 0 {
			body = strings.Join(frags, " | ")
		}
		lines = append(lines, fmt.Sprintf("%d. [%s] %s", i+1, a.Type, body))
	}
	return strings.Join(lines, "\n")
}
