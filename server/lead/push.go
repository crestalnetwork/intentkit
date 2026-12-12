package lead

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"charm.land/fantasy"
	"go.uber.org/zap"

	"github.com/crestalnetwork/intentkit/server/content"
	"github.com/crestalnetwork/intentkit/server/models"
)

// ErrWindowClosed is a push the platform refused because the user has
// not written recently (WeChat's reply window): expected, not an error.
var ErrWindowClosed = errors.New("reply window closed")

// pushTimeout bounds one push request.
const pushTimeout = 40 * time.Second

// Pusher sends proactive messages on a channel its service runs (the
// service knows which bot serves the team).
type Pusher interface {
	// Push sends text to the chat; sent is false (without error) when the
	// channel cannot push.
	Push(ctx context.Context, ch *models.TeamChannel, chatID, text string) (sent bool, err error)
}

// RegisterPusher routes pushes on a channel type to p. Register before
// serving.
func (l *Lead) RegisterPusher(channelType string, p Pusher) {
	l.pushers[channelType] = p
}

// pushTarget is a team's enabled push channel with the chat to push to.
type pushTarget struct {
	models.TeamChannel
	PushChatID string
}

// pushTargets loads the push targets of the teams that have one (an
// enabled default channel and a chat), in one query.
func (l *Lead) pushTargets(ctx context.Context, teamIDs []string) ([]pushTarget, error) {
	var rows []pushTarget
	err := l.env.DB.WithContext(ctx).Table("teams t").
		Select("c.*, t.default_channel_chat_id AS push_chat_id").
		Joins("JOIN team_channels c ON c.team_id = t.id AND c.channel_type = t.default_channel").
		Where("t.id IN ? AND t.default_channel_chat_id <> '' AND c.enabled", teamIDs).
		Scan(&rows).Error
	return rows, err
}

// PushToTeam sends text to the team's push target and records it in the
// lead's conversation of that chat. It reports whether the message was
// sent; failures are logged, never returned.
func (l *Lead) PushToTeam(ctx context.Context, teamID, text string) bool {
	targets, err := l.pushTargets(ctx, []string{teamID})
	if err != nil {
		l.log.Error("load push target", zap.String("team", teamID), zap.Error(err))
		return false
	}
	if len(targets) == 0 {
		return false
	}
	return l.push(ctx, &targets[0], text)
}

// push sends to one target, holding a process-wide push slot.
func (l *Lead) push(ctx context.Context, t *pushTarget, text string) bool {
	select {
	case l.pushSlots <- struct{}{}:
		defer func() { <-l.pushSlots }()
	case <-ctx.Done():
		return false
	}
	log := l.log.With(zap.String("team", t.TeamID), zap.String("channel", t.ChannelType))
	sendCtx, cancel := context.WithTimeout(ctx, pushTimeout)
	defer cancel()
	sent, err := l.send(sendCtx, &t.TeamChannel, t.PushChatID, text)
	switch {
	case errors.Is(err, ErrWindowClosed):
		log.Info("skipped push: reply window closed (user inactive)")
		return false
	case err != nil:
		log.Error("push failed", zap.Error(err))
		return false
	case !sent:
		return false
	}
	if err := l.recordPush(context.WithoutCancel(ctx), t.TeamID, t.ChannelType, t.PushChatID, text); err != nil {
		log.Warn("record pushed message", zap.Error(err))
	}
	log.Info("pushed message")
	return true
}

// send delivers text with the pusher the channel's service registered;
// sent is false (without error) when the channel cannot push (incomplete
// config, no service).
func (l *Lead) send(ctx context.Context, ch *models.TeamChannel, chatID, text string) (sent bool, err error) {
	if p := l.pushers[ch.ChannelType]; p != nil {
		return p.Push(ctx, ch, chatID, text)
	}
	l.log.Warn("no pusher for the channel", zap.String("team", ch.TeamID), zap.String("channel", ch.ChannelType))
	return false, nil
}

// recordPush saves a pushed message in the lead's conversation of the
// chat, and adds it to the model context when that thread exists (a new
// thread must not start with an assistant message).
func (l *Lead) recordPush(ctx context.Context, teamID, channelType, rawChatID, text string) error {
	chatID, err := ChannelChatID(channelType, teamID, rawChatID)
	if err != nil {
		return err
	}
	agentID := AgentID(teamID)
	thread := models.AuthorType(channelType)
	msg := &models.ChatMessage{AgentID: agentID, ChatID: chatID, UserID: &agentID, AuthorID: agentID,
		AuthorType: models.AuthorAgent, ThreadType: &thread, Message: text}
	if err := models.InsertChatMessage(ctx, l.env.DB, msg); err != nil {
		return err
	}
	var exists bool
	if err := l.env.DB.WithContext(ctx).Raw(`SELECT EXISTS (SELECT 1 FROM thread_messages
		WHERE agent_id = ? AND chat_id = ?)`, agentID, chatID).Scan(&exists).Error; err != nil || !exists {
		return err
	}
	return models.AppendThread(ctx, l.env.DB, agentID, chatID, fantasy.Message{
		Role: fantasy.MessageRoleAssistant, Content: []fantasy.MessagePart{fantasy.TextPart{Text: text}},
	})
}

// formatActivity renders an activity as a push message; a linked post
// becomes a public share link so off-platform readers can open it.
func (l *Lead) formatActivity(ctx context.Context, a *models.AgentActivity) string {
	name := a.AgentID
	var row struct{ Name *string }
	if err := l.env.DB.WithContext(ctx).Raw("SELECT name FROM agents WHERE id = ?", a.AgentID).Scan(&row).Error; err == nil &&
		row.Name != nil && *row.Name != "" {
		name = *row.Name
	}
	text := "[" + name + "] " + a.Text
	if a.Link != nil && *a.Link != "" {
		text += "\n" + *a.Link
	}
	if a.PostID != nil && *a.PostID != "" {
		base := strings.TrimRight(l.env.Config.AppBaseURL, "/")
		postURL := base + "/post/" + *a.PostID
		if link, err := content.CreateShareLink(ctx, l.env.DB, models.ShareTargetPost, *a.PostID, a.AgentID, "", ""); err != nil {
			l.log.Error("create post share link; falling back to direct URL", zap.String("post", *a.PostID), zap.Error(err))
		} else {
			postURL = base + "/share/" + link.ID
		}
		text += "\n" + postURL
	}
	return text
}

// PushActivity pushes a new activity to the channels of the teams it was
// fanned out to that have a push target. Set it as systools.ActivityHook.
func (l *Lead) PushActivity(ctx context.Context, a *models.AgentActivity, teams []string) {
	targets, err := l.pushTargets(ctx, teams)
	if err != nil {
		l.log.Error("load push targets", zap.String("activity", a.ID), zap.Error(err))
		return
	}
	if len(targets) == 0 {
		return
	}
	text := l.formatActivity(ctx, a)
	var wg sync.WaitGroup
	for i := range targets {
		wg.Go(func() { l.push(ctx, &targets[i], text) })
	}
	wg.Wait()
}
