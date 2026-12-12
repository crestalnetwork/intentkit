// Package telegram runs the Telegram channel: agents' own bots, and the
// team bots (one shared official bot, or each team's own bot in local
// deployments). Bots receive updates by webhook when the API has a public
// https URL, so every instance serves them; otherwise one instance per bot
// long-polls under a lease.
package telegram

import (
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"go.uber.org/zap"
	"golang.org/x/sync/errgroup"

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
	// APIBase overrides the Bot API endpoint (tests).
	APIBase string
}

// Service owns the bots of this instance.
type Service struct {
	env      *tool.Env
	eng      *engine.Engine
	lead     channels.Lead
	log      *zap.Logger
	apiBase  string
	hookBase string // "" when polling
	pollers  *channels.Pollers
	queue    channels.Queue
	cache    *channels.Cache
	attempts attempts
	bg       sync.WaitGroup // health checks, callback answers

	// gate orders starting background work against shutdown: work starts
	// under the read lock while open, so the waits see all of it.
	gate   sync.RWMutex
	closed bool

	mu   sync.RWMutex
	bots map[string]*entry // by bot id

	// warned holds the bad token configs already reported (sync only).
	warned map[string]bool
	// unreadable holds the sealed tokens already reported as unopenable.
	unreadable sync.Map
}

var (
	_ channels.Service = (*Service)(nil)
	_ lead.Pusher      = (*Service)(nil)
)

// kind is what a bot serves.
type kind int

const (
	kindAgent    kind = iota // an agent's own bot
	kindTeam                 // a team's own bot (local deployments)
	kindOfficial             // the shared bot of all teams
)

// desired is a bot the database asks for.
type desired struct {
	kind  kind
	owner string // agent or team id; empty for the official bot
	token string
}

// entry is a bot of this instance. Webhooks read only the immutable
// fields; the rest belongs to the sync goroutine (and its errgroups).
type entry struct {
	desired
	id     string // bot id, the token's prefix
	secret string // webhook secret token
	bot    *bot

	// Webhook mode: when this instance last claimed (or tried to claim)
	// the bot's registration, and not before when it failed.
	claimedAt time.Time
	retryAt   time.Time

	// Polling mode: unix nanos before which not to poll (a bad token).
	pollWait atomic.Int64
}

// New returns the service; Run starts it.
func New(o Options) *Service {
	s := &Service{
		env:      o.Env,
		eng:      o.Engine,
		lead:     o.Lead,
		log:      o.Env.Log.Named("telegram"),
		apiBase:  cmp.Or(o.APIBase, apiBase),
		attempts: attempts{rdb: o.Env.Redis, local: map[string]attempt{}},
		bots:     map[string]*entry{},
		warned:   map[string]bool{},
	}
	s.queue.Log = s.log
	s.cache = channels.NewCache(o.Env.Redis)
	s.pollers = channels.NewPollers(o.Env.Redis, "telegram-poll", leaseTTL, s.log, s.poll)
	if o.Env.Config.TelegramWebhooks() {
		s.hookBase = strings.TrimRight(o.Env.Config.APIBaseURL, "/") + webhookPrefix
	}
	return s
}

const (
	syncInterval   = 10 * time.Second
	leaseTTL       = 30 * time.Second
	healthInterval = 15 * time.Minute
	// registerTTL re-registers webhooks daily (identity refresh), and
	// whenever a claim is forgotten.
	registerTTL = 24 * time.Hour
)

// webhookPrefix is the route of the bots' webhooks before the bot id.
const webhookPrefix = "/telegram/webhook/"

// Webhooks implements channels.Service.
func (s *Service) Webhooks() map[string]http.HandlerFunc {
	return map[string]http.HandlerFunc{webhookPrefix + ":bot": s.Webhook}
}

