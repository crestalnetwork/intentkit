package veniceaudio

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/crestalnetwork/intentkit/server/models"
	"github.com/crestalnetwork/intentkit/server/tool"
	"github.com/crestalnetwork/intentkit/server/tool/tooltest"
)

type fakeStorage struct {
	mu   sync.Mutex
	puts map[string]string // key -> content type
}

func (f *fakeStorage) Put(_ context.Context, key string, _ []byte, contentType string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.puts == nil {
		f.puts = map[string]string{}
	}
	f.puts[key] = contentType
	return "https://cdn.test/" + key, nil
}

func (f *fakeStorage) IsOwnURL(u string) bool   { return strings.HasPrefix(u, "https://cdn.test/") }
func (f *fakeStorage) Relative(u string) string { return u }

func setup(t *testing.T, h http.HandlerFunc) (*tool.Env, *fakeStorage) {
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	old := baseURL
	baseURL = srv.URL
	t.Cleanup(func() { baseURL = old })
	env := tooltest.Env(t)
	env.Config.Tools.Venice = "vk"
	st := &fakeStorage{}
	env.Storage = st
	return env, st
}

func TestRegistered(t *testing.T) {
	ts, ok := tool.Get("venice_audio")
	require.True(t, ok)
	require.Len(t, ts.Tools, 1)
	assert.Equal(t, "venice_audio_text_to_speech", ts.Tools[0].Name)
	assert.NotEmpty(t, ts.IconData)
	info := ts.Tools[0].Info()
	assert.ElementsMatch(t, []string{"voice_input", "voice_model", tool.DisplayMessageArg}, info.Required)

	env := tooltest.Env(t)
	assert.False(t, ts.IsAvailable(env))
	env.Config.Tools.Venice = "vk"
	assert.False(t, ts.IsAvailable(env), "storage is required")
	env.Storage = &fakeStorage{}
	assert.True(t, ts.IsAvailable(env))
}

func TestTextToSpeech(t *testing.T) {
	var got map[string]any
	env, st := setup(t, func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/api/v1/audio/speech", r.URL.Path)
		assert.Equal(t, "Bearer vk", r.Header.Get("Authorization"))
		_ = json.NewDecoder(r.Body).Decode(&got)
		w.Header().Set("Content-Type", "audio/mpeg; charset=binary")
		_, _ = w.Write([]byte("ID3fake-mp3"))
	})
	resp, err := tooltest.Result(tooltest.Context(env), textToSpeech, map[string]any{
		"voice_input": "héllo", "voice_model": "af_sky", "display_message": "x",
	})
	require.NoError(t, err)
	require.False(t, resp.IsError, resp.Content)

	assert.Equal(t, map[string]any{
		"model": "tts-kokoro", "input": "héllo", "voice": "af_sky",
		"response_format": "mp3", "speed": 1.0, "streaming": false,
	}, got)

	var out map[string]any
	require.NoError(t, json.Unmarshal([]byte(resp.Content), &out))
	url, _ := out["audio_url"].(string)
	assert.True(t, strings.HasPrefix(url, "https://cdn.test/agent1/venice_audio/"), url)
	assert.True(t, strings.HasSuffix(url, ".mp3"), url)
	assert.Equal(t, "audio/mpeg", out["content_type"])
	assert.EqualValues(t, 5, out["input_text_length"], "length counts characters")
	assert.Equal(t, false, out["error"])
	assert.Len(t, st.puts, 1)

	var meta tool.Metadata
	require.NoError(t, json.Unmarshal([]byte(resp.Metadata), &meta))
	require.Len(t, meta.Attachments, 1)
	assert.Equal(t, models.AttachmentAudio, meta.Attachments[0].Type)
	assert.Equal(t, url, *meta.Attachments[0].URL)
}

func TestTextToSpeechAPIError(t *testing.T) {
	env, st := setup(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":"unknown voice"}`))
	})
	text, isErr, err := tooltest.Call(tooltest.Context(env), textToSpeech, map[string]any{
		"voice_input": "hi", "voice_model": "nope", "response_format": "wav",
	})
	require.NoError(t, err)
	assert.True(t, isErr)
	assert.Contains(t, text, "HTTP 400")
	assert.Contains(t, text, "unknown voice")
	assert.Empty(t, st.puts)
}

func TestTextToSpeechValidation(t *testing.T) {
	env, _ := setup(t, func(http.ResponseWriter, *http.Request) {
		t.Error("API must not be called")
	})
	ctx := tooltest.Context(env)
	for _, in := range []map[string]any{
		{"voice_input": "", "voice_model": "v"},
		{"voice_input": strings.Repeat("a", maxInputChars+1), "voice_model": "v"},
		{"voice_input": "hi", "voice_model": "v", "speed": 5},
		{"voice_input": "hi", "voice_model": "v", "response_format": "ogg"},
	} {
		text, isErr, err := tooltest.Call(ctx, textToSpeech, in)
		require.NoError(t, err)
		assert.True(t, isErr)
		assert.True(t, strings.HasPrefix(text, "validation error"), text)
	}
}

func TestTextToSpeechNoStorage(t *testing.T) {
	env, _ := setup(t, func(http.ResponseWriter, *http.Request) {
		t.Error("API must not be called without storage")
	})
	env.Storage = nil
	text, isErr, err := tooltest.Call(tooltest.Context(env), textToSpeech, map[string]any{
		"voice_input": "hi", "voice_model": "v",
	})
	require.NoError(t, err)
	assert.True(t, isErr)
	assert.Contains(t, text, "storage is not configured")
}

func TestTextToSpeechEmptyAudio(t *testing.T) {
	env, _ := setup(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "audio/wav")
	})
	text, isErr, err := tooltest.Call(tooltest.Context(env), textToSpeech, map[string]any{
		"voice_input": "hi", "voice_model": "v",
	})
	require.NoError(t, err)
	assert.True(t, isErr)
	assert.Contains(t, text, "empty")
}
