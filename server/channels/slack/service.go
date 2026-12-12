// Package slack runs the Slack channel: one distributed app each team
// installs into its own workspace. Slack posts every workspace's events to
// one webhook, routed to the team by workspace id, so any instance serves
// them; replies use that workspace's bot token.
package slack

import (
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"go.uber.org/zap"

	"github.com/crestalnetwork/intentkit/server/channels"
	"github.com/crestalnetwork/intentkit/server/engine"
	"github.com/crestalnetwork/intentkit/server/lead"
	"github.com/crestalnetwork/intentkit/server/models"
	"github.com/crestalnetwork/intentkit/server/tool"
)

// Options configure the service.
type Options struct {
	Env    *tool.Env
	Engine *engine.Engine
	Lead   channels.Lead
	// API and FileHost override the Web API base URL and the host of
	// users' files (tests).
	API, FileHost string
}

// Service serves the Slack app's events.
type Service struct {
	env   *tool.Env
	eng   *engine.Engine
	lead  channels.Lead
	log   *zap.Logger
	api   string
	files string
	queue channels.Queue
	cache *channels.Cache
}

var (
	_ channels.Service = (*Service)(nil)
	_ lead.Pusher      = (*Service)(nil)
	_ lead.Installer   = (*Service)(nil)
)

// New returns the service; Run starts it.
func New(o Options) *Service {
	s := &Service{env: o.Env, eng: o.Engine, lead: o.Lead, log: o.Env.Log.Named("slack"),
		api: cmp.Or(o.API, webAPI), files: cmp.Or(o.FileHost, "slack.com"), cache: channels.NewCache(o.Env.Redis)}
	s.queue.Log = s.log
	return s
}

// Webhook routes (the app's Event Subscriptions and Interactivity request
// URLs under API_BASE_URL).
const (
	eventsPath       = "/slack/events"
	interactionsPath = "/slack/interactions"
)

// Webhooks implements channels.Service; an app not configured serves
// none.
func (s *Service) Webhooks() map[string]http.HandlerFunc {
	if !s.env.Config.Channels.SlackConfigured() {
		return nil
	}
	return map[string]http.HandlerFunc{eventsPath: s.Events, interactionsPath: s.Interactions}
}

// Run waits for ctx, then for in-flight messages.
func (s *Service) Run(ctx context.Context) {
	<-ctx.Done()
	s.queue.Close()
}

func (s *Service) client(token string) *client {
	return &client{token: token, base: s.api, http: s.env.HTTP, files: s.files}
}

// Push implements lead.Pusher: a text message with the workspace's bot.
func (s *Service) Push(ctx context.Context, ch *models.TeamChannel, chatID, text string) (bool, error) {
	token := ch.ConfigString("bot_token")
	if token == "" {
		return false, nil
	}
	return true, s.client(token).post(ctx, chatID, text, nil)
}

// AuthorizeURL implements lead.Installer: the "Add to Slack" page.
func (s *Service) AuthorizeURL(state string) string {
	cfg := s.env.Config.Channels
	if !cfg.SlackConfigured() {
		return ""
	}
	q := url.Values{"client_id": {cfg.SlackClientID}, "scope": {cfg.SlackOAuthScopes},
		"redirect_uri": {s.env.Config.OAuthRedirectURI()}, "state": {state}}
	return "https://slack.com/oauth/v2/authorize?" + q.Encode()
}