// Run syncs bots with the database until ctx ends, then stops pollers
// and waits for in-flight updates.
func (s *Service) Run(ctx context.Context) {
	mode := "webhook"
	if s.hookBase == "" {
		mode = "polling"
	}
	s.log.Info("telegram channel started", zap.String("mode", mode))
	s.sync(ctx)
	tick := time.NewTicker(syncInterval)
	defer tick.Stop()
	lastHealth := time.Now()
	for {
		select {
		case <-ctx.Done():
			s.shutdown()
			return
		case <-tick.C:
			s.sync(ctx)
			// One instance checks per interval, off the sync goroutine.
			if s.hookBase != "" && time.Since(lastHealth) >= healthInterval {
				lastHealth = time.Now()
				if s.cache.Once(ctx, "telegram:health", healthInterval-time.Minute) {
					s.bg.Go(func() { s.checkWebhooks(ctx) })
				}
			}
		}
	}
}

// shutdown stops every poller at once (each confirms its last batch and
// releases its lease), then waits for in-flight work.
func (s *Service) shutdown() {
	s.gate.Lock()
	s.closed = true
	s.gate.Unlock()
	s.pollers.Close()
	s.queue.Wait()
	s.bg.Wait()
}

func (s *Service) entries() []*entry {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return slices.Collect(maps.Values(s.bots))
}

// loadWanted loads the bots the database asks for, agents first.
func (s *Service) loadWanted(ctx context.Context) ([]desired, error) {
	official := s.env.Config.Channels.TelegramTeamBotToken
	var rows []struct {
		Kind  kind
		Owner string
		Token secret.Sealed
	}
	err := s.env.DB.WithContext(ctx).Raw(`SELECT ?::int AS kind, id AS owner, telegram_config->>'token' AS token FROM agents
			WHERE telegram_entrypoint_enabled AND archived_at IS NULL AND telegram_config->>'token' <> ''
		UNION ALL
		SELECT ?::int, team_id, config->>'token' FROM team_channels
			WHERE ?::bool AND channel_type = ? AND enabled AND config->>'token' <> ''
		ORDER BY 1, 2`, kindAgent, kindTeam, official == "", models.ChannelTelegram).
		Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	all := make([]desired, 0, len(rows)+1)
	for _, r := range rows {
		token, err := r.Token.Open()
		if err != nil {
			if _, seen := s.unreadable.LoadOrStore(r.Token, true); !seen {
				s.log.Error("open Telegram bot token", zap.Int("kind", int(r.Kind)), zap.String("owner", r.Owner), zap.Error(err))
			}
			continue
		}
		all = append(all, desired{kind: r.Kind, owner: r.Owner, token: token})
	}
	if official != "" {
		all = append(all, desired{kind: kindOfficial, token: official})
	}
	return all, nil
}

// wanted keys the bots to run by bot id. A token used twice runs once,
// for the first owner (agents before teams). Sync goroutine only.
func (s *Service) wanted(ctx context.Context) (map[string]desired, error) {
	all, err := s.loadWanted(ctx)
	if err != nil {
		return nil, err
	}
	out := make(map[string]desired, len(all))
	for _, d := range all {
		id := botID(d.token)
		prev, dup := out[id]
		switch {
		case id == "":
			s.warnOnce(d, "invalid Telegram bot token", zap.String("owner", d.owner))
		case dup:
			s.warnOnce(d, "Telegram bot token used twice; running it once",
				zap.String("owner", d.owner), zap.String("kept", prev.owner))
		default:
			out[id] = d
		}
	}
	return out, nil
}

func (s *Service) warnOnce(d desired, msg string, fields ...zap.Field) {
	key := fmt.Sprint(d.kind, d.owner, webhookSecret(d.token), msg)
	if !s.warned[key] {
		s.warned[key] = true
		s.log.Warn(msg, fields...)
	}
}

