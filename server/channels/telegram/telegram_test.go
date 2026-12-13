package telegram

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/crestalnetwork/intentkit/server/channels"
	"github.com/crestalnetwork/intentkit/server/config"
	"github.com/crestalnetwork/intentkit/server/internal/channeltest"
	"github.com/crestalnetwork/intentkit/server/internal/secrettest"
	"github.com/crestalnetwork/intentkit/server/lead"
	"github.com/crestalnetwork/intentkit/server/models"
	"github.com/crestalnetwork/intentkit/server/secret"
)

// fakeAPI is a scripted Bot API that records calls.
type fakeAPI struct {
	t       *testing.T
	mu      sync.Mutex
	calls   []apiCall
	webhook map[string]string // token -> url
	updates chan []update     // getUpdates batches
}

type apiCall struct {
	token, method string
	params        map[string]any
}

func newFakeAPI(t *testing.T) (*fakeAPI, *httptest.Server) {
	f := &fakeAPI{t: t, webhook: map[string]string{}, updates: make(chan []update, 8)}
	srv := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(srv.Close)
	return f, srv
}

func (f *fakeAPI) serve(w http.ResponseWriter, r *http.Request) {
	token, method, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/bot"), "/")
	params := map[string]any{}
	if strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
		_ = json.NewDecoder(r.Body).Decode(&params)
	}
	f.mu.Lock()
	f.calls = append(f.calls, apiCall{token: token, method: method, params: params})
	f.mu.Unlock()
	var result any = true
	switch method {
	case "getMe":
		result = map[string]any{"id": json.Number(botID(token)), "is_bot": true, "first_name": "Test", "last_name": "Bot", "username": "bot" + botID(token)}
	case "setWebhook":
		f.mu.Lock()
		f.webhook[token] = params["url"].(string)
		f.mu.Unlock()
	case "deleteWebhook":
		f.mu.Lock()
		delete(f.webhook, token)
		f.mu.Unlock()
	case "getWebhookInfo":
		f.mu.Lock()
		result = map[string]any{"url": f.webhook[token]}
		f.mu.Unlock()
	case "getUpdates":
		wait := time.Duration(params["timeout"].(float64) * float64(time.Second))
		select {
		case batch := <-f.updates:
			result = batch
		case <-time.After(min(wait, 200*time.Millisecond)):
			result = []update{}
		case <-r.Context().Done():
			return
		}
	case "sendMessage":
		result = map[string]any{"message_id": 1}
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "result": result})
}

// sent waits for a sendMessage with text to chatID.
func (f *fakeAPI) sent(chatID int64, text string) bool {
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		f.mu.Lock()
		for _, c := range f.calls {
			if c.method == "sendMessage" && c.params["chat_id"] == float64(chatID) && c.params["text"] == text {
				f.mu.Unlock()
				return true
			}
		}
		f.mu.Unlock()
		time.Sleep(20 * time.Millisecond)
	}
	return false
}

func (f *fakeAPI) find(method string) []apiCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []apiCall
	for _, c := range f.calls {
		if c.method == method {
			out = append(out, c)
		}
	}
	return out
}

type fixture struct {
	*channeltest.Fixture
	api *fakeAPI
	srv *httptest.Server
}

func newFixture(t *testing.T, cfg config.Config) *fixture {
	t.Helper()
	cfg.Channels.TelegramMode = "auto"
	api, srv := newFakeAPI(t)
	return &fixture{Fixture: channeltest.New(t, cfg, srv.URL+"/store"), api: api, srv: srv}
}

func (f *fixture) service(t *testing.T) *Service {
	s := New(Options{Env: f.Env, Engine: f.Eng, Lead: f.Lead, APIBase: f.srv.URL})
	t.Cleanup(func() { s.queue.Wait(); s.bg.Wait() })
	return s
}

func (f *fixture) agentBot(t *testing.T, id, token string) {
	team := "t1"
	require.NoError(t, f.DB.Create(&models.Agent{ID: id, TeamID: &team, Model: "fake", Name: new("Agent"),
		TelegramEntrypointEnabled: new(true), TelegramConfig: models.NewSecretConfig(map[string]any{"token": token})}).Error)
}

// post delivers an update to the webhook.
func post(s *Service, bot, secret string, u update) int {
	body, _ := json.Marshal(u)
	r := httptest.NewRequest(http.MethodPost, "/telegram/webhook/"+bot, strings.NewReader(string(body)))
	if secret != "" {
		r.Header.Set("X-Telegram-Bot-Api-Secret-Token", secret)
	}
	w := httptest.NewRecorder()
	s.Webhook(w, r)
	return w.Code
}