// Install implements lead.Installer: the code becomes the workspace's bot
// install.
func (s *Service) Install(ctx context.Context, code string) (map[string]any, error) {
	cfg := s.env.Config.Channels
	if !cfg.SlackConfigured() {
		return nil, errors.New("slack app is not configured")
	}
	var out struct {
		AccessToken string `json:"access_token"`
		BotUserID   string `json:"bot_user_id"`
		Team        struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"team"`
	}
	if err := s.client("").call(ctx, "oauth.v2.access", nil, url.Values{"client_id": {cfg.SlackClientID},
		"client_secret": {cfg.SlackClientSecret}, "code": {code}, "redirect_uri": {s.env.Config.OAuthRedirectURI()}}, &out); err != nil {
		return nil, err
	}
	// Never store (and enable) a half install that could not route.
	if out.Team.ID == "" || out.AccessToken == "" {
		return nil, errors.New("slack OAuth response missing workspace id or bot token")
	}
	return map[string]any{"workspace_id": out.Team.ID, "workspace_name": nullable(out.Team.Name),
		"bot_token": out.AccessToken, "bot_user_id": nullable(out.BotUserID)}, nil
}

func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// maxSkew rejects requests signed this long ago (or ahead): replays.
const maxSkew = 5 * time.Minute

// verified reads the body of a request Slack signed (HMAC-SHA256 of
// "v0:{timestamp}:{body}" under the signing secret), answering the error
// otherwise. This is the webhooks' trust boundary.
func (s *Service) verified(w http.ResponseWriter, r *http.Request) ([]byte, bool) {
	body, err := channels.ReadLimited(r.Body, r.ContentLength, 2<<20)
	if err != nil {
		http.Error(w, "read error", http.StatusBadRequest)
		return nil, false
	}
	if !validSignature(s.env.Config.Channels.SlackSigningSecret, r.Header, body, time.Now()) {
		http.Error(w, "invalid signature", http.StatusUnauthorized)
		return nil, false
	}
	return body, true
}

func validSignature(secret string, h http.Header, body []byte, now time.Time) bool {
	ts, sig := h.Get("X-Slack-Request-Timestamp"), h.Get("X-Slack-Signature")
	sec, err := strconv.ParseInt(ts, 10, 64)
	if secret == "" || sig == "" || err != nil {
		return false
	}
	if d := now.Sub(time.Unix(sec, 0)); d > maxSkew || d < -maxSkew {
		return false
	}
	m := hmac.New(sha256.New, []byte(secret))
	m.Write([]byte("v0:" + ts + ":"))
	m.Write(body)
	return hmac.Equal([]byte("v0="+hex.EncodeToString(m.Sum(nil))), []byte(sig))
}

// Events is the Events API webhook: it answers the URL check, and queues
// messages and mentions for their workspace's team, answering at once.
func (s *Service) Events(w http.ResponseWriter, r *http.Request) {
	body, ok := s.verified(w, r)
	if !ok {
		return
	}
	var env struct {
		Type      string          `json:"type"`
		Challenge string          `json:"challenge"`
		TeamID    string          `json:"team_id"`
		Event     json.RawMessage `json:"event"`
	}
	if err := json.Unmarshal(body, &env); err != nil {
		http.Error(w, "bad payload", http.StatusBadRequest)
		return
	}
	if env.Type == "url_verification" {
		w.Header().Set("Content-Type", "text/plain")
		_, _ = io.WriteString(w, env.Challenge)
		return
	}
	if env.Type == "event_callback" && !s.message(r.Context(), env.TeamID, env.Event) {
		// Shutting down: Slack retries, reaching another instance.
		http.Error(w, "shutting down", http.StatusServiceUnavailable)
		return
	}
	w.WriteHeader(http.StatusOK)
}

// Interactions is the interactivity webhook: a choice button click runs
// the lead on the option as the user's message.
func (s *Service) Interactions(w http.ResponseWriter, r *http.Request) {
	body, ok := s.verified(w, r)
	if !ok {
		return
	}
	form, err := url.ParseQuery(string(body))
	if err != nil {
		http.Error(w, "bad payload", http.StatusBadRequest)
		return
	}
	var p struct {
		Type      string `json:"type"`
		TriggerID string `json:"trigger_id"`
		Team      struct {
			ID string `json:"id"`
		} `json:"team"`
		User struct {
			ID     string `json:"id"`
			TeamID string `json:"team_id"`
		} `json:"user"`
		Channel struct {
			ID string `json:"id"`
		} `json:"channel"`
		Actions []struct {
			ActionID string `json:"action_id"`
			Value    string `json:"value"`
		} `json:"actions"`
	}
	if err := json.Unmarshal([]byte(form.Get("payload")), &p); err != nil {
		http.Error(w, "bad payload", http.StatusBadRequest)
		return
	}
	if p.Type == "block_actions" && p.Channel.ID != "" {
		for _, a := range p.Actions {
			if !strings.HasPrefix(a.ActionID, choicePrefix) || a.Value == "" {
				continue
			}
			in := lead.ChannelInput{ChannelType: models.ChannelSlack, ChannelUserID: p.User.ID, ChatID: p.Channel.ID, Message: a.Value}
			var claim string
			if p.TriggerID != "" {
				claim = "slack:action:" + p.TriggerID
			}
			// Enterprise Grid payloads may carry the workspace on the user only.
			workspace := cmp.Or(p.Team.ID, p.User.TeamID)
			if !s.dispatch(r.Context(), claim, workspace, p.Channel.ID, func(team *models.TeamChannel) {
				in.TeamID = team.TeamID
				channels.RunLead(context.Background(), s.eng, s.lead, s.log, in, s.sender(team, p.Channel.ID))
			}) {
				http.Error(w, "shutting down", http.StatusServiceUnavailable)
				return
			}
			break // one click, one reply
		}
	}
	w.WriteHeader(http.StatusOK)
}

// dispatch queues job for the workspace's channel unless claim was handled
// already (Slack retries an unanswered event a few times within minutes);
// the team is resolved in the job, so Slack gets its answer at once. It
// reports false when shutting down. Org-wide (Enterprise Grid) installs
// are not supported: their events carry no workspace install.
func (s *Service) dispatch(ctx context.Context, claim, workspace, channel string, job func(team *models.TeamChannel)) bool {
	return channels.Enqueue(ctx, s.cache, &s.queue, claim, 2*time.Hour, workspace+":"+channel, func() {
		team := channels.Installed(context.Background(), s.env.DB, s.log, models.ChannelSlack, workspace)
		if team != nil && team.ConfigString("bot_token") != "" {
			job(team)
		}
	})
}

func (s *Service) sender(team *models.TeamChannel, channel string) *sender {
	return &sender{s: s, c: s.client(team.ConfigString("bot_token")), channel: channel}
}
