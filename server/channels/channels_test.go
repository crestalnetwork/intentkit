package channels_test

import (
	"bytes"
	"context"
	"errors"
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
	"go.uber.org/zap"

	"github.com/crestalnetwork/intentkit/server/channels"
	"github.com/crestalnetwork/intentkit/server/internal/testdb"
	"github.com/crestalnetwork/intentkit/server/models"
)

type recorder struct{ got []string }

func (r *recorder) SendText(_ context.Context, text string) error {
	r.got = append(r.got, "text:"+text)
	return nil
}
func (r *recorder) SendImage(_ context.Context, url, caption string) error {
	r.got = append(r.got, "image:"+url+"|"+caption)
	return nil
}
func (r *recorder) SendVideo(_ context.Context, url, caption string) error {
	r.got = append(r.got, "video:"+url+"|"+caption)
	return nil
}
func (r *recorder) SendFile(_ context.Context, url, name, caption string) error {
	r.got = append(r.got, "file:"+url+"|"+name+"|"+caption)
	return nil
}
func (r *recorder) SendCard(_ context.Context, c channels.Card) error {
	r.got = append(r.got, fmt.Sprintf("card:%s|%s|%s|%s|%s", c.Title, c.Description, c.ImageURL, c.LinkURL, c.Label))
	return nil
}
func (r *recorder) SendChoice(_ context.Context, q string, opts []string) error {
	r.got = append(r.got, "choice:"+q+"|"+strings.Join(opts, ";"))
	return nil
}

func TestDispatch(t *testing.T) {
	errType := models.SysThreadBusy
	frames := []models.ChatMessage{
		{AuthorType: models.AuthorThinking, Message: "hidden"},
		{AuthorType: models.AuthorTool, Pending: true, ToolCalls: models.NewJSONB([]models.ToolCall{
			{Name: "web_search", DisplayMessage: "Searching the web"},
			{Name: "fetch"},
			{Name: "write_todos", Parameters: map[string]any{"todos": []any{
				map[string]any{"content": "Plan", "status": "in_progress"},
				map[string]any{"content": "Ship", "status": "pending"},
			}}},
		})},
		// Result messages only contribute attachments; values built in
		// process keep their Go types (map[string]string).
		{AuthorType: models.AuthorTool, Message: "raw result", Attachments: models.NewJSONB([]models.Attachment{
			{Type: models.AttachmentImage, URL: new("https://cdn/x.png"), LeadText: new("pic")},
		})},
		{AuthorType: models.AuthorAgent, Message: "Done.", Attachments: models.NewJSONB([]models.Attachment{
			{Type: models.AttachmentCard, URL: new("https://site/p"), JSON: map[string]any{
				"title": "Post", "description": nil, "label": "Read", "image_url": "https://cdn/c.png"}},
			{Type: models.AttachmentChoice, LeadText: new("Pick one"), JSON: map[string]any{
				"a": map[string]string{"title": "A", "content": "first"},
				"b": map[string]string{"title": "B", "content": ""},
			}},
			{Type: models.AttachmentFile, URL: new("https://cdn/r.pdf"), JSON: map[string]any{"name": "report.pdf"}},
			{Type: models.AttachmentLink, URL: new("https://ignored")},
		})},
		{AuthorType: models.AuthorSystem, Message: "Busy", ErrorType: &errType},
		{AuthorType: models.AuthorSystem, Message: "Note"},
	}
	r := &recorder{}
	for i := range frames {
		channels.Dispatch(context.Background(), &frames[i], r, zap.NewNop())
	}
	assert.Equal(t, []string{
		"text:🔧 Searching the web\n🔧 Running fetch...\n📋 0/2\n🔄 Plan\n⬜ Ship",
		"image:https://cdn/x.png|pic",
		"text:Done.",
		"card:Post||https://cdn/c.png|https://site/p|Read",
		"choice:Pick one|A: first;B",
		"file:https://cdn/r.pdf|report.pdf|",
		"text:❌ Busy",
		"text:ℹ️ Note",
	}, r.got)
}

func TestTodoProgressLine(t *testing.T) {
	r := &recorder{}
	channels.Dispatch(context.Background(), &models.ChatMessage{AuthorType: models.AuthorTool, Pending: true,
		ToolCalls: models.NewJSONB([]models.ToolCall{{Name: "write_todos", Parameters: map[string]any{"todos": []any{
			map[string]any{"content": "Plan", "status": "completed"},
			map[string]any{"content": "Ship", "status": "in_progress"},
		}}}})}, r, zap.NewNop())
	assert.Equal(t, []string{"text:📋 1/2 · 🔄 Ship"}, r.got)
}

// pollLog records the keys pollers ran.
type pollLog struct {
	mu   sync.Mutex
	runs []string
}

