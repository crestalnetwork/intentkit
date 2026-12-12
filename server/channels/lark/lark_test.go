package lark

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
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
	"github.com/crestalnetwork/intentkit/server/lead"
	"github.com/crestalnetwork/intentkit/server/models"
)

const (
	appID       = "cli_test"
	vToken      = "verify-me"
	encryptKey  = "secret-key"
	tenant      = "tk1"
	pngResource = "img_in"
)

var png = append([]byte("\x89PNG\r\n\x1a\n"), bytes.Repeat([]byte{7}, 40)...)

// fakeLark is a scripted open platform that records calls.
type fakeLark struct {
	mu        sync.Mutex
	calls     []larkCall
	staleOnce bool // the next IM call reports a stale tenant token
	refuse    map[string]bool
}

type larkCall struct {
	path, auth string
	body       map[string]any
}

func newFakeLark(t *testing.T) (*fakeLark, *httptest.Server) {
	f := &fakeLark{refuse: map[string]bool{}}
	srv := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(srv.Close)
	return f, srv
}

func (f *fakeLark) serve(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/files/pic.png" {
		_, _ = w.Write(png)
		return
	}
	if !strings.HasPrefix(r.URL.Path, "/open-apis/") {
		http.NotFound(w, r)
		return
	}
	body := map[string]any{}
	if strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
		_ = json.NewDecoder(r.Body).Decode(&body)
	} else if strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/") {
		_ = r.ParseMultipartForm(1 << 20)
		for k, v := range r.MultipartForm.Value {
			body[k] = v[0]
		}
	}
	f.mu.Lock()
	f.calls = append(f.calls, larkCall{path: r.URL.Path, auth: r.Header.Get("Authorization"), body: body})
	stale := f.staleOnce && strings.HasPrefix(r.URL.Path, "/open-apis/im/")
	if stale {
		f.staleOnce = false
	}
	refused := f.refuse[r.URL.Path+"#"+str(body["msg_type"])]
	f.mu.Unlock()
	out := map[string]any{"code": 0, "msg": "ok"}
	switch {
	case stale:
		out = map[string]any{"code": 99991663, "msg": "invalid tenant access token"}
	case refused:
		out = map[string]any{"code": 230099, "msg": "refused"}
	case r.URL.Path == "/open-apis/auth/v3/app_access_token":
		if body["app_ticket"] != "ticket-1" {
			out = map[string]any{"code": codeBadTicket, "msg": "bad ticket"}
		} else {
			out["app_access_token"], out["expire"] = "at-1", 7200
		}
	case r.URL.Path == "/open-apis/auth/v3/tenant_access_token":
		out["tenant_access_token"], out["expire"] = "tt-"+str(body["tenant_key"]), 7200
	case r.URL.Path == "/open-apis/authen/v1/access_token":
		out["data"] = map[string]any{"tenant_key": "tk-" + str(body["code"])}
	case r.URL.Path == "/open-apis/im/v1/images":
		out["data"] = map[string]any{"image_key": "img_up"}
	case r.URL.Path == "/open-apis/im/v1/files":
		out["data"] = map[string]any{"file_key": "file_up"}
	case strings.HasPrefix(r.URL.Path, "/open-apis/im/v1/messages/") && strings.Contains(r.URL.Path, "/resources/"):
		if strings.HasSuffix(r.URL.Path, "/"+pngResource) {
			_, _ = w.Write(png)
			return
		}
		out = map[string]any{"code": 234003, "msg": "not found"}
	case r.URL.Path == "/open-apis/im/v1/messages":
		out["data"] = map[string]any{"message_id": "om_out"}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(out)
}

func str(v any) string { s, _ := v.(string); return s }

func (f *fakeLark) find(path string) []larkCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []larkCall
	for _, c := range f.calls {
		if c.path == path {
			out = append(out, c)
		}
	}
	return out
}

// sent are the messages sent: msg_type + content.
func (f *fakeLark) sent() []string {
	var out []string
	for _, c := range f.find("/open-apis/im/v1/messages") {
		out = append(out, str(c.body["msg_type"])+" "+str(c.body["content"]))
	}
	return out
}

func (f *fakeLark) waitSent(t *testing.T, part string) {
	t.Helper()
	require.Eventually(t, func() bool {
		for _, m := range f.sent() {
			if strings.Contains(m, part) {
				return true
			}
		}
		return false
	}, 10*time.Second, 20*time.Millisecond, "nothing sent with %q; sent %v", part, f.sent())
}

