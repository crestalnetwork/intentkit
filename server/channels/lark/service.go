// Package lark runs the Lark/Feishu channel: one ISV (store) app that each
// team authorizes for its own enterprise. Lark posts every tenant's events
// to one webhook, routed to the team by tenant key, so any instance serves
// them; replies use that tenant's access token.
package lark

import (
	"cmp"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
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
	// Base overrides the open platform host (tests).
	Base string
}

// Service serves the Lark app's events.
type Service struct {
	env   *tool.Env
	eng   *engine.Engine
	lead  channels.Lead
	log   *zap.Logger
	app   *app // nil when the app is not configured
	queue channels.Queue
	cache *channels.Cache
}

var (
	_ channels.Service = (*Service)(nil)
	_ lead.Pusher      = (*Service)(nil)
	_ lead.Installer   = (*Service)(nil)
)

// New returns the service; Run starts it. Without the app credentials and
// the verification token it serves nothing.
func New(o Options) *Service {
	cfg := o.Env.Config.Channels
	s := &Service{env: o.Env, eng: o.Engine, lead: o.Lead, log: o.Env.Log.Named("lark"), cache: channels.NewCache(o.Env.Redis)}
	s.queue.Log = s.log
	if cfg.LarkConfigured() {
		s.app = &app{id: cfg.LarkAppID, secret: cfg.LarkAppSecret, base: cmp.Or(o.Base, cfg.LarkHost()),
			http: o.Env.HTTP, cache: s.cache}
	}
	return s
}

// eventsPath is the webhook route (Event Subscription request URL under
// API_BASE_URL).
const eventsPath = "/lark/events"

// Webhooks implements channels.Service.
func (s *Service) Webhooks() map[string]http.HandlerFunc {
	if s.app == nil {
		return nil
	}
	return map[string]http.HandlerFunc{eventsPath: s.Events}
}

// Run asks Lark for an app ticket when none is cached (a first start),
// then waits for ctx and for in-flight messages.
func (s *Service) Run(ctx context.Context) {
	if s.app == nil {
		return
	}
	s.log.Info("lark channel started")
	if !s.app.hasTicket(ctx) {
		if err := s.app.askTicket(ctx); err != nil {
			s.log.Warn("ask Lark to resend the app ticket", zap.Error(err))
		}
	}
	<-ctx.Done()
	s.queue.Close()
}

// Push implements lead.Pusher: a text message to the chat, as the tenant.
func (s *Service) Push(ctx context.Context, ch *models.TeamChannel, chatID, text string) (bool, error) {
	tenant := ch.ConfigString("tenant_key")
	if s.app == nil || tenant == "" {
		return false, nil
	}
	return true, (&sender{s: s, tenant: tenant, chatID: chatID}).plain(ctx, text)
}

// AuthorizeURL implements lead.Installer: the open platform's consent page.
func (s *Service) AuthorizeURL(state string) string {
	if s.app == nil {
		return ""
	}
	q := url.Values{"app_id": {s.app.id}, "redirect_uri": {s.env.Config.OAuthRedirectURI()}, "state": {state}}
	return s.app.base + "/open-apis/authen/v1/authorize?" + q.Encode()
}

// Install implements lead.Installer: an authorization code becomes the
// installing tenant, stored as the team's channel config.
func (s *Service) Install(ctx context.Context, code string) (map[string]any, error) {
	if s.app == nil {
		return nil, errors.New("the Lark app is not configured")
	}
	tenant, err := s.app.exchangeCode(ctx, code)
	if err != nil {
		return nil, err
	}
	return map[string]any{"tenant_key": tenant}, nil
}

// envelope is an event callback. Schema 2.0 events carry a header; older
// callbacks (the URL check, the app ticket) have their fields on top.
// With an encrypt key set, Lark sends only the encrypted envelope.
type envelope struct {
	Encrypt   string `json:"encrypt"`
	Type      string `json:"type"`
	Token     string `json:"token"`
	Challenge string `json:"challenge"`
	Header    struct {
		EventID   string `json:"event_id"`
		EventType string `json:"event_type"`
		TenantKey string `json:"tenant_key"`
		Token     string `json:"token"`
	} `json:"header"`
	Event json.RawMessage `json:"event"`
}

