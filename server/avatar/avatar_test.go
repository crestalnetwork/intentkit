package avatar

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/crestalnetwork/intentkit/server/config"
	"github.com/crestalnetwork/intentkit/server/tool"
)

func pngOf(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			// Left half red, right half blue.
			c := color.NRGBA{R: 255, A: 255}
			if x >= w/2 {
				c = color.NRGBA{B: 255, A: 255}
			}
			img.SetNRGBA(x, y, c)
		}
	}
	var buf bytes.Buffer
	require.NoError(t, png.Encode(&buf, img))
	return buf.Bytes()
}

func TestNormalize(t *testing.T) {
	out, err := Normalize(pngOf(t, 1200, 600), Size)
	require.NoError(t, err)
	img, err := png.Decode(bytes.NewReader(out))
	require.NoError(t, err)
	assert.Equal(t, image.Rect(0, 0, Size, Size), img.Bounds())
	// The center crop keeps the middle 600px: red left, blue right.
	r, _, b, _ := img.At(10, 10).RGBA()
	assert.Greater(t, r, b)
	r, _, b, _ = img.At(Size-10, 10).RGBA()
	assert.Greater(t, b, r)

	// Small images are scaled up.
	out, err = Normalize(pngOf(t, 64, 64), Size)
	require.NoError(t, err)
	cfg, err := png.DecodeConfig(bytes.NewReader(out))
	require.NoError(t, err)
	assert.Equal(t, Size, cfg.Width)

	_, err = Normalize([]byte("not an image"), Size)
	assert.Error(t, err)
}

type memStorage struct{ keys []string }

func (m *memStorage) Put(_ context.Context, key string, _ []byte, _ string) (string, error) {
	m.keys = append(m.keys, key)
	return "https://cdn.test/" + key, nil
}

func (m *memStorage) IsOwnURL(u string) bool   { return strings.HasPrefix(u, "https://cdn.test/") }
func (m *memStorage) Relative(u string) string { return u }

func TestFromDescriptionOpenRouter(t *testing.T) {
	img := pngOf(t, 100, 100)
	var prompt string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/chat/completions", r.URL.Path)
		assert.Equal(t, "Bearer or-key", r.Header.Get("Authorization"))
		var body struct {
			Model    string `json:"model"`
			Messages []struct {
				Content string `json:"content"`
			} `json:"messages"`
		}
		assert.NoError(t, json.NewDecoder(r.Body).Decode(&body))
		assert.Equal(t, "bytedance-seed/seedream-4.5", body.Model)
		prompt = body.Messages[0].Content
		_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]any{
			"images": []any{map[string]any{"image_url": map[string]string{"url": "data:image/png;base64," + base64.StdEncoding.EncodeToString(img)}}},
		}}}})
	}))
	defer srv.Close()
	old := openRouterBaseURL
	openRouterBaseURL = srv.URL
	defer func() { openRouterBaseURL = old }()

	store := &memStorage{}
	env := &tool.Env{
		Config:  &config.Config{LLM: config.LLM{OpenRouterAPIKey: "or-key"}},
		HTTP:    srv.Client(),
		Guarded: srv.Client(),
		Log:     zap.NewNop(),
		Storage: store,
	}
	g := New(env)
	require.True(t, g.Available())
	// No LLM registry: the description is used in a fallback prompt.
	path, err := g.FromDescription(context.Background(), "a happy cat", "avatars/generated/t1")
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(path, "https://cdn.test/avatars/generated/t1/"))
	assert.True(t, strings.HasSuffix(path, ".png"))
	assert.Contains(t, prompt, "a happy cat")

	g = New(&tool.Env{Config: &config.Config{}, Log: zap.NewNop(), Storage: store})
	assert.False(t, g.Available())
	_, err = g.ForTeam(context.Background(), "t1", "Acme")
	assert.ErrorIs(t, err, ErrUnavailable)
}
