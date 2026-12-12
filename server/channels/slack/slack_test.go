package slack

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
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

const secret = "signing-secret"

var png = append([]byte("\x89PNG\r\n\x1a\n"), bytes.Repeat([]byte{7}, 40)...)

// fakeSlack is a scripted Web API (and file host) that records calls.
type fakeSlack struct {
	mu       sync.Mutex
	calls    []slackCall
	uploads  [][]byte
	noBlocks bool // refuse messages with blocks
	srv      *httptest.Server
}

type slackCall struct {
	method, auth string
	body         map[string]any
}

func newFakeSlack(t *testing.T) *fakeSlack {
	f := &fakeSlack{}
	f.srv = httptest.NewTLSServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeSlack) serve(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.URL.Path == "/files/pic.png" || r.URL.Path == "/private/F9":
		if r.URL.Path == "/private/F9" && r.Header.Get("Authorization") != "Bearer xoxb-1" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		_, _ = w.Write(png)
		return
	case strings.HasPrefix(r.URL.Path, "/upload/"):
		b, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.uploads = append(f.uploads, b)
		f.mu.Unlock()
		return
	case !strings.HasPrefix(r.URL.Path, "/api/"):
		http.NotFound(w, r)
		return
	}
	method := strings.TrimPrefix(r.URL.Path, "/api/")
	body := map[string]any{}
	if strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
		_ = json.NewDecoder(r.Body).Decode(&body)
	} else {
		_ = r.ParseForm()
		for k := range r.PostForm {
			body[k] = r.PostForm.Get(k)
		}
	}
	f.mu.Lock()
	f.calls = append(f.calls, slackCall{method: method, auth: r.Header.Get("Authorization"), body: body})
	noBlocks := f.noBlocks
	f.mu.Unlock()
	out := map[string]any{"ok": true}
	switch method {
	case "chat.postMessage":
		if noBlocks && body["blocks"] != nil {
			out = map[string]any{"ok": false, "error": "invalid_blocks"}
		}
	case "files.getUploadURLExternal":
		out["upload_url"], out["file_id"] = f.srv.URL+"/upload/F1", "F1"
	case "oauth.v2.access":
		if body["code"] != "good" {
			out = map[string]any{"ok": false, "error": "invalid_code"}
		} else {
			out["access_token"], out["bot_user_id"] = "xoxb-new", "UB2"
			out["team"] = map[string]any{"id": "W2", "name": "Acme"}
		}
	}
	_ = json.NewEncoder(w).Encode(out)
}

func (f *fakeSlack) find(method string) []slackCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []slackCall
	for _, c := range f.calls {
		if c.method == method {
			out = append(out, c)
		}
	}
	return out
}

// texts are the posted messages' texts.
func (f *fakeSlack) texts() []string {
	var out []string
	for _, c := range f.find("chat.postMessage") {
		out = append(out, c.body["text"].(string))
	}
	return out
}

func (f *fakeSlack) waitText(t *testing.T, text string) {
	t.Helper()
	require.Eventually(t, func() bool {
		for _, got := range f.texts() {
			if got == text {
				return true
			}
		}
		return false
	}, 10*time.Second, 20*time.Millisecond, "no %q; posted %v", text, f.texts())
}

type fixture struct {
	*channeltest.Fixture
	api *fakeSlack
	s   *Service
}

func newFixture(t *testing.T) *fixture {
	api := newFakeSlack(t)
	f := &fixture{Fixture: channeltest.New(t, config.Config{AppBaseURL: "https://app.example.com",
		Channels: config.Channels{SlackSigningSecret: secret, SlackClientID: "cid", SlackClientSecret: "cs"}},
		api.srv.URL+"/store"), api: api}
	f.Env.HTTP, f.Env.Guarded = api.srv.Client(), api.srv.Client()
	f.s = New(Options{Env: f.Env, Engine: f.Eng, Lead: f.Lead, API: api.srv.URL + "/api/", FileHost: "127.0.0.1"})
	t.Cleanup(f.s.queue.Wait)
	require.NoError(t, lead.UpsertChannelConfig(context.Background(), f.DB, "t1", models.ChannelSlack,
		map[string]any{"workspace_id": "W1", "bot_token": "xoxb-1", "bot_user_id": "UB"}, "u1"))
	return f
}

// signed is a request Slack signed at ts.
func signed(path, contentType string, body []byte, ts time.Time) *http.Request {
	r := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(body))
	r.Header.Set("Content-Type", contentType)
	stamp := strconv.FormatInt(ts.Unix(), 10)
	m := hmac.New(sha256.New, []byte(secret))
	m.Write([]byte("v0:" + stamp + ":"))
	m.Write(body)
	r.Header.Set("X-Slack-Request-Timestamp", stamp)
	r.Header.Set("X-Slack-Signature", "v0="+hex.EncodeToString(m.Sum(nil)))
	return r
}