type fixture struct {
	*channeltest.Fixture
	api *fakeLark
	srv *httptest.Server
	s   *Service
}

func newFixture(t *testing.T) *fixture {
	api, srv := newFakeLark(t)
	f := &fixture{Fixture: channeltest.New(t, config.Config{AppBaseURL: "https://app.example.com",
		Channels: config.Channels{LarkAppID: appID, LarkAppSecret: "s", LarkVerificationToken: vToken,
			LarkEncryptKey: encryptKey}}, srv.URL+"/store"), api: api, srv: srv}
	f.s = New(Options{Env: f.Env, Engine: f.Eng, Lead: f.Lead, Base: srv.URL})
	t.Cleanup(f.s.queue.Wait)
	require.NoError(t, lead.UpsertChannelConfig(context.Background(), f.DB, "t1", models.ChannelLark,
		map[string]any{"tenant_key": tenant}, "u1"))
	return f
}

// encrypt seals a callback as Lark does.
func encrypt(t *testing.T, plain []byte) string {
	k := sha256.Sum256([]byte(encryptKey))
	block, err := aes.NewCipher(k[:])
	require.NoError(t, err)
	n := aes.BlockSize - len(plain)%aes.BlockSize
	data := append(plain, bytes.Repeat([]byte{byte(n)}, n)...)
	iv := bytes.Repeat([]byte{3}, aes.BlockSize)
	out := make([]byte, len(data))
	cipher.NewCBCEncrypter(block, iv).CryptBlocks(out, data)
	return base64.StdEncoding.EncodeToString(append(iv, out...))
}

// post delivers a callback to the webhook, encrypted and signed (sign
// false sends no signature).
func (f *fixture) post(t *testing.T, payload any, sign bool) *httptest.ResponseRecorder {
	plain, err := json.Marshal(payload)
	require.NoError(t, err)
	body, err := json.Marshal(map[string]string{"encrypt": encrypt(t, plain)})
	require.NoError(t, err)
	r := httptest.NewRequest(http.MethodPost, eventsPath, bytes.NewReader(body))
	if sign {
		ts, nonce := "1700000000", "n1"
		sum := sha256.Sum256(append([]byte(ts+nonce+encryptKey), body...))
		r.Header.Set("X-Lark-Request-Timestamp", ts)
		r.Header.Set("X-Lark-Request-Nonce", nonce)
		r.Header.Set("X-Lark-Signature", hex.EncodeToString(sum[:]))
	}
	w := httptest.NewRecorder()
	f.s.Events(w, r)
	return w
}

func event(id, eventType string, ev any) map[string]any {
	return map[string]any{"schema": "2.0", "header": map[string]any{"event_id": id, "event_type": eventType,
		"tenant_key": tenant, "token": vToken, "app_id": appID}, "event": ev}
}

func newMessage(id, chat, msgType string, content any) map[string]any {
	c, _ := json.Marshal(content)
	return event(id, "im.message.receive_v1", map[string]any{
		"sender":  map[string]any{"sender_id": map[string]any{"open_id": "ou_1"}, "sender_type": "user"},
		"message": map[string]any{"message_id": "om_" + id, "chat_id": chat, "message_type": msgType, "content": string(c)},
	})
}

func (f *fixture) ticket(t *testing.T) {
	w := f.post(t, map[string]any{"type": "event_callback", "token": vToken,
		"event": map[string]any{"type": "app_ticket", "app_id": appID, "app_ticket": "ticket-1"}}, true)
	require.Equal(t, http.StatusOK, w.Code)
}

func TestWebhookAuthentication(t *testing.T) {
	f := newFixture(t)

	w := f.post(t, map[string]any{"type": "url_verification", "token": vToken, "challenge": "c-1"}, false)
	require.Equal(t, http.StatusOK, w.Code)
	assert.JSONEq(t, `{"challenge":"c-1"}`, w.Body.String())

	w = f.post(t, map[string]any{"type": "url_verification", "token": "wrong", "challenge": "c-1"}, false)
	assert.Equal(t, http.StatusForbidden, w.Code)

	w = f.post(t, newMessage("e0", "oc_1", "text", map[string]string{"text": "hi"}), false)
	assert.Equal(t, http.StatusForbidden, w.Code, "events must be signed")

	r := httptest.NewRequest(http.MethodPost, eventsPath, strings.NewReader(`{"type":"url_verification","token":"verify-me"}`))
	w = httptest.NewRecorder()
	f.s.Events(w, r)
	assert.Equal(t, http.StatusBadRequest, w.Code, "plain callbacks are refused when encryption is on")
	assert.Empty(t, f.Lead.Inputs())
}

