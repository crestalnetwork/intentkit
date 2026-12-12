package wechat

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/crestalnetwork/intentkit/server/config"
	"github.com/crestalnetwork/intentkit/server/internal/channeltest"
	"github.com/crestalnetwork/intentkit/server/internal/secrettest"
	"github.com/crestalnetwork/intentkit/server/internal/testdb"
	"github.com/crestalnetwork/intentkit/server/lead"
	"github.com/crestalnetwork/intentkit/server/models"
	"github.com/crestalnetwork/intentkit/server/secret"
)

var png = append([]byte("\x89PNG\r\n\x1a\n"), bytes.Repeat([]byte{7}, 40)...)

// fakeILink is a scripted iLink API plus CDN that records calls.
type fakeILink struct {
	mu      sync.Mutex
	calls   []ilinkCall
	updates chan []message
	polls   int
	ret     map[string]int    // path -> ret to answer
	blobs   map[string][]byte // download param -> ciphertext
	uploads [][]byte
}

type ilinkCall struct {
	path    string
	headers http.Header
	body    map[string]any
}

func newFakeILink(t *testing.T) (*fakeILink, *httptest.Server) {
	f := &fakeILink{updates: make(chan []message, 8), ret: map[string]int{}, blobs: map[string][]byte{}}
	srv := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(srv.Close)
	return f, srv
}

func (f *fakeILink) serve(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/c2c/upload":
		body, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.uploads = append(f.uploads, body)
		w.Header().Set("X-Encrypted-Param", fmt.Sprintf("dl-%d", len(f.uploads)))
		f.mu.Unlock()
		return
	case "/c2c/download":
		f.mu.Lock()
		blob := f.blobs[r.URL.Query().Get("encrypted_query_param")]
		f.mu.Unlock()
		_, _ = w.Write(blob)
		return
	case "/files/pic.png":
		_, _ = w.Write(png)
		return
	}
	if !strings.HasPrefix(r.URL.Path, "/ilink/") {
		http.NotFound(w, r)
		return
	}
	body := map[string]any{}
	_ = json.NewDecoder(r.Body).Decode(&body)
	f.mu.Lock()
	f.calls = append(f.calls, ilinkCall{path: r.URL.Path, headers: r.Header.Clone(), body: body})
	ret := f.ret[r.URL.Path]
	f.mu.Unlock()
	out := map[string]any{"ret": ret}
	switch r.URL.Path {
	case "/ilink/bot/getupdates":
		var batch []message
		select {
		case batch = <-f.updates:
		case <-time.After(100 * time.Millisecond):
		case <-r.Context().Done():
			return
		}
		f.mu.Lock()
		f.polls++
		out["msgs"], out["get_updates_buf"] = batch, fmt.Sprintf("buf-%d", f.polls)
		f.mu.Unlock()
	case "/ilink/bot/getconfig":
		out["typing_ticket"] = "tk"
	case "/ilink/bot/getuploadurl":
		out["upload_param"] = "up-1"
	}
	_ = json.NewEncoder(w).Encode(out)
}

func (f *fakeILink) find(path string) []ilinkCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []ilinkCall
	for _, c := range f.calls {
		if c.path == path {
			out = append(out, c)
		}
	}
	return out
}

// texts are the texts sent to a user.
func (f *fakeILink) texts(to string) []string {
	var out []string
	for _, c := range f.find("/ilink/bot/sendmessage") {
		msg := c.body["msg"].(map[string]any)
		it := msg["item_list"].([]any)[0].(map[string]any)
		if ti, ok := it["text_item"].(map[string]any); ok && msg["to_user_id"] == to {
			out = append(out, ti["text"].(string))
		}
	}
	return out
}

// waitText waits for text to reach a user.
func (f *fakeILink) waitText(t *testing.T, to, text string) {
	t.Helper()
	require.Eventually(t, func() bool {
		for _, got := range f.texts(to) {
			if got == text {
				return true
			}
		}
		return false
	}, 10*time.Second, 20*time.Millisecond, "no %q to %s; sent %v", text, to, f.texts(to))
}

type fixture struct {
	*channeltest.Fixture
	api *fakeILink
	srv *httptest.Server
}

func newFixture(t *testing.T) *fixture {
	api, srv := newFakeILink(t)
	return &fixture{Fixture: channeltest.New(t, config.Config{AppBaseURL: "https://app.example.com"}, srv.URL+"/store"),
		api: api, srv: srv}
}