func (f *fixture) event(t *testing.T, ev map[string]any) int {
	body, err := json.Marshal(map[string]any{"type": "event_callback", "team_id": "W1", "event": ev})
	require.NoError(t, err)
	w := httptest.NewRecorder()
	f.s.Events(w, signed(eventsPath, "application/json", body, time.Now()))
	return w.Code
}

func TestSignatureAndURLCheck(t *testing.T) {
	f := newFixture(t)
	body := []byte(`{"type":"url_verification","challenge":"ch-1"}`)

	w := httptest.NewRecorder()
	f.s.Events(w, signed(eventsPath, "application/json", body, time.Now()))
	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, "ch-1", w.Body.String())

	w = httptest.NewRecorder()
	f.s.Events(w, signed(eventsPath, "application/json", body, time.Now().Add(-10*time.Minute)))
	assert.Equal(t, http.StatusUnauthorized, w.Code, "a stale signature is a replay")

	r := signed(eventsPath, "application/json", body, time.Now())
	r.Header.Set("X-Slack-Signature", "v0=00")
	w = httptest.NewRecorder()
	f.s.Events(w, r)
	assert.Equal(t, http.StatusUnauthorized, w.Code)

	assert.Nil(t, New(Options{Env: channeltest.New(t, config.Config{}, "").Env}).Webhooks(), "no secret, no webhooks")
}

func TestMessageRunsLead(t *testing.T) {
	f := newFixture(t)
	msg := map[string]any{"type": "message", "user": "U1", "channel": "D1", "ts": "1.1",
		"text": "hi <@UB> see <https://x.example|the site> &amp; <#C1|general>"}
	require.Equal(t, http.StatusOK, f.event(t, msg))
	// The mention event of the same message, and the bot's own messages.
	mention := map[string]any{"type": "app_mention", "user": "U1", "channel": "D1", "ts": "1.1", "text": "hi <@UB>"}
	require.Equal(t, http.StatusOK, f.event(t, mention))
	require.Equal(t, http.StatusOK, f.event(t, map[string]any{"type": "message", "bot_id": "B1", "user": "UB",
		"channel": "D1", "ts": "1.2", "text": "echo"}))
	f.api.waitText(t, channeltest.Reply)
	f.s.queue.Wait()

	in := f.Lead.Inputs()
	require.Len(t, in, 1)
	assert.Equal(t, lead.ChannelInput{TeamID: "t1", ChannelType: models.ChannelSlack, ChannelUserID: "U1",
		ChatID: "D1", Message: "hi see the site & #general"}, in[0])
	post := f.api.find("chat.postMessage")[0]
	assert.Equal(t, "Bearer xoxb-1", post.auth)
	assert.Equal(t, []any{map[string]any{"type": "markdown", "text": channeltest.Reply}}, post.body["blocks"])

	require.Equal(t, http.StatusOK, f.event(t, map[string]any{"type": "message", "user": "U1", "channel": "C9",
		"ts": "1.3", "text": "/default"}))
	f.api.waitText(t, "This chat is now the default push channel.")
	var team models.Team
	require.NoError(t, f.DB.First(&team, "id = 't1'").Error)
	assert.Equal(t, "C9", *team.DefaultChannelChatID)
}

func TestChoiceClick(t *testing.T) {
	f := newFixture(t)
	payload, _ := json.Marshal(map[string]any{"type": "block_actions", "trigger_id": "tr-1",
		"team": map[string]any{"id": "W1"}, "user": map[string]any{"id": "U1"}, "channel": map[string]any{"id": "D1"},
		"actions": []any{map[string]any{"action_id": "ik_link", "value": ""}, map[string]any{"action_id": choicePrefix + "1", "value": "B: no"}}})
	body := []byte(url.Values{"payload": {string(payload)}}.Encode())
	w := httptest.NewRecorder()
	f.s.Interactions(w, signed(interactionsPath, "application/x-www-form-urlencoded", body, time.Now()))
	require.Equal(t, http.StatusOK, w.Code)
	f.api.waitText(t, channeltest.Reply)
	assert.Equal(t, "B: no", f.Lead.Inputs()[0].Message)
}

