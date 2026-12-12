// Package wechat runs the WeChat channel: each team's own bot account
// (logged in by QR code) on the iLink bot API. iLink only long-polls, so
// one instance per account polls under a lease, resuming from the cursor
// saved in the database; any instance can send.
package wechat

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"go.uber.org/zap"

	"github.com/crestalnetwork/intentkit/server/channels"
	"github.com/crestalnetwork/intentkit/server/engine"
	"github.com/crestalnetwork/intentkit/server/lead"
	"github.com/crestalnetwork/intentkit/server/models"
	"github.com/crestalnetwork/intentkit/server/secret"
	"github.com/crestalnetwork/intentkit/server/tool"
)

// Options configure the service.
type Options struct {
	Env    *tool.Env
	Engine *engine.Engine
	Lead   channels.Lead
	// CDN overrides the media CDN base URL (tests).
	CDN string
}

// Service owns the WeChat bots of this instance.
type Service struct {
	env     *tool.Env
	eng     *engine.Engine
	lead    channels.Lead
	log     *zap.Logger
	cdn     string
	pollers *channels.Pollers
	queue   channels.Queue
	cache   *channels.Cache

	mu   sync.Mutex
	bots map[string]*entry // by team id
	// unreadable holds the sealed tokens already reported as unopenable.
	unreadable sync.Map
}

var (
	_ channels.Service = (*Service)(nil)
	_ lead.Pusher      = (*Service)(nil)
)

// entry is a team's bot.
type entry struct {
	team string
	c    *client

	mu      sync.Mutex
	target  string            // the team's push target, when on WeChat
	tickets map[string]string // typing tickets by user
}

// New returns the service; Run starts it.
func New(o Options) *Service {
	s := &Service{
		env:  o.Env,
		eng:  o.Engine,
		lead: o.Lead,
		log:  o.Env.Log.Named("wechat"),
		cdn:  cmp.Or(o.CDN, cdnBase),
		bots: map[string]*entry{},
	}
	s.pollers = channels.NewPollers(o.Env.Redis, "wechat", leaseTTL, s.log, s.poll)
	s.queue.Log = s.log
	s.cache = channels.NewCache(o.Env.Redis)
	return s
}

const (
	syncInterval = 10 * time.Second
	leaseTTL     = 30 * time.Second
)

// Webhooks implements channels.Service: iLink has none.
func (s *Service) Webhooks() map[string]http.HandlerFunc { return nil }

// Run syncs bots with the database until ctx ends, then stops the pollers
// and waits for in-flight messages.
func (s *Service) Run(ctx context.Context) {
	s.sync(ctx)
	syncTick, scanTick := time.NewTicker(syncInterval), time.NewTicker(scanInterval)
	defer syncTick.Stop()
	defer scanTick.Stop()
	for {
		select {
		case <-ctx.Done():
			s.pollers.Close()
			s.queue.Wait()
			return
		case <-syncTick.C:
			s.sync(ctx)
		case <-scanTick.C:
			s.noticeExpiring(ctx)
		}
	}
}

func (s *Service) teams() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Collect(maps.Keys(s.bots))
}

func (s *Service) entry(team string) *entry {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.bots[team]
}

// sync makes the bot set match the enabled WeChat channels (refreshing
// their push targets): changed or removed accounts stop polling, and
// accounts without a poller here try to take theirs.
func (s *Service) sync(ctx context.Context) {
	var rows []struct {
		TeamID, Base, BotID, Target string
		Token                       secret.Sealed
	}
	if err := s.env.DB.WithContext(ctx).Raw(`SELECT c.team_id, c.config->>'bot_token' AS token,
			c.config->>'baseurl' AS base, COALESCE(c.config->>'ilink_bot_id', '') AS bot_id,
			CASE WHEN t.default_channel = c.channel_type THEN COALESCE(t.default_channel_chat_id, '') ELSE '' END AS target
		FROM team_channels c JOIN teams t ON t.id = c.team_id
		WHERE c.channel_type = ? AND c.enabled AND c.config->>'bot_token' <> '' AND c.config->>'baseurl' <> ''
		ORDER BY c.team_id`,
		models.ChannelWechat).Scan(&rows).Error; err != nil {
		s.log.Error("load WeChat channels", zap.Error(err))
		return
	}
	s.mu.Lock()
	want := make(map[string]bool, len(rows))
	logins := make(map[string]string, len(rows))
	for _, r := range rows {
		token, err := r.Token.Open()
		if err != nil {
			if _, seen := s.unreadable.LoadOrStore(r.Token, true); !seen {
				s.log.Error("open WeChat bot token", zap.String("team", r.TeamID), zap.Error(err))
			}
			continue
		}
		a := account{token: token, base: strings.TrimRight(r.Base, "/"), botID: r.BotID}
		// One login polled twice would split its messages: the first team
		// keeps it.
		if first, dup := logins[a.login()]; dup {
			s.log.Warn("WeChat login used by two teams; serving the first", zap.String("team", r.TeamID), zap.String("kept", first))
			continue
		}
		logins[a.login()] = r.TeamID
		want[r.TeamID] = true
		e := s.bots[r.TeamID]
		if e != nil && e.c.account != a {
			s.pollers.Stop(r.TeamID)
			s.log.Info("WeChat bot login changed", zap.String("team", r.TeamID))
			e = nil
		}
		if e == nil {
			e = &entry{team: r.TeamID, c: &client{account: a, http: s.env.Guarded}, tickets: map[string]string{}}
			s.bots[r.TeamID] = e
		}
		e.setTarget(r.Target)
	}
	for team := range s.bots {
		if !want[team] {
			delete(s.bots, team)
			s.pollers.Stop(team)
			s.log.Info("WeChat bot stopped", zap.String("team", team))
		}
	}
	s.mu.Unlock()
	s.pollers.Start(ctx, s.teams())
}