// Events is the event webhook. Callbacks are decrypted and authenticated
// (the verification token, and with an encrypt key the signature) before
// anything else; events are answered at once and handled in the
// background.
func (s *Service) Events(w http.ResponseWriter, r *http.Request) {
	raw, err := channels.ReadLimited(r.Body, r.ContentLength, 2<<20)
	if err != nil {
		http.Error(w, "read error", http.StatusBadRequest)
		return
	}
	cfg := s.env.Config.Channels
	var env envelope
	if err := json.Unmarshal(raw, &env); err != nil {
		http.Error(w, "bad payload", http.StatusBadRequest)
		return
	}
	switch {
	case env.Encrypt != "" && cfg.LarkEncryptKey != "":
		plain, err := decrypt(cfg.LarkEncryptKey, env.Encrypt)
		if err != nil || json.Unmarshal(plain, &env) != nil {
			http.Error(w, "bad payload", http.StatusBadRequest)
			return
		}
	case cfg.LarkEncryptKey != "" || env.Encrypt != "":
		// Encryption on one side only.
		http.Error(w, "bad payload", http.StatusBadRequest)
		return
	}
	if !hmac.Equal([]byte(cmp.Or(env.Header.Token, env.Token)), []byte(cfg.LarkVerificationToken)) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	if env.Type == "url_verification" {
		writeJSON(w, map[string]string{"challenge": env.Challenge})
		return
	}
	if cfg.LarkEncryptKey != "" && !validSignature(r.Header, raw, cfg.LarkEncryptKey) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	var reply any = struct{}{}
	ok := true
	switch {
	case env.Type == "event_callback":
		var ev struct {
			Type      string `json:"type"`
			AppTicket string `json:"app_ticket"`
		}
		if json.Unmarshal(env.Event, &ev) == nil && ev.Type == "app_ticket" && ev.AppTicket != "" {
			s.app.saveTicket(context.WithoutCancel(r.Context()), ev.AppTicket)
		}
	case env.Header.EventType == "im.message.receive_v1":
		reply, ok = s.message(r.Context(), &env)
	case env.Header.EventType == "card.action.trigger":
		reply, ok = s.cardAction(r.Context(), &env)
	}
	if !ok {
		// Shutting down: Lark retries, reaching another instance.
		http.Error(w, "shutting down", http.StatusServiceUnavailable)
		return
	}
	writeJSON(w, reply)
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

// decrypt opens an encrypted callback: AES-256-CBC under SHA-256 of the
// encrypt key, the IV first.
func decrypt(key, encrypted string) ([]byte, error) {
	buf, err := base64.StdEncoding.DecodeString(encrypted)
	if err != nil {
		return nil, err
	}
	if len(buf) < 2*aes.BlockSize || len(buf)%aes.BlockSize != 0 {
		return nil, errors.New("bad ciphertext length")
	}
	k := sha256.Sum256([]byte(key))
	block, err := aes.NewCipher(k[:])
	if err != nil {
		return nil, err
	}
	data := buf[aes.BlockSize:]
	cipher.NewCBCDecrypter(block, buf[:aes.BlockSize]).CryptBlocks(data, data)
	n := int(data[len(data)-1])
	if n < 1 || n > aes.BlockSize || n > len(data) {
		return nil, errors.New("bad padding")
	}
	return data[:len(data)-n], nil
}

// validSignature checks X-Lark-Signature: SHA-256 hex of timestamp, nonce,
// encrypt key and body.
func validSignature(h http.Header, body []byte, key string) bool {
	sig := h.Get("X-Lark-Signature")
	if sig == "" {
		return false
	}
	sum := sha256.New()
	sum.Write([]byte(h.Get("X-Lark-Request-Timestamp") + h.Get("X-Lark-Request-Nonce") + key))
	sum.Write(body)
	return hmac.Equal([]byte(hex.EncodeToString(sum.Sum(nil))), []byte(sig))
}

// dispatch queues job for the tenant's chat unless the event was handled
// already (Lark retries for about seven hours), reporting false when
// shutting down.
func (s *Service) dispatch(ctx context.Context, env *envelope, chatID string, job func()) bool {
	var claim string
	if env.Header.EventID != "" {
		claim = "lark:event:" + env.Header.EventID
	}
	return channels.Enqueue(ctx, s.cache, &s.queue, claim, 8*time.Hour, env.Header.TenantKey+":"+chatID, job)
}

// team is the team that installed the app for a tenant ("" for none).
func (s *Service) team(ctx context.Context, tenant string) string {
	if ch := channels.Installed(ctx, s.env.DB, s.log, models.ChannelLark, tenant); ch != nil {
		return ch.TeamID
	}
	return ""
}
