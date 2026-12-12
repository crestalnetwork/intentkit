package wechat

import (
	"context"
	"time"

	"go.uber.org/zap"

	"github.com/crestalnetwork/intentkit/server/channels"
	"github.com/crestalnetwork/intentkit/server/lead"
	"github.com/crestalnetwork/intentkit/server/models"
)

// iLink only lets a bot message a user within a day of their last
// message. Shortly before the push target's window closes, the lead writes
// to them (lead.BuildExpiringPrompt asks it to explain the limit), so a
// reply keeps proactive messages flowing.
const (
	sessionWindow = 24 * time.Hour
	warnBefore    = 30 * time.Minute
	scanInterval  = time.Minute
)

// sessionKey holds the window in the channel data.
const sessionKey = "wechat_session"

// session is the push target's reply window: who and when they last
// wrote, and whether the notice went out (a new message starts a new
// session).
type session struct {
	User              string `json:"user"`
	LastUserMessageAt int64  `json:"last_user_message_at"`
	Warned            bool   `json:"warned,omitempty"`
}

// noticeExpiring sends the notice for every window due whose user is still
// the push target, among the teams this instance polls: their messages
// queue here, so the notice runs after (not alongside) them. Claiming a
// window is one guarded update, so one notice goes out even when a poller
// moves between scans.
func (s *Service) noticeExpiring(ctx context.Context) {
	var owned []string
	for _, team := range s.teams() {
		if s.pollers.Running(team) {
			owned = append(owned, team)
		}
	}
	if len(owned) == 0 {
		return
	}
	now := time.Now()
	var due []struct {
		TeamID, Target, Token string
		Last                  int64
	}
	if err := s.env.DB.WithContext(ctx).Raw(`SELECT d.team_id, t.default_channel_chat_id AS target,
			COALESCE(d.data->>'context_token', '') AS token, (d.data->'wechat_session'->>'last_user_message_at')::bigint AS last
		FROM team_channel_data d
		JOIN team_channels c ON c.team_id = d.team_id AND c.channel_type = d.channel_type AND c.enabled
		JOIN teams t ON t.id = d.team_id AND t.default_channel = d.channel_type
			AND t.default_channel_chat_id = d.data->'wechat_session'->>'user'
		WHERE d.channel_type = ? AND d.team_id IN ? AND jsonb_typeof(d.data->'wechat_session') = 'object'
			AND d.data->'wechat_session'->'warned' IS NULL AND d.data->>'context_token' <> ''
			AND (d.data->'wechat_session'->>'last_user_message_at')::bigint BETWEEN ? AND ?`,
		models.ChannelWechat, owned, now.Add(-sessionWindow).UnixMilli()+1, now.Add(warnBefore-sessionWindow).UnixMilli()).
		Scan(&due).Error; err != nil {
		s.log.Error("scan WeChat reply windows", zap.Error(err))
		return
	}
	for _, d := range due {
		e := s.entry(d.TeamID)
		if e == nil {
			continue
		}
		res := s.env.DB.WithContext(ctx).Exec(`UPDATE team_channel_data
			SET data = jsonb_set(data, '{wechat_session,warned}', 'true')
			WHERE team_id = ? AND channel_type = ? AND data->'wechat_session'->'warned' IS NULL
				AND (data->'wechat_session'->>'last_user_message_at')::bigint = ?`,
			d.TeamID, models.ChannelWechat, d.Last)
		switch {
		case res.Error != nil:
			s.log.Error("claim WeChat window notice", zap.String("team", d.TeamID), zap.Error(res.Error))
		case res.RowsAffected == 1:
			s.notice(e, d.Target, d.Token)
		}
	}
}

// notice runs the lead on the expiring-window trigger and sends its
// message to the push target, after the chat's queued messages.
func (s *Service) notice(e *entry, target, token string) {
	s.log.Info("sending WeChat window notice", zap.String("team", e.team))
	in := lead.ChannelInput{TeamID: e.team, ChannelType: models.ChannelWechat, ChannelUserID: target, ChatID: target,
		SystemTrigger: lead.WechatSessionExpiring}
	if !s.queue.Push(e.team+":"+target, func() {
		channels.RunLead(context.Background(), s.eng, s.lead, s.log, in, &sender{s: s, e: e, to: target, context: token})
	}) {
		s.log.Warn("WeChat chat backlog full; window notice dropped", zap.String("team", e.team))
	}
}
