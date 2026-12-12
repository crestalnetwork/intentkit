package lead

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/hack-fan/x/xerr"
	"go.uber.org/zap"
	"gorm.io/gorm"

	"github.com/crestalnetwork/intentkit/server/autonomous"
	"github.com/crestalnetwork/intentkit/server/engine"
	"github.com/crestalnetwork/intentkit/server/models"
	"github.com/crestalnetwork/intentkit/server/users"
)

// WechatSessionExpiring is the system trigger the WeChat bot sends shortly
// before the user's 24-hour reply window closes (shared with
// integrations/wechat/bot/session_timer.go).
const WechatSessionExpiring = "wechat_session_expiring"

// ChannelInput is a channel bot's request to run the team lead.
type ChannelInput struct {
	TeamID        string              `json:"team_id"`
	ChannelType   string              `json:"channel_type"`
	ChannelUserID string              `json:"channel_user_id"`
	ChatID        string              `json:"chat_id"`
	Message       string              `json:"message"`
	Attachments   []models.Attachment `json:"attachments"`
	// SystemTrigger asks the lead to handle a system event instead of a
	// user message: the message is replaced by a synthesized prompt and
	// saved as a trigger (hidden like autonomous task triggers).
	SystemTrigger string `json:"system_trigger"`
}

// ResolveChannelMessage maps a channel user to a platform user and builds
// the lead's input message. An unknown channel user is bound to the team
// owner (the single-member team assumption the Python service made).
// Membership is checked when the run is prepared (Lead.LeadRequest).
func ResolveChannelMessage(ctx context.Context, db *gorm.DB, log *zap.Logger, in ChannelInput) (string, models.ChatMessage, error) {
	if _, ok := channelSpecs[in.ChannelType]; !ok {
		return "", models.ChatMessage{}, xerr.New(http.StatusBadRequest, "BadRequest", "Unsupported channel type: "+in.ChannelType)
	}
	column := in.ChannelType + "_id" // the users column binding the identity
	var userID string
	if err := db.WithContext(ctx).Raw("SELECT id FROM users WHERE "+column+" = ? ORDER BY id LIMIT 1", in.ChannelUserID).
		Scan(&userID).Error; err != nil {
		return "", models.ChatMessage{}, err
	}
	if userID == "" {
		owner, err := models.TeamOwner(ctx, db, in.TeamID)
		switch {
		case err == nil:
			if _, err := users.Patch(ctx, db, owner, map[string]any{column: in.ChannelUserID}); err != nil {
				return "", models.ChatMessage{}, err
			}
			userID = owner
		case errors.Is(err, models.ErrNotFound):
			userID = in.ChannelUserID
		default:
			return "", models.ChatMessage{}, err
		}
	}

	text := in.Message
	author := models.AuthorType(in.ChannelType)
	saved := author
	if in.SystemTrigger != "" {
		if in.SystemTrigger != WechatSessionExpiring {
			return "", models.ChatMessage{}, xerr.New(http.StatusBadRequest, "BadRequest", "Unknown system_trigger: "+in.SystemTrigger)
		}
		text = BuildExpiringPrompt(ctx, db, log, in.TeamID)
		saved = models.AuthorTrigger
	}
	chatID, err := ChannelChatID(in.ChannelType, in.TeamID, in.ChatID)
	if err != nil {
		return "", models.ChatMessage{}, err
	}
	msg := models.ChatMessage{
		ID:         models.NewID(),
		AgentID:    AgentID(in.TeamID),
		ChatID:     chatID,
		UserID:     &userID,
		AuthorID:   userID,
		AuthorType: saved,
		ThreadType: &author,
		Message:    text,
	}
	if len(in.Attachments) > 0 {
		msg.Attachments = models.NewJSONB(in.Attachments)
	}
	return userID, msg, nil
}

// ChannelRequest prepares the lead's run on a channel bot's message.
func (l *Lead) ChannelRequest(ctx context.Context, in ChannelInput) (engine.Request, error) {
	userID, msg, err := ResolveChannelMessage(ctx, l.env.DB, l.log, in)
	if err != nil {
		return engine.Request{}, err
	}
	return l.LeadRequest(ctx, in.TeamID, userID, engine.Request{Message: msg, TeamID: in.TeamID})
}

// BuildExpiringPrompt is the trigger prompt asking the lead to warn the
// user that the WeChat reply window is about to close, with the team's
// status. Status collection is best effort.
func BuildExpiringPrompt(ctx context.Context, db *gorm.DB, log *zap.Logger, teamID string) string {
	return "System event: the user has not interacted with you on WeChat for almost 24 hours. " +
		"In about 30 minutes the window closes and you will no longer be able to message them " +
		"proactively. Write a WeChat message to the user directly, in your own voice and in the " +
		"language the user uses with you, that:\n" +
		"1) briefly explains that WeChat limits proactive messages to a 1-day window, which is " +
		"about to expire;\n" +
		"2) tells them that replying with any message or giving you a new task keeps the " +
		"notifications coming;\n" +
		"3) includes a short status of each agent and of the unfinished tasks.\n\n" +
		"Your reply is sent to the user as is: no preamble, greeting framing, or markdown.\n\n" +
		"Current team status:\n" + teamStatus(ctx, db, log, teamID)
}

func teamStatus(ctx context.Context, db *gorm.DB, log *zap.Logger, teamID string) string {
	list, err := TeamAgents(ctx, db, teamID)
	if err != nil {
		log.Warn("wechat session notice: list team agents", zap.Error(err))
		return "(agent status is unavailable right now)"
	}
	tasks, err := autonomous.List(ctx, db, teamID)
	if err != nil {
		log.Warn("wechat session notice: list autonomous tasks", zap.String("team", teamID), zap.Error(err))
		tasks = nil
	}
	var enabled []string
	for _, t := range tasks {
		if !t.Enabled {
			continue
		}
		name := t.ID
		if t.Name != nil && *t.Name != "" {
			name = *t.Name
		}
		enabled = append(enabled, fmt.Sprintf("%s (cron=%s)", name, t.Cron))
	}
	var lines []string
	if len(list) > 0 {
		names := make([]string, len(list))
		for i := range list {
			names[i] = list[i].DisplayName()
		}
		lines = append(lines, "Team agents: "+strings.Join(names, ", "))
	} else {
		lines = append(lines, "The team has no agents yet.")
	}
	if len(enabled) > 0 {
		lines = append(lines, fmt.Sprintf("%d active autonomous task(s): %s", len(enabled), strings.Join(enabled, "; ")))
	} else {
		lines = append(lines, "No autonomous tasks are enabled.")
	}
	return strings.Join(lines, "\n")
}
