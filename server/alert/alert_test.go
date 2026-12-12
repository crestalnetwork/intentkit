package alert

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"

	"github.com/crestalnetwork/intentkit/server/config"
)

// fakeAPI records the requests and answers them with reply and status
// (200 by default), or fails.
type fakeAPI struct {
	reply  string
	status int
	fail   error
	urls   []string
	auth   []string
	sent   []map[string]any
}

func (f *fakeAPI) RoundTrip(r *http.Request) (*http.Response, error) {
	f.urls = append(f.urls, r.URL.String())
	f.auth = append(f.auth, r.Header.Get("Authorization"))
	var body map[string]any
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		return nil, err
	}
	f.sent = append(f.sent, body)
	if f.fail != nil {
		return nil, f.fail
	}
	status := f.status
	if status == 0 {
		status = http.StatusOK
	}
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(f.reply)), Header: http.Header{}}, nil
}

func newSender(t *testing.T, cfg config.Alert, api *fakeAPI) *Sender {
	return New(cfg, &http.Client{Transport: api}, zaptest.NewLogger(t))
}

var sample = []Attachment{{Color: ColorDanger, Title: "Checks <found> issues", Text: "a & b",
	Fields: []Field{{Title: "Orphaned Events", Value: "Failed (1 issue)", Short: true}}}}

func TestSlack(t *testing.T) {
	api := &fakeAPI{reply: `{"ok":true}`}
	s := newSender(t, config.Alert{SlackToken: "xoxb-secret", SlackChannel: "C1"}, api)
	require.NoError(t, s.Send(context.Background(), ChannelMention+" Results", sample...))
	require.Len(t, api.sent, 1)
	assert.Equal(t, slackPostURL, api.urls[0])
	assert.Equal(t, "Bearer xoxb-secret", api.auth[0])
	assert.Equal(t, "C1", api.sent[0]["channel"])
	assert.Equal(t, "<!channel> Results", api.sent[0]["text"])
	assert.Equal(t, []any{map[string]any{"color": "danger", "title": "Checks <found> issues", "text": "a & b",
		"fields": []any{map[string]any{"title": "Orphaned Events", "value": "Failed (1 issue)", "short": true}}}},
		api.sent[0]["attachments"])

	api.reply = `{"ok":false,"error":"channel_not_found"}`
	err := s.Send(context.Background(), "x")
	require.ErrorContains(t, err, "channel_not_found")
	assert.NotContains(t, err.Error(), "xoxb-secret")
}

func TestTelegramWinsAndKeepsTokenSecret(t *testing.T) {
	api := &fakeAPI{reply: `{"ok":true}`}
	cfg := config.Alert{TelegramBotToken: "123:secret", TelegramChatID: "-100", SlackToken: "xoxb", SlackChannel: "C1"}
	s := newSender(t, cfg, api)
	require.NoError(t, s.Send(context.Background(), ChannelMention+" Results", sample...))
	require.Len(t, api.sent, 1)
	assert.Equal(t, "https://api.telegram.org/bot123:secret/sendMessage", api.urls[0])
	assert.Equal(t, "-100", api.sent[0]["chat_id"])
	assert.Equal(t, "HTML", api.sent[0]["parse_mode"])
	assert.Equal(t, "<b>Results</b>\n\n🔴 <b>Checks &lt;found&gt; issues</b>\na &amp; b\n• <b>Orphaned Events</b>: Failed (1 issue)",
		api.sent[0]["text"])

	// A plain message stays plain text.
	require.NoError(t, s.Send(context.Background(), "hello <there>"))
	assert.Equal(t, "hello <there>", api.sent[1]["text"])
	assert.NotContains(t, api.sent[1], "parse_mode")

	// Errors keep the API's reason and never quote the token-bearing URL.
	for reason, api := range map[string]*fakeAPI{
		"telegram sendMessage failed": {fail: errors.New("connection refused")},
		"chat not found":              {status: http.StatusBadRequest, reply: `{"ok":false,"description":"Bad Request: chat not found"}`},
		"Forbidden":                   {reply: `{"ok":false,"description":"Forbidden"}`},
	} {
		err := newSender(t, cfg, api).Send(context.Background(), "x")
		require.ErrorContains(t, err, reason)
		assert.NotContains(t, err.Error(), "secret")
	}
}

func TestTelegramTruncates(t *testing.T) {
	text := telegramText(strings.Repeat("é", telegramMaxRunes+10), nil)
	assert.Equal(t, telegramMaxRunes, len([]rune(text)))
}

func TestUnconfiguredOnlyLogs(t *testing.T) {
	api := &fakeAPI{}
	require.NoError(t, newSender(t, config.Alert{SlackToken: "xoxb"}, api).Send(context.Background(), "x", sample...))
	assert.Empty(t, api.sent)
	var nilSender *Sender
	require.NoError(t, nilSender.Send(context.Background(), "x"))
}