// sync makes the bot set match the database: new bots serve webhooks at
// once (registration happens on one instance), dropped ones stop, and when
// polling, bots without a poller try to take theirs.
func (s *Service) sync(ctx context.Context) {
	want, err := s.wanted(ctx)
	if err != nil {
		s.log.Error("load Telegram bots", zap.Error(err))
		return
	}
	var drop []*entry
	s.mu.Lock()
	for id, e := range s.bots {
		if d, ok := want[id]; !ok || d != e.desired {
			delete(s.bots, id)
			drop = append(drop, e)
		}
	}
	for id, d := range want {
		if _, ok := s.bots[id]; !ok {
			s.bots[id] = &entry{desired: d, id: id, secret: webhookSecret(d.token),
				bot: &bot{token: d.token, base: s.apiBase, http: s.env.HTTP}}
		}
	}
	s.mu.Unlock()

	for _, e := range drop {
		s.pollers.Stop(e.id)
		if _, still := want[e.id]; !still && s.hookBase != "" && s.cache.Once(ctx, "telegram:unhook:"+e.secret, time.Minute) {
			// Stop deliveries for a bot nobody serves any more, and let a
			// later re-enable register it again.
			if err := e.bot.deleteWebhook(ctx); err != nil {
				s.log.Warn("delete Telegram webhook", zap.String("bot", e.id), zap.Error(err))
			}
			s.cache.Forget(ctx, registerKey(e))
		}
		s.log.Info("Telegram bot stopped", zap.String("bot", e.id), zap.String("owner", e.owner))
	}

	if s.hookBase != "" {
		s.register(ctx)
	} else {
		s.startPollers(ctx)
	}
}

// registerKey claims a bot's registration for its owner (a token moved to
// another owner registers again, recording the new owner's identity).
func registerKey(e *entry) string {
	return fmt.Sprintf("telegram:register:%d:%s:%s", e.kind, e.owner, e.secret)
}

// register points new bots' webhooks at this API and records their
// identity, on the one instance that claims each bot; claims expire daily,
// refreshing both.
func (s *Service) register(ctx context.Context) {
	now := time.Now()
	var g errgroup.Group
	g.SetLimit(8)
	for _, e := range s.entries() {
		if now.Sub(e.claimedAt) < registerTTL || now.Before(e.retryAt) {
			continue
		}
		e.claimedAt = now
		if !s.cache.Once(ctx, registerKey(e), registerTTL) {
			continue // another instance registers it
		}
		g.Go(func() error {
			err := s.identify(ctx, e)
			if err == nil {
				err = e.bot.setWebhook(ctx, s.hookBase+e.id, e.secret)
			}
			if err != nil {
				s.log.Error("register Telegram bot", zap.String("bot", e.id), zap.String("owner", e.owner), zap.Error(err))
				s.cache.Forget(ctx, registerKey(e))
				e.claimedAt, e.retryAt = time.Time{}, time.Now().Add(retryDelay(err))
			}
			return nil
		})
	}
	_ = g.Wait()
}

// identify records the bot's identity on its owner.
func (s *Service) identify(ctx context.Context, e *entry) error {
	me, err := e.bot.getMe(ctx)
	if err != nil {
		var ae *apiError
		if e.kind == kindTeam && errors.As(err, &ae) {
			_ = lead.SetTelegramStatus(ctx, s.env.DB, e.owner, "error", ae.Description)
		}
		return err
	}
	switch e.kind {
	case kindAgent:
		err = models.SaveTelegramIdentity(ctx, s.env.DB, e.owner, e.id, me.Username, me.fullName())
	case kindTeam:
		err = lead.MarkTelegramListening(ctx, s.env.DB, e.owner, e.id, me.Username, me.fullName())
	}
	if err != nil {
		s.log.Warn("save Telegram bot identity", zap.String("bot", e.id), zap.Error(err))
	}
	s.log.Info("Telegram bot ready", zap.String("bot", e.id), zap.String("username", me.Username),
		zap.String("owner", e.owner))
	return nil
}

// retryDelay is how long to wait after a failure: long for a token or
// request Telegram rejects, short for a network error.
func retryDelay(err error) time.Duration {
	var ae *apiError
	if errors.As(err, &ae) {
		return 10 * time.Minute
	}
	return time.Minute
}