func textUpdate(id, chatID, fromID int64, text string) update {
	return update{UpdateID: id, Message: &message{From: &user{ID: fromID, Username: "alice"},
		Chat: chat{ID: chatID, FirstName: "Alice"}, Text: text}}
}

// Bot tokens are stored sealed; the bot set opens them.
func TestSealedBotToken(t *testing.T) {
	secrettest.Use(t, "k1")
	f := newFixture(t, config.Config{APIBaseURL: "https://example.test/api/"})
	f.agentBot(t, "a1", "123:aaa")
	var stored string
	require.NoError(t, f.DB.Raw("SELECT telegram_config->>'token' FROM agents WHERE id = 'a1'").Scan(&stored).Error)
	assert.True(t, secret.IsSealed(stored))

	s := f.service(t)
	s.sync(context.Background())
	hooks := f.api.find("setWebhook")
	require.Len(t, hooks, 1)
	assert.Equal(t, webhookSecret("123:aaa"), hooks[0].params["secret_token"])
}

func TestAgentBotWebhook(t *testing.T) {
	f := newFixture(t, config.Config{APIBaseURL: "https://example.test/api/"})
	f.agentBot(t, "a1", "123:aaa")
	s := f.service(t)
	s.sync(context.Background())

	hooks := f.api.find("setWebhook")
	require.Len(t, hooks, 1)
	assert.Equal(t, "https://example.test/api/telegram/webhook/123", hooks[0].params["url"])
	assert.Equal(t, webhookSecret("123:aaa"), hooks[0].params["secret_token"])
	ad, err := models.GetAgentData(context.Background(), f.DB, "a1")
	require.NoError(t, err)
	require.NotNil(t, ad)
	assert.Equal(t, "bot123", *ad.TelegramUsername)
	assert.Equal(t, "Test Bot", *ad.TelegramName)

	u := textUpdate(1, 42, 7, "hi")
	assert.Equal(t, http.StatusForbidden, post(s, "123", "wrong", u))
	assert.Equal(t, http.StatusServiceUnavailable, post(s, "999", webhookSecret("123:aaa"), u))
	assert.Equal(t, http.StatusOK, post(s, "123", webhookSecret("123:aaa"), u))
	assert.True(t, f.api.sent(42, channeltest.Reply))

	var saved models.ChatMessage
	require.NoError(t, f.DB.Where("agent_id = ? AND author_type = ?", "a1", models.AuthorTelegram).First(&saved).Error)
	assert.Equal(t, "42", saved.ChatID)
	assert.Equal(t, "alice", saved.AuthorID)

	// Second sync: nothing changes, no webhook churn.
	s.sync(context.Background())
	assert.Len(t, f.api.find("setWebhook"), 1)

	// Disabling the agent drops the bot and its webhook.
	require.NoError(t, f.DB.Model(&models.Agent{}).Where("id = ?", "a1").Update("telegram_entrypoint_enabled", false).Error)
	s.sync(context.Background())
	assert.Len(t, f.api.find("deleteWebhook"), 1)
	assert.Equal(t, http.StatusServiceUnavailable, post(s, "123", webhookSecret("123:aaa"), u))
}

func TestAgentBotPolling(t *testing.T) {
	f := newFixture(t, config.Config{}) // no public API URL: poll
	f.agentBot(t, "a1", "123:aaa")
	f.api.hook("123:aaa", "https://old.example/hook") // left by a webhook deployment
	f.api.updates <- []update{textUpdate(7, 42, 7, "hi")}
	s := f.service(t)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.Run(ctx)
	}()
	assert.True(t, f.api.sent(42, channeltest.Reply))
	assert.Len(t, f.api.find("deleteWebhook"), 1, "a stale webhook blocks getUpdates")
	assert.Empty(t, f.api.find("setWebhook"))
	cancel()
	<-done

	// Stopping confirms the handled batch for the next owner.
	polls := f.api.find("getUpdates")
	last := polls[len(polls)-1]
	assert.Equal(t, float64(8), last.params["offset"])
	assert.Equal(t, float64(0), last.params["timeout"])
}