// poll long-polls a team's account while this instance holds its lease.
// The cursor is saved after each batch with messages, so the next owner
// (after a restart or a crash) resumes where this one stopped.
func (s *Service) poll(ctx context.Context, team string) {
	e := s.entry(team)
	if e == nil {
		return
	}
	s.log.Info("WeChat bot polling", zap.String("team", team))
	buf := s.loadCursor(ctx, e)
	retry := channels.Retry{Log: s.log, What: "WeChat getupdates"}
	for {
		msgs, next, err := e.c.getUpdates(ctx, buf)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			if !retry.Failed(ctx, err, 0, zap.String("team", team)) {
				return
			}
			continue
		}
		retry.Succeeded(zap.String("team", team))
		for i := range msgs {
			s.dispatch(ctx, e, msgs[i])
		}
		if next != "" && next != buf {
			buf = next
			if len(msgs) > 0 {
				s.saveCursor(ctx, e, buf)
			}
		}
	}
}

// The cursor is saved with a digest of the login it belongs to: a new
// login (even of the same account) starts over.
type cursor struct {
	Login string `json:"login"`
	Buf   string `json:"buf"`
}

func (a account) login() string {
	sum := sha256.Sum256([]byte(a.token))
	return hex.EncodeToString(sum[:8])
}

func (s *Service) loadCursor(ctx context.Context, e *entry) string {
	var c cursor
	if err := s.env.DB.WithContext(ctx).Raw(`SELECT data->'cursor'->>'login' AS login, data->'cursor'->>'buf' AS buf
		FROM team_channel_data WHERE team_id = ? AND channel_type = ? AND jsonb_typeof(data->'cursor') = 'object'`,
		e.team, models.ChannelWechat).Scan(&c).Error; err != nil {
		s.log.Warn("load WeChat cursor", zap.String("team", e.team), zap.Error(err))
	}
	if c.Login != e.c.login() {
		return ""
	}
	return c.Buf
}

func (s *Service) saveCursor(ctx context.Context, e *entry, buf string) {
	if err := models.MergeChannelData(ctx, s.env.DB, e.team, models.ChannelWechat, nil,
		map[string]any{"cursor": cursor{Login: e.c.login(), Buf: buf}}); err != nil {
		s.log.Warn("save WeChat cursor", zap.String("team", e.team), zap.Error(err))
	}
}

// Push implements lead.Pusher. iLink only delivers within the user's
// reply window, echoing the context token of their latest message.
func (s *Service) Push(ctx context.Context, ch *models.TeamChannel, chatID, text string) (bool, error) {
	a := accountOf(ch)
	if a.token == "" || a.base == "" {
		return false, nil
	}
	var token string
	if err := s.env.DB.WithContext(ctx).Raw(`SELECT COALESCE(data->>'context_token', '') FROM team_channel_data
		WHERE team_id = ? AND channel_type = ?`, ch.TeamID, models.ChannelWechat).Scan(&token).Error; err != nil {
		return false, err
	}
	if token == "" {
		s.log.Warn("no WeChat context token to push with (no message received yet)", zap.String("team", ch.TeamID))
		return false, nil
	}
	c := &client{account: a, http: s.env.Guarded}
	if err := c.sendText(ctx, chatID, token, s.rewriteLinks(text)); err != nil {
		var ie *ilinkError
		if errors.As(err, &ie) && ie.Ret == retWindowClosed {
			return false, lead.ErrWindowClosed
		}
		return false, err
	}
	return true, nil
}

// rewriteLinks swaps the app URL for the WeChat-safe domain in pushes.
func (s *Service) rewriteLinks(text string) string {
	cfg := s.env.Config
	if cfg.Channels.WechatBaseURL == "" || cfg.AppBaseURL == "" {
		return text
	}
	return strings.ReplaceAll(text, strings.TrimRight(cfg.AppBaseURL, "/"), strings.TrimRight(cfg.Channels.WechatBaseURL, "/"))
}

func (e *entry) getTarget() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.target
}

func (e *entry) setTarget(t string) {
	e.mu.Lock()
	e.target = t
	e.mu.Unlock()
}

// ticket returns the user's typing ticket, fetching it once.
func (e *entry) ticket(ctx context.Context, user, contextToken string) (string, error) {
	e.mu.Lock()
	t, ok := e.tickets[user]
	e.mu.Unlock()
	if ok {
		return t, nil
	}
	t, err := e.c.typingTicket(ctx, user, contextToken)
	if err != nil {
		return "", err
	}
	if t == "" {
		return "", errors.New("iLink returned no typing ticket")
	}
	e.mu.Lock()
	if len(e.tickets) >= 256 {
		clear(e.tickets)
	}
	e.tickets[user] = t
	e.mu.Unlock()
	return t, nil
}

func (e *entry) dropTicket(user string) {
	e.mu.Lock()
	delete(e.tickets, user)
	e.mu.Unlock()
}