func TestMessageRunsLead(t *testing.T) {
	f := newFixture(t)
	f.ticket(t)

	msg := newMessage("e1", "oc_1", "text", map[string]string{"text": "@_user_1 hi there"})
	require.Equal(t, http.StatusOK, f.post(t, msg, true).Code)
	require.Equal(t, http.StatusOK, f.post(t, msg, true).Code) // redelivered
	f.api.waitSent(t, channeltest.Reply)
	f.s.queue.Wait()

	in := f.Lead.Inputs()
	require.Len(t, in, 1)
	assert.Equal(t, lead.ChannelInput{TeamID: "t1", ChannelType: models.ChannelLark, ChannelUserID: "ou_1",
		ChatID: "oc_1", Message: "hi there"}, in[0])
	sent := f.api.find("/open-apis/im/v1/messages")
	assert.Equal(t, "Bearer tt-"+tenant, sent[0].auth)
	assert.Equal(t, "interactive", sent[0].body["msg_type"], "replies render as markdown cards")

	// /default makes the chat the push target.
	require.Equal(t, http.StatusOK, f.post(t, newMessage("e2", "oc_2", "text", map[string]string{"text": "/default"}), true).Code)
	f.api.waitSent(t, "This chat is now the default push channel.")
	var team models.Team
	require.NoError(t, f.DB.First(&team, "id = 't1'").Error)
	assert.Equal(t, "oc_2", *team.DefaultChannelChatID)

	// Another tenant's events go nowhere.
	other := newMessage("e3", "oc_9", "text", map[string]string{"text": "hi"})
	other["header"].(map[string]any)["tenant_key"] = "nobody"
	require.Equal(t, http.StatusOK, f.post(t, other, true).Code)
	f.s.queue.Wait()
	assert.Len(t, f.Lead.Inputs(), 1)
}

func TestChoiceClickAndInboundImage(t *testing.T) {
	f := newFixture(t)
	f.ticket(t)

	click := event("e4", "card.action.trigger", map[string]any{
		"operator": map[string]any{"open_id": "ou_1"},
		"action":   map[string]any{"value": map[string]any{choiceKey: "A: yes"}, "tag": "button"},
		"context":  map[string]any{"open_chat_id": "oc_1", "open_message_id": "om_c"},
	})
	w := f.post(t, click, true)
	require.Equal(t, http.StatusOK, w.Code)
	assert.JSONEq(t, `{"toast":{"type":"info","content":"✅ A: yes"}}`, w.Body.String())
	f.api.waitSent(t, channeltest.Reply)

	img := newMessage("e5", "oc_1", "image", map[string]string{"image_key": pngResource})
	require.Equal(t, http.StatusOK, f.post(t, img, true).Code)
	require.Eventually(t, func() bool { return len(f.Lead.Inputs()) == 2 }, 10*time.Second, 20*time.Millisecond)
	in := f.Lead.Inputs()
	assert.Equal(t, "A: yes", in[0].Message)
	assert.Equal(t, "User sent an image.", in[1].Message)
	require.Len(t, in[1].Attachments, 1)
	data, mime := f.Store.File(*in[1].Attachments[0].URL)
	assert.Equal(t, png, data)
	assert.Equal(t, "image/png", mime)

	// An image that cannot be fetched is answered, with nothing to run.
	require.Equal(t, http.StatusOK, f.post(t, newMessage("e6", "oc_1", "image", map[string]string{"image_key": "gone"}), true).Code)
	f.api.waitSent(t, "Sorry, I could not read that.")
	assert.Len(t, f.Lead.Inputs(), 2)
}