func (l *pollLog) run(ctx context.Context, key string) {
	l.mu.Lock()
	l.runs = append(l.runs, key)
	l.mu.Unlock()
	<-ctx.Done()
}

func (l *pollLog) count() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.runs)
}

func TestPollersWithoutRedisRunEverything(t *testing.T) {
	var log pollLog
	p := channels.NewPollers(nil, "test", time.Second, zap.NewNop(), log.run)
	p.Start(context.Background(), []string{"a", "b"})
	p.Start(context.Background(), []string{"a", "b"})
	require.Eventually(t, func() bool { return log.count() == 2 }, time.Second, 5*time.Millisecond)
	assert.True(t, p.Running("a"))
	p.Stop("a")
	require.Eventually(t, func() bool { return !p.Running("a") }, time.Second, 5*time.Millisecond)
	p.Close()
	assert.False(t, p.Running("b"))
	p.Start(context.Background(), []string{"c"})
	assert.False(t, p.Running("c"), "closed pollers start nothing")
}

func TestPollersRedis(t *testing.T) {
	rdb := testdb.Redis(t)
	ctx := context.Background()
	key := "test-" + time.Now().Format("150405.000000")
	var la, lb pollLog
	a := channels.NewPollers(rdb, "test", 300*time.Millisecond, zap.NewNop(), la.run)
	b := channels.NewPollers(rdb, "test", 300*time.Millisecond, zap.NewNop(), lb.run)
	defer b.Close()

	a.Start(ctx, []string{key})
	b.Start(ctx, []string{key})
	require.Eventually(t, func() bool { return la.count() == 1 }, time.Second, 5*time.Millisecond)
	// a renews its lease past the TTL; b keeps out.
	time.Sleep(500 * time.Millisecond)
	b.Start(ctx, []string{key})
	assert.True(t, a.Running(key))
	assert.False(t, b.Running(key))
	assert.Equal(t, 0, lb.count())

	// A stopped poller releases its lease at once.
	a.Stop(key)
	require.Eventually(t, func() bool { return !a.Running(key) }, time.Second, 5*time.Millisecond)
	b.Start(ctx, []string{key})
	assert.True(t, b.Running(key))

	// A poller whose lease was taken over stops.
	require.NoError(t, rdb.Set(ctx, "intentkit:lease:test:"+key, "someone-else", time.Second).Err())
	require.Eventually(t, func() bool { return !b.Running(key) }, 2*time.Second, 10*time.Millisecond)
	a.Close()
}

func TestRetry(t *testing.T) {
	r := channels.Retry{Log: zap.NewNop(), What: "poll"}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	assert.False(t, r.Failed(ctx, errors.New("x"), 0), "a canceled wait stops the poller")
	r.Succeeded()
}

func TestMediaHelpers(t *testing.T) {
	png := append([]byte("\x89PNG\r\n\x1a\n"), make([]byte, 40)...)
	assert.Equal(t, "a.png", channels.WithExtension("a", png))
	assert.Equal(t, "a.txt", channels.WithExtension("a.txt", png))
	assert.Equal(t, "report.pdf", channels.FileName("https://x/files/report.pdf?sig=1#f"))
	assert.Equal(t, "file", channels.FileName("https://x/"))
	assert.Equal(t, "jpg", channels.Extension("image/jpeg; charset=binary"))
	assert.Empty(t, channels.Extension("image/heic"))
	assert.Equal(t, "pdf", channels.NameExtension("A.PDF"))

	img, voice := "User sent an image.", "User sent a voice message (3 seconds)."
	atts := []models.Attachment{{Type: models.AttachmentImage, LeadText: &img}, {Type: models.AttachmentAudio, LeadText: &voice}}
	assert.Equal(t, img+" "+voice, channels.Describe("", atts))
	assert.Equal(t, "hi\n\n"+voice, channels.Describe("hi", atts), "voice notes carry the length")
	assert.Equal(t, "hi", channels.Describe("hi", nil))
}

func TestWithFileCapsUndeclaredLength(t *testing.T) {
	big := bytes.Repeat([]byte{1}, channels.MaxMedia+1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.(http.Flusher).Flush() // chunked: no declared length
		_, _ = w.Write(big[:map[bool]int{true: 10, false: len(big)}[r.URL.Path == "/small"]])
	}))
	defer srv.Close()
	ctx := context.Background()
	read := func(f *channels.Stream) error {
		assert.EqualValues(t, -1, f.Size)
		_, err := io.Copy(io.Discard, f)
		return err
	}
	require.NoError(t, channels.WithFile(ctx, srv.Client(), srv.URL+"/small", read))
	assert.ErrorContains(t, channels.WithFile(ctx, srv.Client(), srv.URL+"/big", read), "larger than")
}
