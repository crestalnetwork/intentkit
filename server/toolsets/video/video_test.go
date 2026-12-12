package video

import (
	"cmp"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/crestalnetwork/intentkit/server/models"
	"github.com/crestalnetwork/intentkit/server/tool"
	"github.com/crestalnetwork/intentkit/server/tool/tooltest"
)

type fakeStorage struct {
	mu   sync.Mutex
	puts map[string]int // key -> size
}

func (f *fakeStorage) Put(_ context.Context, key string, data []byte, contentType string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.puts == nil {
		f.puts = map[string]int{}
	}
	if !strings.HasPrefix(contentType, "video/") {
		return "", context.Canceled
	}
	f.puts[key] = len(data)
	return "https://cdn.test/" + key, nil
}

func (f *fakeStorage) IsOwnURL(u string) bool   { return strings.HasPrefix(u, "https://cdn.test/") }
func (f *fakeStorage) Relative(u string) string { return u }

// fakeOpenRouter serves the video API: each job reports the statuses in
// order, one per poll.
type fakeOpenRouter struct {
	t        *testing.T
	statuses []string
	jobJSON  string // extra fields of the final status
	video    []byte
	// videoType is the content type of the download (video/mp4 if empty).
	videoType string
	polls     atomic.Int32
	mu        sync.Mutex
	submit    map[string]any
}

func (f *fakeOpenRouter) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.URL.Path == "/files/frame.png":
		_, _ = w.Write([]byte("\x89PNG\r\n\x1a\nfake"))
	case r.URL.Path == "/files/page.html":
		_, _ = w.Write([]byte("<html><body>not an image</body></html>"))
	case r.Method == http.MethodPost && r.URL.Path == "/videos":
		assert.Equal(f.t, "Bearer ork", r.Header.Get("Authorization"))
		assert.Equal(f.t, "IntentKit", r.Header.Get("X-OpenRouter-Title"))
		f.mu.Lock()
		_ = json.NewDecoder(r.Body).Decode(&f.submit)
		f.mu.Unlock()
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte(`{"id":"job1","polling_url":"x","status":"pending"}`))
	case r.URL.Path == "/videos/job1":
		n := int(f.polls.Add(1)) - 1
		status := f.statuses[min(n, len(f.statuses)-1)]
		if status == "500" {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		extra := ""
		if n >= len(f.statuses)-1 && f.jobJSON != "" {
			extra = "," + f.jobJSON
		}
		_, _ = w.Write([]byte(`{"id":"job1","polling_url":"x","status":"` + status + `"` + extra + `}`))
	case r.URL.Path == "/videos/job1/content":
		assert.Equal(f.t, "Bearer ork", r.Header.Get("Authorization"))
		w.Header().Set("Content-Type", cmp.Or(f.videoType, "video/mp4"))
		_, _ = w.Write(f.video)
	default:
		http.NotFound(w, r)
	}
}

func setup(t *testing.T, fake *fakeOpenRouter) (*tool.Env, *fakeStorage, string) {
	fake.t = t
	srv := httptest.NewServer(fake)
	t.Cleanup(srv.Close)
	oldURL, oldFirst, oldMax, oldTotal := baseURL, firstPollDelay, maxPollInterval, maxPollTime
	baseURL, firstPollDelay, maxPollInterval, maxPollTime = srv.URL, time.Millisecond, 2*time.Millisecond, 5*time.Second
	t.Cleanup(func() {
		baseURL, firstPollDelay, maxPollInterval, maxPollTime = oldURL, oldFirst, oldMax, oldTotal
	})
	env := tooltest.Env(t)
	env.Config.LLM.OpenRouterAPIKey = "ork"
	st := &fakeStorage{}
	env.Storage = st
	return env, st, srv.URL
}