func TestFilesInAndOut(t *testing.T) {
	f := newFixture(t)
	require.Equal(t, http.StatusOK, f.event(t, map[string]any{"type": "message", "subtype": "file_share", "user": "U1",
		"channel": "D1", "ts": "2.1", "files": []any{map[string]any{"name": "a.png", "mimetype": "image/png",
			"filetype": "png", "size": len(png), "url_private_download": f.api.srv.URL + "/private/F9"}}}))
	require.Eventually(t, func() bool { return len(f.Lead.Inputs()) == 1 }, 10*time.Second, 20*time.Millisecond)
	// The lead records its input before sending the reply. Finish that
	// exchange before changing Slack's response to subsequent messages.
	f.s.queue.Wait()
	in := f.Lead.Inputs()[0]
	assert.Equal(t, channels.ImageNote, in.Message)
	require.Len(t, in.Attachments, 1)
	data, mime := f.Store.File(*in.Attachments[0].URL)
	assert.Equal(t, png, data)
	assert.Equal(t, "image/png", mime)

	out := f.s.sender(&models.TeamChannel{Config: models.NewSecretConfig(map[string]any{"bot_token": "xoxb-1"})}, "D1")
	ctx := context.Background()
	require.NoError(t, out.SendFile(ctx, f.api.srv.URL+"/files/pic.png", "", "the chart"))
	slot := f.api.find("files.getUploadURLExternal")
	require.Len(t, slot, 1)
	assert.Equal(t, "pic.png", slot[0].body["filename"])
	assert.Equal(t, strconv.Itoa(len(png)), slot[0].body["length"])
	assert.Equal(t, [][]byte{png}, f.api.uploads)
	done := f.api.find("files.completeUploadExternal")
	require.Len(t, done, 1)
	assert.Equal(t, "D1", done[0].body["channel_id"])
	assert.Equal(t, "the chart", done[0].body["initial_comment"])

	// Refused blocks fall back to text; a missing file goes as its URL.
	f.api.mu.Lock()
	f.api.noBlocks = true
	f.api.mu.Unlock()
	before := len(f.api.find("chat.postMessage"))
	require.NoError(t, out.SendText(ctx, "**bold**"))
	require.NoError(t, out.SendImage(ctx, f.api.srv.URL+"/gone.png", "look"))
	posts := f.api.find("chat.postMessage")[before:]
	require.Len(t, posts, 3)
	assert.NotNil(t, posts[0].body["blocks"])
	assert.Equal(t, "**bold**", posts[1].body["text"])
	assert.Nil(t, posts[1].body["blocks"])
	assert.Equal(t, "look\n"+f.api.srv.URL+"/gone.png", posts[len(posts)-1].body["text"])

	_, err := (&client{token: "x", http: http.DefaultClient, files: "slack.com"}).download(ctx, "https://evil.example/f", 1)
	assert.Error(t, err, "the bot token only goes to Slack")
}

func TestPushAndInstall(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	var ch models.TeamChannel
	require.NoError(t, f.DB.First(&ch, "team_id = 't1' AND channel_type = 'slack'").Error)
	sent, err := f.s.Push(ctx, &ch, "C1", "news")
	require.NoError(t, err)
	assert.True(t, sent)
	assert.Equal(t, []string{"news"}, f.api.texts())

	cfg, err := f.s.Install(ctx, "good")
	require.NoError(t, err)
	assert.Equal(t, map[string]any{"workspace_id": "W2", "workspace_name": "Acme", "bot_token": "xoxb-new", "bot_user_id": "UB2"}, cfg)
	exchange := f.api.find("oauth.v2.access")[0]
	assert.Equal(t, "https://app.example.com/oauth/callback", exchange.body["redirect_uri"])
	assert.Empty(t, exchange.auth, "the exchange carries no token")
	_, err = f.s.Install(ctx, "bad")
	assert.Error(t, err)

	u := f.s.AuthorizeURL("st")
	assert.Contains(t, u, "https://slack.com/oauth/v2/authorize?")
	assert.Contains(t, u, "state=st")
	assert.Contains(t, u, "redirect_uri=https%3A%2F%2Fapp.example.com%2Foauth%2Fcallback")

	// A caption too long for a file comment follows the file.
	out := f.s.sender(&ch, "C1")
	long := strings.Repeat("c", maxComment+1)
	require.NoError(t, out.SendFile(ctx, f.api.srv.URL+"/files/pic.png", "", long))
	done := f.api.find("files.completeUploadExternal")
	assert.Nil(t, done[len(done)-1].body["initial_comment"])
	texts := f.api.texts()
	assert.Equal(t, long, texts[len(texts)-1])

	// Text past one message's markdown limit goes as several messages.
	require.NoError(t, out.SendText(ctx, strings.Repeat("a", maxMarkdown-10)+"\n"+strings.Repeat("b", 20)))
	texts = f.api.texts()
	assert.Equal(t, strings.Repeat("b", 20), texts[len(texts)-1], "split after the line break")
	assert.Len(t, texts, 4)
}

func TestHelpers(t *testing.T) {
	assert.Equal(t, "see https://x.example/a and @here", clean("see <https://x.example/a> and <!here>"))
	assert.Equal(t, "team", clean("<!subteam^S1|team>"))
	assert.Equal(t, "fix:\n    if  x:\n        y", clean("<@UB> fix:\n    if  x:\n        y"), "code keeps its spaces")
	assert.Equal(t, "mail a@b.c", clean("mail <mailto:a@b.c|a@b.c>"))
	assert.Nil(t, choiceBlocks("Q", []string{strings.Repeat("x", maxButtonValue+1)}))
	assert.Len(t, choiceBlocks("Q", []string{"a", "b"}), 2)
	assert.Len(t, cardBlocks(channels.Card{}), 1, "an empty card still has a block")
	assert.Len(t, cardBlocks(channels.Card{Title: "T", Description: "D", ImageURL: "https://i", LinkURL: "https://l"}), 4)
}
