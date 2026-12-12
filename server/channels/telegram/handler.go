package telegram

import (
	"cmp"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"
	"go.uber.org/zap"

	"github.com/crestalnetwork/intentkit/server/channels"
	"github.com/crestalnetwork/intentkit/server/engine"
	"github.com/crestalnetwork/intentkit/server/lead"
	"github.com/crestalnetwork/intentkit/server/models"
)

// inbound is a text a user sent to a bot: a message, or a button click
// (which acts as a message but is never a command).
type inbound struct {
	chat     chat
	from     user
	text     string
	callback bool
}

// dispatch takes an update unless the service is shutting down. A
// redelivered update (a slow webhook answer, a poller taking over after a
// crash) is dropped. A button click is answered at once (clearing its
// spinner); the input then waits behind earlier ones of the same chat, so
// a chat's messages run in order instead of colliding on the thread lock
// while other chats run in parallel.
func (s *Service) dispatch(ctx context.Context, e *entry, u *update) bool {
	s.gate.RLock()
	defer s.gate.RUnlock()
	if s.closed {
		return false
	}
	if s.cache.Once(ctx, "telegram:update:"+e.id+":"+itoa(u.UpdateID), time.Hour) {
		s.accept(e, u)
	}
	return true
}

func (s *Service) accept(e *entry, u *update) {
	var in inbound
	switch {
	case u.CallbackQuery != nil:
		q := u.CallbackQuery
		s.bg.Go(func() { _ = e.bot.answerCallbackQuery(context.Background(), q.ID) })
		if q.Message == nil {
			return // an inline-message callback has no chat to answer in
		}
		in = inbound{chat: q.Message.Chat, from: q.From, text: q.Data, callback: true}
	case u.Message != nil && u.Message.From != nil && !u.Message.From.IsBot:
		in = inbound{chat: u.Message.Chat, from: *u.Message.From, text: u.Message.Text}
	default:
		return
	}
	if strings.TrimSpace(in.text) == "" {
		return // media and service messages are not supported yet
	}
	if !s.queue.Push(e.id+":"+itoa(in.chat.ID), func() { s.handle(context.Background(), e, &in) }) {
		s.log.Warn("Telegram chat backlog full; message dropped", zap.String("bot", e.id), zap.Int64("chat", in.chat.ID))
	}
}

// handle routes an input to the bot's owner.
func (s *Service) handle(ctx context.Context, e *entry, in *inbound) {
	chatID := itoa(in.chat.ID)
	switch e.kind {
	case kindAgent:
		userID := cmp.Or(in.from.Username, itoa(in.from.ID))
		thread := models.AuthorTelegram
		s.deliver(ctx, e, in.chat.ID, engine.Request{Message: models.ChatMessage{
			AgentID: e.owner, ChatID: chatID, UserID: &userID, AuthorID: userID,
			AuthorType: models.AuthorTelegram, ThreadType: &thread, Message: in.text,
		}})
	case kindOfficial:
		if token, ok := bindCommand(in.text); ok && !in.callback {
			s.bind(ctx, e, in, token)
			return
		}
		var team string
		if err := s.env.DB.WithContext(ctx).Raw(`SELECT team_id FROM team_channel_chats WHERE channel_type = ? AND chat_id = ?`,
			models.ChannelTelegram, chatID).Scan(&team).Error; err != nil {
			s.log.Error("resolve Telegram chat team", zap.Error(err))
			return
		}
		if team != "" {
			s.runLead(ctx, e, team, in)
		}
	case kindTeam:
		ok, err := lead.IsTelegramWhitelisted(ctx, s.env.DB, e.owner, chatID)
		switch {
		case err != nil:
			s.log.Error("check Telegram whitelist", zap.Error(err))
		case ok:
			s.runLead(ctx, e, e.owner, in)
		case !in.callback:
			s.verify(ctx, e, in)
		}
	}
}

// runLead runs the team lead on a team chat; /default makes the chat the
// team's push target instead.
func (s *Service) runLead(ctx context.Context, e *entry, teamID string, in *inbound) {
	out := s.sender(e.bot, in.chat.ID)
	li := lead.ChannelInput{TeamID: teamID, ChannelType: models.ChannelTelegram,
		ChannelUserID: itoa(in.from.ID), ChatID: itoa(in.chat.ID), Message: in.text}
	if !in.callback && command(in.text) == channels.PushCommand {
		_ = channels.SetPushTarget(ctx, s.env.DB, s.log, li, out)
		return
	}
	channels.RunLead(ctx, s.eng, s.lead, s.log, li, out)
}

// deliver runs the request and sends its output to the chat.
func (s *Service) deliver(ctx context.Context, e *entry, chatID int64, req engine.Request) {
	channels.Run(ctx, s.eng, req, s.sender(e.bot, chatID), s.log)
}