func TestRegistered(t *testing.T) {
	ts, ok := tool.Get("video")
	require.True(t, ok)
	var names, prices []string
	for _, tl := range ts.Tools {
		names = append(names, tl.Name)
		prices = append(prices, tl.Price.String())
		assert.False(t, tl.Parallel)
	}
	assert.Equal(t, []string{"video_seedance_mini", "video_seedance", "video_hailuo"}, names)
	assert.Equal(t, []string{"500", "1500", "800"}, prices)
	assert.NotEmpty(t, ts.IconData)

	env := tooltest.Env(t)
	env.Config.LLM.OpenRouterAPIKey = "ork"
	assert.False(t, ts.IsAvailable(env), "storage is required")
	env.Storage = &fakeStorage{}
	assert.True(t, ts.IsAvailable(env))
}

func TestGenerate(t *testing.T) {
	fake := &fakeOpenRouter{
		statuses: []string{"pending", "500", "in_progress", "completed"},
		jobJSON:  `"usage":{"cost":0.4235,"is_byok":false}`,
		video:    []byte("fake-mp4-bytes"),
	}
	env, st, host := setup(t, fake)
	resp, err := tooltest.Result(tooltest.Context(env), seedance, map[string]any{
		"prompt": "a wave", "image": host + "/files/frame.png", "display_message": "x",
	})
	require.NoError(t, err)
	require.False(t, resp.IsError, resp.Content)

	assert.Equal(t, "bytedance/seedance-2.5", fake.submit["model"])
	assert.Equal(t, "a wave", fake.submit["prompt"])
	frames := fake.submit["frame_images"].([]any)
	require.Len(t, frames, 1)
	frame := frames[0].(map[string]any)
	assert.Equal(t, "first_frame", frame["frame_type"])
	assert.True(t, strings.HasPrefix(frame["image_url"].(map[string]any)["url"].(string), "data:image/png;base64,"))
	assert.EqualValues(t, 4, fake.polls.Load(), "a failed poll is retried")

	var meta tool.Metadata
	require.NoError(t, json.Unmarshal([]byte(resp.Metadata), &meta))
	require.Len(t, meta.Attachments, 1)
	assert.Equal(t, models.AttachmentVideo, meta.Attachments[0].Type)
	url := *meta.Attachments[0].URL
	assert.True(t, strings.HasPrefix(url, "https://cdn.test/agent1/video/video_seedance/"), url)
	assert.True(t, strings.HasSuffix(url, ".mp4"), url)
	assert.Contains(t, resp.Content, "Video generated successfully: "+url+" .")
	require.NotNil(t, meta.CostUSD)
	assert.Equal(t, "0.4235", meta.CostUSD.String())
	assert.Equal(t, map[string]int{strings.TrimPrefix(url, "https://cdn.test/"): len(fake.video)}, st.puts)
}

func TestGenerateWithoutCost(t *testing.T) {
	fake := &fakeOpenRouter{statuses: []string{"completed"}, jobJSON: `"usage":{"cost":null}`, video: []byte("v")}
	env, _, _ := setup(t, fake)
	resp, err := tooltest.Result(tooltest.Context(env), hailuo, map[string]any{"prompt": "x"})
	require.NoError(t, err)
	require.False(t, resp.IsError, resp.Content)
	assert.NotContains(t, fake.submit, "frame_images")
	var meta tool.Metadata
	require.NoError(t, json.Unmarshal([]byte(resp.Metadata), &meta))
	assert.Nil(t, meta.CostUSD, "falls back to the flat price")
}

func TestGenerateKeepsContainer(t *testing.T) {
	fake := &fakeOpenRouter{statuses: []string{"completed"}, video: []byte("v"), videoType: "video/webm; codecs=vp9"}
	env, st, _ := setup(t, fake)
	resp, err := tooltest.Result(tooltest.Context(env), seedanceMini, map[string]any{"prompt": "x"})
	require.NoError(t, err)
	require.False(t, resp.IsError, resp.Content)
	require.Len(t, st.puts, 1)
	for key := range st.puts {
		assert.True(t, strings.HasSuffix(key, ".webm"), key)
	}
}