// checkWebhooks re-points webhooks someone moved (a polling deployment on
// the same token) and reports delivery errors Telegram recorded.
func (s *Service) checkWebhooks(ctx context.Context) {
	var (
		mu    sync.Mutex
		moved []*entry
		g     errgroup.Group
	)
	g.SetLimit(8)
	for _, e := range s.entries() {
		g.Go(func() error {
			info, err := e.bot.getWebhookInfo(ctx)
			switch {
			case err != nil:
				s.log.Warn("Telegram getWebhookInfo", zap.String("bot", e.id), zap.Error(err))
			case info.URL != s.hookBase+e.id:
				mu.Lock()
				moved = append(moved, e)
				mu.Unlock()
			case info.LastErrorDate > 0 && time.Since(time.Unix(info.LastErrorDate, 0)) < healthInterval:
				log := s.log.Warn
				if e.kind == kindOfficial {
					log = s.log.Error
				}
				log("Telegram webhook deliveries failing", zap.String("bot", e.id),
					zap.String("error", info.LastErrorMessage), zap.Int("pending", info.PendingUpdateCount))
			}
			return nil
		})
	}
	_ = g.Wait()
	if len(moved) == 0 {
		return
	}
	// Restore only bots still wanted now: one removed meanwhile (and
	// unhooked by another instance) must stay unhooked.
	all, err := s.loadWanted(ctx)
	if err != nil {
		s.log.Warn("load Telegram bots", zap.Error(err))
		return
	}
	for _, e := range moved {
		if !slices.Contains(all, e.desired) {
			continue
		}
		s.log.Warn("Telegram webhook moved; restoring it", zap.String("bot", e.id))
		if err := e.bot.setWebhook(ctx, s.hookBase+e.id, e.secret); err != nil {
			s.log.Error("set Telegram webhook", zap.String("bot", e.id), zap.Error(err))
		}
	}
}

// Webhook receives a bot's updates at webhookPrefix + bot id. It answers
// at once; the update is handled in the background.
func (s *Service) Webhook(w http.ResponseWriter, r *http.Request) {
	s.mu.RLock()
	e := s.bots[path.Base(r.URL.Path)]
	s.mu.RUnlock()
	if e == nil {
		// Not loaded here yet (enabled moments ago): Telegram retries.
		http.Error(w, "unknown bot", http.StatusServiceUnavailable)
		return
	}
	if !hmac.Equal([]byte(r.Header.Get("X-Telegram-Bot-Api-Secret-Token")), []byte(e.secret)) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	var u update
	if err := decodeJSON(r, &u); err != nil {
		http.Error(w, "bad update", http.StatusBadRequest)
		return
	}
	if !s.dispatch(r.Context(), e, &u) {
		// Shutting down: Telegram retries, reaching another instance.
		http.Error(w, "shutting down", http.StatusServiceUnavailable)
		return
	}
	w.WriteHeader(http.StatusOK)
}

// Push implements lead.Pusher: proactive messages go out from the bot that
// serves the team (the official bot, else the team's own).
func (s *Service) Push(ctx context.Context, ch *models.TeamChannel, chatID, text string) (bool, error) {
	token := cmp.Or(s.env.Config.Channels.TelegramTeamBotToken, ch.ConfigString("token"))
	if token == "" {
		return false, nil
	}
	id, err := strconv.ParseInt(chatID, 10, 64)
	if err != nil {
		return false, fmt.Errorf("invalid Telegram chat id %q", chatID)
	}
	b := &bot{token: token, base: s.apiBase, http: s.env.HTTP}
	return true, s.sender(b, id).SendText(ctx, text)
}

// webhookSecret derives the bot's webhook secret token from its bot
// token: only Telegram (which has the token) can produce it, and it
// changes with the token.
func webhookSecret(token string) string {
	m := hmac.New(sha256.New, []byte(token))
	m.Write([]byte("intentkit telegram webhook"))
	return hex.EncodeToString(m.Sum(nil))
}