func TestOfficialBotBindAndLead(t *testing.T) {
	f := newFixture(t, config.Config{APIBaseURL: "https://example.test/api",
		Channels: config.Channels{TelegramTeamBotToken: "999:official"}})
	ctx := context.Background()
	token, err := lead.EnsureBindToken(ctx, f.DB, "t1", models.ChannelTelegram, "u1")
	require.NoError(t, err)
	s := f.service(t)
	s.sync(ctx)
	secret := webhookSecret("999:official")
	group := func(id int64, text string) update {
		return update{UpdateID: id, Message: &message{From: &user{ID: 7}, Chat: chat{ID: -100, Title: "Ops"}, Text: text}}
	}

	// An unbound chat is ignored.
	require.Equal(t, http.StatusOK, post(s, "999", secret, group(1, "hello?")))
	require.Equal(t, http.StatusOK, post(s, "999", secret, group(2, "/start@bot999 bogus")))
	assert.True(t, f.api.sent(-100, "This connect link is invalid or expired."))

	require.Equal(t, http.StatusOK, post(s, "999", secret, group(3, "/start "+token)))
	assert.True(t, f.api.sent(-100, "✅ This chat is now connected to your team."))
	var bound models.TeamChannelChat
	require.NoError(t, f.DB.First(&bound, "channel_type = ? AND chat_id = ?", models.ChannelTelegram, "-100").Error)
	assert.Equal(t, "t1", bound.TeamID)
	assert.Equal(t, "Ops", *bound.ChatName)

	require.Equal(t, http.StatusOK, post(s, "999", secret, group(4, "status please")))
	assert.True(t, f.api.sent(-100, channeltest.Reply))
	var saved models.ChatMessage
	require.NoError(t, f.DB.Where("agent_id = ? AND author_type = ?", models.LeadAgentID("t1"), models.AuthorTelegram).First(&saved).Error)
	assert.Equal(t, "tg_team:t1:-100", saved.ChatID)
	assert.Equal(t, "u1", saved.AuthorID, "an unknown channel user maps to the team owner")

	require.Equal(t, http.StatusOK, post(s, "999", secret, group(5, "/default@bot999")))
	assert.True(t, f.api.sent(-100, "This chat is now the default push channel."))
}

func TestTeamBotVerification(t *testing.T) {
	f := newFixture(t, config.Config{APIBaseURL: "https://example.test/api"})
	ctx := context.Background()
	_, err := lead.SetChannel(ctx, f.DB, "t1", models.ChannelTelegram, map[string]any{"token": "555:team"}, "u1")
	require.NoError(t, err)
	s := f.service(t)
	s.sync(ctx)
	st, err := lead.GetTelegramStatus(ctx, f.DB, "t1")
	require.NoError(t, err)
	require.NotNil(t, st.Status)
	assert.Equal(t, "listening", *st.Status)
	assert.Equal(t, "bot555", *st.BotUsername)
	code := *st.VerificationCode
	wrong := "0000"
	if code == wrong {
		wrong = "1111"
	}
	secret := webhookSecret("555:team")

	require.Equal(t, http.StatusOK, post(s, "555", secret, textUpdate(1, 42, 7, "hello")))
	require.Equal(t, http.StatusOK, post(s, "555", secret, textUpdate(2, 42, 7, wrong)))
	assert.True(t, f.api.sent(42, "Wrong verification code."))
	require.Equal(t, http.StatusOK, post(s, "555", secret, textUpdate(3, 42, 7, code)))
	assert.True(t, f.api.sent(42, "Verified! This chat is now connected."))

	st, err = lead.GetTelegramStatus(ctx, f.DB, "t1")
	require.NoError(t, err)
	require.Len(t, st.Whitelist, 1)
	assert.Equal(t, "42", st.Whitelist[0].ChatID)
	assert.NotEqual(t, code, *st.VerificationCode, "the code rotates after use")
	push, err := lead.DefaultChannelChatID(ctx, f.DB, "t1")
	require.NoError(t, err)
	assert.Equal(t, "tg_team:t1:42", push)

	require.Equal(t, http.StatusOK, post(s, "555", secret, textUpdate(4, 42, 7, "what's up")))
	assert.True(t, f.api.sent(42, channeltest.Reply))
	// Only the verified chat's message reached the lead.
	var n int64
	require.NoError(t, f.DB.Model(&models.ChatMessage{}).Where("agent_id = ? AND author_type = ?",
		models.LeadAgentID("t1"), models.AuthorTelegram).Count(&n).Error)
	assert.Equal(t, int64(1), n)
}

func TestTokenMovesToAnotherAgent(t *testing.T) {
	f := newFixture(t, config.Config{APIBaseURL: "https://example.test/api"})
	ctx := context.Background()
	f.agentBot(t, "a1", "123:aaa")
	s := f.service(t)
	s.sync(ctx)
	require.NoError(t, f.DB.Model(&models.Agent{}).Where("id = ?", "a1").Update("telegram_entrypoint_enabled", false).Error)
	f.agentBot(t, "a2", "123:aaa")
	s.sync(ctx)
	ad, err := models.GetAgentData(ctx, f.DB, "a2")
	require.NoError(t, err)
	require.NotNil(t, ad, "the new owner's registration records its identity")
	assert.Equal(t, "bot123", *ad.TelegramUsername)
	assert.Empty(t, f.api.find("deleteWebhook"), "the bot stays served")
	assert.Len(t, f.api.find("setWebhook"), 2)
}