func (s *Service) sender(b *bot, chatID int64) *sender {
	return &sender{b: b, chatID: chatID, fetch: s.env.Guarded}
}

// bind connects a chat to the team owning the deep-link token (the
// official bot's /start <token>).
func (s *Service) bind(ctx context.Context, e *entry, in *inbound, token string) {
	out := s.sender(e.bot, in.chat.ID)
	name := in.chat.name()
	team, ok, err := lead.BindChannelChat(ctx, s.env.DB, models.ChannelTelegram, itoa(in.chat.ID), &name, token)
	switch {
	case err != nil:
		s.log.Error("bind Telegram chat", zap.Error(err))
		_ = out.SendText(ctx, "Failed to connect this chat. Please try again.")
	case !ok:
		_ = out.SendText(ctx, "This connect link is invalid or expired.")
	default:
		s.log.Info("Telegram chat bound", zap.String("team", team), zap.Int64("chat", in.chat.ID))
		_ = out.SendText(ctx, "✅ This chat is now connected to your team.")
	}
}

var codePattern = regexp.MustCompile(`^\d{4}$`)

// verify checks a team bot's verification code from a chat not yet
// whitelisted; anything but a 4-digit code is ignored.
func (s *Service) verify(ctx context.Context, e *entry, in *inbound) {
	code := strings.TrimSpace(in.text)
	if !codePattern.MatchString(code) {
		return
	}
	out := s.sender(e.bot, in.chat.ID)
	key := e.owner + ":" + itoa(in.chat.ID)
	if s.attempts.blocked(ctx, key) {
		_ = out.SendText(ctx, "Too many failed attempts. Please try again in 10 minutes.")
		return
	}
	ok, err := lead.VerifyTelegramChat(ctx, s.env.DB, e.owner, itoa(in.chat.ID), in.chat.name(), code)
	switch {
	case err != nil:
		s.log.Error("verify Telegram chat", zap.String("team", e.owner), zap.Error(err))
	case ok:
		s.attempts.reset(ctx, key)
		s.log.Info("Telegram chat verified", zap.String("team", e.owner), zap.Int64("chat", in.chat.ID))
		_ = out.SendText(ctx, "Verified! This chat is now connected.")
	default:
		s.attempts.fail(ctx, key)
		_ = out.SendText(ctx, "Wrong verification code.")
	}
}

// command is the message's leading command without a @BotName suffix.
func command(text string) string {
	fields := strings.Fields(text)
	if len(fields) == 0 || !strings.HasPrefix(fields[0], "/") {
		return ""
	}
	cmd, _, _ := strings.Cut(fields[0], "@")
	return cmd
}

// bindCommand extracts the token of "/start <token>" (the deep-link
// payload) or "/bind <token>".
func bindCommand(text string) (string, bool) {
	fields := strings.Fields(text)
	if len(fields) < 2 {
		return "", false
	}
	if cmd := command(text); cmd == "/start" || cmd == "/bind" {
		return fields[1], true
	}
	return "", false
}

func decodeJSON(r *http.Request, v any) error {
	return json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(v)
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

// attempts limits wrong verification codes per chat: 3 per 10 minutes,
// counted in Redis (or in process without it).
type attempts struct {
	rdb   *redis.Client
	mu    sync.Mutex
	local map[string]attempt
}

type attempt struct {
	n     int
	until time.Time
}

const (
	maxAttempts   = 3
	attemptWindow = 10 * time.Minute
)

func attemptKey(key string) string { return "intentkit:telegram:verify:" + key }

func (a *attempts) blocked(ctx context.Context, key string) bool {
	if a.rdb != nil {
		n, err := a.rdb.Get(ctx, attemptKey(key)).Int()
		return err == nil && n >= maxAttempts
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	at := a.local[key]
	return at.n >= maxAttempts && time.Now().Before(at.until)
}

func (a *attempts) fail(ctx context.Context, key string) {
	if a.rdb != nil {
		pipe := a.rdb.Pipeline()
		pipe.Incr(ctx, attemptKey(key))
		pipe.Expire(ctx, attemptKey(key), attemptWindow)
		_, _ = pipe.Exec(ctx)
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	now := time.Now()
	at := a.local[key]
	if now.After(at.until) {
		at = attempt{}
	}
	a.local[key] = attempt{n: at.n + 1, until: now.Add(attemptWindow)}
	// Bound the map: drop expired entries now and then.
	if len(a.local) > 1024 {
		for k, v := range a.local {
			if now.After(v.until) {
				delete(a.local, k)
			}
		}
	}
}

func (a *attempts) reset(ctx context.Context, key string) {
	if a.rdb != nil {
		a.rdb.Del(ctx, attemptKey(key))
		return
	}
	a.mu.Lock()
	delete(a.local, key)
	a.mu.Unlock()
}