func TestSenderFallbacksAndStaleToken(t *testing.T) {
	f := newFixture(t)
	f.ticket(t)
	ctx := context.Background()
	out := &sender{s: f.s, tenant: tenant, chatID: "oc_1"}

	f.api.mu.Lock()
	f.api.staleOnce = true
	f.api.refuse["/open-apis/im/v1/messages#interactive"] = true
	f.api.mu.Unlock()
	require.NoError(t, out.SendText(ctx, "**bold**"))
	card := "interactive " + mustJSON(textCard("**bold**"))
	assert.Equal(t, []string{card, card, `text {"text":"**bold**"}`}, f.api.sent(),
		"a stale token is refreshed and the call retried; a refused card falls back to text")
	assert.Len(t, f.api.find("/open-apis/auth/v3/tenant_access_token"), 2)

	require.NoError(t, out.SendChoice(ctx, "Pick", []string{"A: one", "B: two"}))
	assert.Contains(t, last(f.api.sent()), "1. A: one\\n2. B: two")

	require.NoError(t, out.SendFile(ctx, f.srv.URL+"/files/pic.png", "", "cap"))
	up := f.api.find("/open-apis/im/v1/files")
	require.Len(t, up, 1)
	assert.Equal(t, "pic.png", up[0].body["file_name"])
	assert.Equal(t, "stream", up[0].body["file_type"])
	assert.Contains(t, f.api.sent(), `file {"file_key":"file_up"}`)

	require.NoError(t, out.SendImage(ctx, f.srv.URL+"/missing.png", "look"))
	assert.Equal(t, `text {"text":"look\n`+f.srv.URL+`/missing.png"}`, last(f.api.sent()))
}

func last(s []string) string { return s[len(s)-1] }

func mustJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func TestPushInstallAndTicket(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()

	assert.Contains(t, f.s.AuthorizeURL("st"), "/open-apis/authen/v1/authorize?app_id=")

	// No ticket yet: Lark is asked to resend one.
	_, err := f.s.Install(ctx, "code1")
	require.ErrorIs(t, err, errNoTicket)
	assert.Len(t, f.api.find("/open-apis/auth/v3/app_ticket/resend"), 1)

	// A rotated ticket is dropped and asked for again.
	f.s.app.saveTicket(ctx, "ticket-0")
	_, err = f.s.Install(ctx, "code1")
	require.ErrorIs(t, err, errNoTicket)
	assert.False(t, f.s.app.hasTicket(ctx))

	f.ticket(t)
	cfg, err := f.s.Install(ctx, "code1")
	require.NoError(t, err)
	assert.Equal(t, map[string]any{"tenant_key": "tk-code1"}, cfg)
	assert.Equal(t, "Bearer at-1", f.api.find("/open-apis/authen/v1/access_token")[0].auth)

	var ch models.TeamChannel
	require.NoError(t, f.DB.First(&ch, "team_id = 't1' AND channel_type = 'lark'").Error)
	sent, err := f.s.Push(ctx, &ch, "oc_1", "news")
	require.NoError(t, err)
	assert.True(t, sent)
	assert.Equal(t, []string{`text {"text":"news"}`}, f.api.sent())

	unconfigured := New(Options{Env: channeltest.New(t, config.Config{}, "").Env})
	assert.Nil(t, unconfigured.Webhooks())
	sent, err = unconfigured.Push(ctx, &ch, "oc_1", "news")
	assert.False(t, sent)
	assert.NoError(t, err)
}

func TestHelpers(t *testing.T) {
	_, err := decrypt(encryptKey, "bm90IGJsb2Nrcw==")
	assert.Error(t, err)
	plain, err := decrypt(encryptKey, encrypt(t, []byte(`{"a":1}`)))
	require.NoError(t, err)
	assert.Equal(t, `{"a":1}`, string(plain))

	c := richCard(channels.Card{}, "")
	assert.Len(t, c.Elements, 1, "an empty card still has an element")
	c = richCard(channels.Card{Title: "T", Description: "D", LinkURL: "https://x"}, "img")
	b := mustJSON(c)
	for _, part := range []string{`"title":{"tag":"plain_text","content":"T"}`, `"img_key":"img"`, `"content":"View"`, `"url":"https://x"`} {
		assert.Contains(t, b, part)
	}
	assert.Contains(t, mustJSON(choiceCard("Q", []string{"a"})), `"value":{"option":"a"}`)
	assert.Nil(t, choiceCard("Q", []string{strings.Repeat("x", maxValue+1)}), "an option a button cannot carry")
	assert.Equal(t, "hi there", strings.TrimSpace(mentions.ReplaceAllString("@_user_1 hi @_all there", "")))
}