func TestGenerateFailedJob(t *testing.T) {
	fake := &fakeOpenRouter{statuses: []string{"in_progress", "failed"}, jobJSON: `"error":"content moderation"`}
	env, st, _ := setup(t, fake)
	text, isErr, err := tooltest.Call(tooltest.Context(env), seedanceMini, map[string]any{"prompt": "x"})
	require.NoError(t, err)
	assert.True(t, isErr)
	assert.Contains(t, text, "video generation failed: content moderation")
	assert.Empty(t, st.puts)
}

func TestGeneratePollOutage(t *testing.T) {
	fake := &fakeOpenRouter{statuses: []string{"500"}}
	env, _, _ := setup(t, fake)
	text, isErr, err := tooltest.Call(tooltest.Context(env), seedanceMini, map[string]any{"prompt": "x"})
	require.NoError(t, err)
	assert.True(t, isErr)
	assert.Contains(t, text, "failed to poll video generation")
	assert.EqualValues(t, maxPollErrors, fake.polls.Load())
}

func TestGenerateTimeout(t *testing.T) {
	fake := &fakeOpenRouter{statuses: []string{"pending"}}
	env, _, _ := setup(t, fake)
	maxPollTime = 20 * time.Millisecond
	text, isErr, err := tooltest.Call(tooltest.Context(env), seedanceMini, map[string]any{"prompt": "x"})
	require.NoError(t, err)
	assert.True(t, isErr)
	assert.Contains(t, text, "timed out")
}

func TestGenerateCancelled(t *testing.T) {
	fake := &fakeOpenRouter{statuses: []string{"pending"}}
	env, _, _ := setup(t, fake)
	firstPollDelay = time.Hour
	ctx, cancel := context.WithCancel(tooltest.Context(env))
	time.AfterFunc(10*time.Millisecond, cancel)
	_, _, err := tooltest.Call(ctx, seedanceMini, map[string]any{"prompt": "x"})
	assert.ErrorIs(t, err, context.Canceled, "a cancelled run aborts the wait")
}

func TestGenerateTooLarge(t *testing.T) {
	fake := &fakeOpenRouter{statuses: []string{"completed"}, video: make([]byte, maxVideoBytes+1)}
	env, st, _ := setup(t, fake)
	text, isErr, err := tooltest.Call(tooltest.Context(env), seedanceMini, map[string]any{"prompt": "x"})
	require.NoError(t, err)
	assert.True(t, isErr)
	assert.Contains(t, text, "body larger than 100 MB")
	assert.Empty(t, st.puts)
}

func TestGenerateErrors(t *testing.T) {
	fake := &fakeOpenRouter{statuses: []string{"completed"}}
	env, _, host := setup(t, fake)
	ctx := tooltest.Context(env)

	text, isErr, err := tooltest.Call(ctx, seedanceMini, map[string]any{"prompt": "x", "image": host + "/files/missing.png"})
	require.NoError(t, err)
	assert.True(t, isErr)
	assert.Contains(t, text, "Status 404")
	text, isErr, err = tooltest.Call(ctx, seedanceMini, map[string]any{"prompt": "x", "image": host + "/files/page.html"})
	require.NoError(t, err)
	assert.True(t, isErr)
	assert.Contains(t, text, "did not return a recognizable image format")
	assert.Nil(t, fake.submit, "nothing is submitted when the frame fails")

	env.Storage = nil
	text, isErr, err = tooltest.Call(ctx, seedanceMini, map[string]any{"prompt": "x"})
	require.NoError(t, err)
	assert.True(t, isErr)
	assert.Contains(t, text, "storage is not configured")
}

func TestCostParsing(t *testing.T) {
	for raw, want := range map[string]string{`0.1`: "0.1", `2`: "2", `1e-3`: "0.001"} {
		j := job{Usage: &usage{Cost: json.RawMessage(raw)}}
		got := j.costUSD()
		require.NotNil(t, got, raw)
		assert.Equal(t, want, got.String())
	}
	for _, raw := range []string{`null`, `true`, `{}`} {
		j := job{Usage: &usage{Cost: json.RawMessage(raw)}}
		assert.Nil(t, j.costUSD(), raw)
	}
	assert.Nil(t, (&job{}).costUSD())
}