func TestHealthCheckRestoresOnlyWantedBots(t *testing.T) {
	f := newFixture(t, config.Config{APIBaseURL: "https://example.test/api"})
	ctx := context.Background()
	f.agentBot(t, "a1", "123:aaa")
	s := f.service(t)
	s.sync(ctx)
	require.Len(t, f.api.find("setWebhook"), 1)

	// Disabled (and unhooked elsewhere) before this instance synced.
	f.api.hook("123:aaa", "")
	require.NoError(t, f.DB.Model(&models.Agent{}).Where("id = ?", "a1").Update("telegram_entrypoint_enabled", false).Error)
	s.checkWebhooks(ctx)
	assert.Len(t, f.api.find("setWebhook"), 1, "a bot nobody wants is not restored")

	// Still wanted, moved by someone else: restored.
	require.NoError(t, f.DB.Model(&models.Agent{}).Where("id = ?", "a1").Update("telegram_entrypoint_enabled", true).Error)
	f.api.hook("123:aaa", "https://elsewhere.example/hook")
	s.checkWebhooks(ctx)
	require.Len(t, f.api.find("setWebhook"), 2)
	assert.Equal(t, "https://example.test/api/telegram/webhook/123", f.api.hookOf("123:aaa"))
}

func TestCallbackActsAsMessage(t *testing.T) {
	f := newFixture(t, config.Config{APIBaseURL: "https://example.test/api"})
	f.agentBot(t, "a1", "123:aaa")
	s := f.service(t)
	s.sync(context.Background())
	u := update{UpdateID: 9, CallbackQuery: &callbackQuery{ID: "cb1", From: user{ID: 7},
		Message: &message{Chat: chat{ID: 42}}, Data: "A: first"}}
	require.Equal(t, http.StatusOK, post(s, "123", webhookSecret("123:aaa"), u))
	assert.True(t, f.api.sent(42, channeltest.Reply))
	answers := f.api.find("answerCallbackQuery")
	require.Len(t, answers, 1)
	assert.Equal(t, "cb1", answers[0].params["callback_query_id"])
	var saved models.ChatMessage
	require.NoError(t, f.DB.Where("agent_id = ? AND author_type = ?", "a1", models.AuthorTelegram).First(&saved).Error)
	assert.Equal(t, "A: first", saved.Message)
	assert.Equal(t, "7", saved.AuthorID, "a user without username is known by id")
}

func TestPushUsesOfficialBotAndSplits(t *testing.T) {
	f := newFixture(t, config.Config{Channels: config.Channels{TelegramTeamBotToken: "999:official"}})
	s := f.service(t)
	long := strings.Repeat("word ", 1000) // 5000 units: two messages
	sent, err := s.Push(context.Background(), &models.TeamChannel{TeamID: "t1", ChannelType: models.ChannelTelegram,
		Config: models.NewSecretConfig(map[string]any{"bind_token": "x"})}, "-100", long)
	require.NoError(t, err)
	assert.True(t, sent)
	msgs := f.api.find("sendMessage")
	require.Len(t, msgs, 2)
	assert.Equal(t, "999:official", msgs[0].token)
	assert.Equal(t, long, msgs[0].params["text"].(string)+msgs[1].params["text"].(string))

	_, err = s.Push(context.Background(), &models.TeamChannel{}, "not-a-chat", "x")
	assert.Error(t, err)
}

func TestHelpers(t *testing.T) {
	assert.Equal(t, "123", botID("123:abc"))
	assert.Empty(t, botID("abc:def"))
	assert.Empty(t, botID("nocolon"))
	assert.Len(t, webhookSecret("1:a"), 64)
	assert.NotEqual(t, webhookSecret("1:a"), webhookSecret("1:b"))

	tok, ok := bindCommand("/start@MyBot abc")
	assert.True(t, ok)
	assert.Equal(t, "abc", tok)
	_, ok = bindCommand("/start")
	assert.False(t, ok)
	assert.Equal(t, "/default", command(" /default@MyBot "))
	assert.Empty(t, command("default"))

	long := strings.Repeat("a", 3000) + "\n" + strings.Repeat("😀", 1500)
	parts := channels.SplitText(long, maxText)
	require.Len(t, parts, 2)
	assert.Equal(t, long, strings.Join(parts, ""))
	for _, p := range parts {
		assert.LessOrEqual(t, channels.UTF16Len(p), maxText)
	}
	assert.True(t, strings.HasSuffix(parts[0], "\n"), "breaks after the newline")
}

func (f *fakeAPI) hook(token, url string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.webhook[token] = url
}

func (f *fakeAPI) hookOf(token string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.webhook[token]
}