// last is the latest prepared lead run.
func (f *fixture) last() lead.ChannelInput {
	in := f.Lead.Inputs()
	return in[len(in)-1]
}

func (f *fixture) channel(t *testing.T, token string) {
	_, err := lead.SetChannel(context.Background(), f.DB, "t1", models.ChannelWechat, map[string]any{
		"bot_token": token, "baseurl": f.srv.URL + "/", "ilink_bot_id": "bot1", "user_id": "wx-owner"}, "u1")
	require.NoError(t, err)
}

// start runs a service until the test ends.
func (f *fixture) start(t *testing.T) *Service {
	s := New(Options{Env: f.Env, Engine: f.Eng, Lead: f.Lead, CDN: f.srv.URL + "/c2c"})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { s.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	return s
}

func textMessage(id int64, from, contextToken, text string) message {
	return message{MessageID: id, FromUserID: from, MessageType: 1, ContextToken: contextToken,
		ItemList: []item{{Type: itemText, TextItem: &textItem{Text: text}}}}
}

func channelData(t *testing.T, db *gorm.DB) map[string]any {
	var d models.TeamChannelData
	require.NoError(t, db.Find(&d, "team_id = 't1' AND channel_type = 'wechat'").Error)
	return d.Data.Data
}

func TestPollRunsLeadAndResumesFromCursor(t *testing.T) {
	f := newFixture(t)
	f.channel(t, "tok")
	s := New(Options{Env: f.Env, Engine: f.Eng, Lead: f.Lead, CDN: f.srv.URL + "/c2c"})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { s.Run(ctx); close(done) }()

	f.api.updates <- []message{textMessage(7, "wx-u", "ctx-1", "hi")}
	f.api.waitText(t, "wx-u", channeltest.Reply)
	// The bot's own messages are ignored.
	f.api.updates <- []message{{FromUserID: "bot1", MessageType: messageTypeBot,
		ItemList: []item{{Type: itemText, TextItem: &textItem{Text: "echo"}}}}}
	require.Eventually(t, func() bool { return len(f.api.find("/ilink/bot/getupdates")) > 4 }, 5*time.Second, 10*time.Millisecond)

	in := f.last()
	assert.Equal(t, lead.ChannelInput{TeamID: "t1", ChannelType: models.ChannelWechat, ChannelUserID: "wx-u",
		ChatID: "wx-u", Message: "hi"}, in)
	assert.Len(t, f.Lead.Inputs(), 1)
	reply := f.api.find("/ilink/bot/sendmessage")[0]
	assert.Equal(t, "Bearer tok", reply.headers.Get("Authorization"))
	assert.Equal(t, "ctx-1", reply.body["msg"].(map[string]any)["context_token"])
	assert.NotEmpty(t, f.api.find("/ilink/bot/sendtyping"), "typing while the lead runs")

	cancel()
	<-done
	data := channelData(t, f.DB)
	assert.Nil(t, data["context_token"], "only the push target's token is kept")
	saved := data["cursor"].(map[string]any)
	assert.Equal(t, account{token: "tok"}.login(), saved["login"])

	// The next owner resumes from the saved cursor.
	polls := len(f.api.find("/ilink/bot/getupdates"))
	f.start(t)
	require.Eventually(t, func() bool { return len(f.api.find("/ilink/bot/getupdates")) > polls }, 5*time.Second, 10*time.Millisecond)
	assert.Equal(t, saved["buf"], f.api.find("/ilink/bot/getupdates")[polls].body["get_updates_buf"])
}

func TestRedeliveredMessageDropped(t *testing.T) {
	f := newFixture(t)
	f.Env.Redis = testdb.Redis(t)
	s := New(Options{Env: f.Env, Engine: f.Eng, Lead: f.Lead})
	e := &entry{team: "t1", c: &client{account: account{token: "tok", base: f.srv.URL, botID: "bot1"}, http: http.DefaultClient},
		tickets: map[string]string{}}
	id := time.Now().UnixNano()
	s.dispatch(context.Background(), e, textMessage(id, "wx-u", "c", "hi"))
	s.dispatch(context.Background(), e, textMessage(id, "wx-u", "c", "hi"))
	s.dispatch(context.Background(), e, textMessage(0, "wx-u", "c", "no id"))
	s.queue.Wait()
	assert.Len(t, f.Lead.Inputs(), 2)
}

func TestDefaultCommandAndWindowNotice(t *testing.T) {
	f := newFixture(t)
	f.channel(t, "tok")
	s := f.start(t)
	ctx := context.Background()

	f.api.updates <- []message{textMessage(1, "wx-u", "ctx-1", "/default")}
	f.api.waitText(t, "wx-u", "This chat is now the default push channel.")
	var team models.Team
	require.NoError(t, f.DB.First(&team, "id = 't1'").Error)
	assert.Equal(t, "wx-u", *team.DefaultChannelChatID)
	require.Eventually(t, func() bool { _, ok := channelData(t, f.DB)[sessionKey]; return ok }, 5*time.Second, 10*time.Millisecond)

	// Not due yet.
	s.noticeExpiring(ctx)
	assert.Len(t, f.Lead.Inputs(), 0)

	setSession := func(user string, last int64) {
		require.NoError(t, f.DB.Exec(`UPDATE team_channel_data SET data = jsonb_set(data, '{wechat_session}', ?::jsonb)
			WHERE team_id = 't1' AND channel_type = 'wechat'`,
			fmt.Sprintf(`{"user": %q, "last_user_message_at": %d}`, user, last)).Error)
	}
	due := time.Now().Add(-sessionWindow + 20*time.Minute).UnixMilli()
	// A window of someone who is no longer the push target gets none.
	setSession("wx-other", due)
	s.noticeExpiring(ctx)
	assert.Len(t, f.Lead.Inputs(), 0)

	setSession("wx-u", due)
	s.noticeExpiring(ctx)
	f.api.waitText(t, "wx-u", channeltest.Reply)
	assert.Equal(t, lead.WechatSessionExpiring, f.last().SystemTrigger)
	assert.Equal(t, true, channelData(t, f.DB)[sessionKey].(map[string]any)["warned"])

	// One notice per window.
	s.noticeExpiring(ctx)
	s.queue.Wait()
	assert.Len(t, f.Lead.Inputs(), 1)

	// A closed window gets none.
	setSession("wx-u", time.Now().Add(-sessionWindow-time.Minute).UnixMilli())
	s.noticeExpiring(ctx)
	s.queue.Wait()
	assert.Len(t, f.Lead.Inputs(), 1)
}

func encrypted(t *testing.T, data []byte) (keyHex string, blob []byte) {
	key := bytes.Repeat([]byte{9}, 16)
	blob, err := ecbEncrypt(key, data)
	require.NoError(t, err)
	return hex.EncodeToString(key), blob
}

func TestInboundMediaBecomesAttachments(t *testing.T) {
	f := newFixture(t)
	f.channel(t, "tok")
	f.start(t)
	keyHex, blob := encrypted(t, png)
	_, voice := encrypted(t, []byte("#!SILK_V3 not really"))
	f.api.mu.Lock()
	f.api.blobs["img"], f.api.blobs["voice"] = blob, voice
	f.api.mu.Unlock()

	f.api.updates <- []message{{FromUserID: "wx-u", MessageType: 1, ContextToken: "c", ItemList: []item{
		{Type: itemImage, ImageItem: &imageItem{mediaItem: mediaItem{Media: cdnMedia{EncryptQueryParam: "img"}, AESKeyHex: keyHex}}},
		{Type: itemVoice, VoiceItem: &voiceItem{mediaItem: mediaItem{Media: cdnMedia{EncryptQueryParam: "voice",
			AESKey: base64.StdEncoding.EncodeToString([]byte(keyHex))}}, Duration: 3}},
	}}}
	require.Eventually(t, func() bool { return len(f.Lead.Inputs()) == 1 }, 10*time.Second, 20*time.Millisecond)

	in := f.last()
	assert.Equal(t, "User sent an image. User sent a voice message (3 seconds).", in.Message)
	require.Len(t, in.Attachments, 2)
	assert.Equal(t, models.AttachmentImage, in.Attachments[0].Type)
	key := f.Store.Relative(*in.Attachments[0].URL)
	data, mime := f.Store.File(*in.Attachments[0].URL)
	assert.Equal(t, png, data)
	assert.Equal(t, "image/png", mime)
	assert.True(t, strings.HasPrefix(key, "wechat/t1/image/") && strings.HasSuffix(key, ".png"), key)
	if !transcoders() {
		// Without the transcoders the voice goes as its SILK file.
		assert.Equal(t, models.AttachmentFile, in.Attachments[1].Type)
		assert.True(t, strings.HasSuffix(*in.Attachments[1].URL, ".silk"))
	}
}

func TestUnreadableMediaIsAnswered(t *testing.T) {
	f := newFixture(t)
	f.channel(t, "tok")
	f.start(t)
	f.api.updates <- []message{{FromUserID: "wx-u", MessageType: 1, ContextToken: "c", ItemList: []item{
		{Type: itemImage, ImageItem: &imageItem{mediaItem: mediaItem{Media: cdnMedia{EncryptQueryParam: "missing"}}}},
	}}}
	f.api.waitText(t, "wx-u", "Sorry, I could not read that.")
	assert.Empty(t, f.Lead.Inputs())
}

func TestLoginUsedTwicePolledOnce(t *testing.T) {
	f := newFixture(t)
	f.channel(t, "tok")
	require.NoError(t, f.DB.Create(&models.Team{ID: "t2", Name: "t2", Plan: "free"}).Error)
	_, err := lead.SetChannel(context.Background(), f.DB, "t2", models.ChannelWechat, map[string]any{
		"bot_token": "tok", "baseurl": f.srv.URL, "ilink_bot_id": "bot1", "user_id": "wx-owner"}, "u1")
	require.NoError(t, err)
	s := New(Options{Env: f.Env, Engine: f.Eng, Lead: f.Lead})
	defer s.pollers.Close()
	s.sync(context.Background())
	assert.ElementsMatch(t, []string{"t1"}, s.teams())
}

// Bot tokens are stored sealed and compared opened, so a login used by
// two teams is still polled once.
func TestSealedTokens(t *testing.T) {
	secrettest.Use(t, "k1")
	f := newFixture(t)
	f.channel(t, "tok")
	require.NoError(t, f.DB.Create(&models.Team{ID: "t2", Name: "t2", Plan: "free"}).Error)
	_, err := lead.SetChannel(context.Background(), f.DB, "t2", models.ChannelWechat, map[string]any{
		"bot_token": "tok", "baseurl": f.srv.URL + "/", "ilink_bot_id": "bot1", "user_id": "wx-owner"}, "u1")
	require.NoError(t, err)
	var stored []string
	require.NoError(t, f.DB.Raw("SELECT config->>'bot_token' FROM team_channels ORDER BY team_id").Scan(&stored).Error)
	require.Len(t, stored, 2)
	assert.True(t, secret.IsSealed(stored[0]))
	assert.NotEqual(t, stored[0], stored[1])

	s := New(Options{Env: f.Env, Engine: f.Eng, Lead: f.Lead})
	defer s.pollers.Close()
	s.sync(context.Background())
	assert.ElementsMatch(t, []string{"t1"}, s.teams())
	assert.Equal(t, "tok", s.bots["t1"].c.token)
}

func TestSendMediaThroughCDN(t *testing.T) {
	f := newFixture(t)
	s := New(Options{Env: f.Env, Engine: f.Eng, Lead: f.Lead, CDN: f.srv.URL + "/c2c"})
	e := &entry{team: "t1", c: &client{account: account{token: "tok", base: f.srv.URL, botID: "bot1"}, http: http.DefaultClient},
		tickets: map[string]string{}}
	out := &sender{s: s, e: e, to: "wx-u", context: "c1"}
	ctx := context.Background()

	require.NoError(t, out.SendFile(ctx, f.srv.URL+"/files/pic.png?x=1", "", "a caption"))
	up := f.api.find("/ilink/bot/getuploadurl")
	require.Len(t, up, 1)
	assert.EqualValues(t, len(png), up[0].body["rawsize"])
	assert.EqualValues(t, uploadFile, up[0].body["media_type"])
	sent := f.api.find("/ilink/bot/sendmessage")
	require.Len(t, sent, 2)
	msg := sent[0].body["msg"].(map[string]any)
	assert.Equal(t, "", msg["from_user_id"], "media leaves the sender empty")
	fi := msg["item_list"].([]any)[0].(map[string]any)["file_item"].(map[string]any)
	assert.Equal(t, "pic.png", fi["file_name"])
	media := fi["media"].(map[string]any)
	assert.Equal(t, "dl-1", media["encrypt_query_param"])
	// The CDN holds the file encrypted with the key sent along.
	key, err := decodeKey(media["aes_key"].(string))
	require.NoError(t, err)
	plain, err := ecbDecrypt(key, f.api.uploads[0])
	require.NoError(t, err)
	assert.Equal(t, png, plain)
	assert.Equal(t, []string{"a caption"}, f.api.texts("wx-u"))

	// A file that cannot be fetched goes as its URL.
	require.NoError(t, out.SendImage(ctx, f.srv.URL+"/missing.png", "look"))
	assert.Equal(t, "look\n"+f.srv.URL+"/missing.png", f.api.texts("wx-u")[1])

	require.NoError(t, out.SendChoice(ctx, "Pick", []string{"A: one", "B: two"}))
	assert.Equal(t, "❓ Pick\n1. A: one\n2. B: two", f.api.texts("wx-u")[2])
}

func TestPush(t *testing.T) {
	f := newFixture(t)
	f.channel(t, "tok")
	f.Env.Config.Channels.WechatBaseURL = "https://cdn.example.com/"
	s := New(Options{Env: f.Env, Engine: f.Eng, Lead: f.Lead})
	ctx := context.Background()
	var ch models.TeamChannel
	require.NoError(t, f.DB.First(&ch, "team_id = 't1' AND channel_type = 'wechat'").Error)

	sent, err := s.Push(ctx, &ch, "wx-u", "hi")
	require.NoError(t, err)
	assert.False(t, sent, "no context token before the first message")

	require.NoError(t, models.MergeChannelData(ctx, f.DB, "t1", models.ChannelWechat, nil, map[string]any{"context_token": "ctx-9"}))
	sent, err = s.Push(ctx, &ch, "wx-u", "see https://app.example.com/post/p1")
	require.NoError(t, err)
	assert.True(t, sent)
	assert.Equal(t, []string{"see https://cdn.example.com/post/p1"}, f.api.texts("wx-u"))
	call := f.api.find("/ilink/bot/sendmessage")[0]
	assert.Equal(t, "ctx-9", call.body["msg"].(map[string]any)["context_token"])
	uin, err := base64.StdEncoding.DecodeString(call.headers.Get("X-WECHAT-UIN"))
	require.NoError(t, err)
	assert.NotEmpty(t, uin)

	f.api.mu.Lock()
	f.api.ret["/ilink/bot/sendmessage"] = retWindowClosed
	f.api.mu.Unlock()
	_, err = s.Push(ctx, &ch, "wx-u", "late")
	assert.ErrorIs(t, err, lead.ErrWindowClosed)
}

func TestDisabledChannelStopsPolling(t *testing.T) {
	f := newFixture(t)
	f.channel(t, "tok")
	s := f.start(t)
	require.Eventually(t, func() bool { return s.pollers.Running("t1") }, 5*time.Second, 10*time.Millisecond)

	require.NoError(t, f.DB.Exec(`UPDATE team_channels SET enabled = false WHERE team_id = 't1'`).Error)
	s.sync(context.Background())
	assert.Nil(t, s.entry("t1"))
	require.Eventually(t, func() bool { return !s.pollers.Running("t1") }, 5*time.Second, 10*time.Millisecond)
}

func TestHelpers(t *testing.T) {
	key := bytes.Repeat([]byte{1}, 16)
	for _, n := range []int{0, 15, 16, 33} {
		enc, err := ecbEncrypt(key, bytes.Repeat([]byte{'x'}, n))
		require.NoError(t, err)
		assert.Len(t, enc, (n/16+1)*16)
		dec, err := ecbDecrypt(key, enc)
		require.NoError(t, err)
		assert.Equal(t, bytes.Repeat([]byte{'x'}, n), dec)
	}
	_, err := ecbDecrypt(key, []byte("short"))
	assert.Error(t, err)

	h := hex.EncodeToString(key)
	for _, enc := range []string{h, base64.StdEncoding.EncodeToString([]byte(h)), base64.StdEncoding.EncodeToString(key)} {
		k, err := decodeKey(enc)
		require.NoError(t, err)
		assert.Equal(t, key, k)
	}
	_, err = decodeKey("nope")
	assert.Error(t, err)

	s := &Service{cdn: "https://cdn.test/c2c"}
	assert.Equal(t, "https://cdn.test/c2c/download?encrypted_query_param=a%2Bb", s.downloadURL(cdnMedia{EncryptQueryParam: "a+b"}))
	assert.Equal(t, "https://x/y?k=1&encrypted_query_param=p", s.downloadURL(cdnMedia{URL: "https://x/y?k=1", EncryptQueryParam: "p"}))
	assert.Equal(t, "https://x/raw", s.downloadURL(cdnMedia{URL: "https://x/raw"}))

}
