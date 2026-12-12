package veniceimage

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/color"
	"image/gif"
	"image/png"
	"net/http"
	"net/http/httptest"
	"reflect"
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

func pngBytes(t *testing.T) []byte {
	img := image.NewRGBA(image.Rect(0, 0, 2, 2))
	img.Set(0, 0, color.RGBA{R: 255, A: 255})
	var buf bytes.Buffer
	require.NoError(t, png.Encode(&buf, img))
	return buf.Bytes()
}

func gifBytes(t *testing.T) []byte {
	img := image.NewPaletted(image.Rect(0, 0, 2, 2), color.Palette{color.Black, color.White})
	var buf bytes.Buffer
	require.NoError(t, gif.Encode(&buf, img, nil))
	return buf.Bytes()
}

// fixture runs a fake Venice API and an image host; requests to the API are
// recorded by path.
type fixture struct {
	env      *tool.Env
	storage  *fakeStorage
	imageURL string
	gifURL   string
	mu       sync.Mutex
	bodies   map[string]map[string]any
}

func (f *fixture) body(path string) map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.bodies[path]
}

func setup(t *testing.T, api http.HandlerFunc) *fixture {
	f := &fixture{bodies: map[string]map[string]any{}}
	pngData, gifData := pngBytes(t), gifBytes(t)
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/a.png":
			_, _ = w.Write(pngData)
		case "/a.gif":
			_, _ = w.Write(gifData)
		case "/page.html":
			_, _ = w.Write([]byte("<html><body>hi</body></html>"))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(host.Close)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "Bearer vk", r.Header.Get("Authorization"))
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.mu.Lock()
		f.bodies[r.URL.Path] = body
		f.mu.Unlock()
		api(w, r)
	}))
	t.Cleanup(srv.Close)
	old := baseURL
	baseURL = srv.URL
	t.Cleanup(func() { baseURL = old })

	f.env = tooltest.Env(t)
	f.env.Config.Tools.Venice = "vk"
	f.storage = &fakeStorage{}
	f.env.Storage = f.storage
	f.imageURL = host.URL + "/a.png"
	f.gifURL = host.URL + "/a.gif"
	return f
}

func attachments(t *testing.T, resp string) []models.Attachment {
	var meta tool.Metadata
	require.NoError(t, json.Unmarshal([]byte(resp), &meta))
	return meta.Attachments
}

func TestRegistered(t *testing.T) {
	ts, ok := tool.Get("venice_image")
	require.True(t, ok)
	var names []string
	for _, tl := range ts.Tools {
		names = append(names, tl.Name)
	}
	assert.Equal(t, []string{
		"venice_image_upscale", "venice_image_enhance", "venice_image_vision",
		"venice_image_generation_flux_dev", "venice_image_generation_flux_dev_uncensored",
		"venice_image_generation_venice_sd35", "venice_image_generation_fluently_xl",
		"venice_image_generation_lustify_sdxl", "venice_image_generation_pony_realism",
		"venice_image_generation_stable_diffusion_3_5",
	}, names)
	assert.NotEmpty(t, ts.IconData)
	assert.Equal(t, "50", generationFluxDev.Price.String())
	assert.Equal(t, "1", imageUpscale.Price.String())
	assert.Contains(t, generationFluxDev.Description, "list: 3D Model, Analog Film,")
	assert.Contains(t, generationFluxDev.Description, "Tilt-Shift.\n")

	env := tooltest.Env(t)
	assert.False(t, ts.IsAvailable(env))
	env.Config.Tools.Venice = "vk"
	env.Storage = &fakeStorage{}
	assert.True(t, ts.IsAvailable(env))
}

func TestStylePresetDescriptionInSync(t *testing.T) {
	quoted := make([]string, len(stylePresets))
	for i, s := range stylePresets {
		quoted[i] = "'" + s + "'"
	}
	want := "Optional style preset to apply. Available options: " + strings.Join(quoted, ", ") + ". Defaults to 'Photographic'."
	field, _ := reflect.TypeFor[generationInput]().FieldByName("StylePreset")
	assert.Equal(t, want, field.Tag.Get("description"))
}

func TestGenerate(t *testing.T) {
	img := pngBytes(t)
	f := setup(t, func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":     "gen1",
			"images": []string{base64.StdEncoding.EncodeToString(img)},
			"timing": map[string]any{"total": 1.5},
		})
	})
	resp, err := tooltest.Result(tooltest.Context(f.env), generationFluxDev, map[string]any{
		"prompt": "a cat", "seed": 7, "display_message": "x",
	})
	require.NoError(t, err)
	require.False(t, resp.IsError, resp.Content)

	body := f.body("/api/v1/image/generate")
	assert.Equal(t, "flux-dev", body["model"])
	assert.EqualValues(t, 1024, body["width"])
	assert.EqualValues(t, 7, body["seed"])
	assert.EqualValues(t, 7.5, body["cfg_scale"])
	assert.Equal(t, "Photographic", body["style_preset"])
	assert.Equal(t, defaultNegativePrompt, body["negative_prompt"])
	assert.Equal(t, false, body["return_binary"])

	var out map[string]any
	require.NoError(t, json.Unmarshal([]byte(resp.Content), &out))
	assert.NotContains(t, out, "images")
	assert.Equal(t, "gen1", out["id"])
	assert.Len(t, out["image_bytes_sha256"], 64)
	url := out["image_url"].(string)
	assert.True(t, strings.HasPrefix(url, "https://cdn.test/agent1/venice_image/flux-dev/"), url)
	assert.True(t, strings.HasSuffix(url, ".png"), url)

	atts := attachments(t, resp.Metadata)
	require.Len(t, atts, 1)
	assert.Equal(t, models.AttachmentImage, atts[0].Type)
	assert.Equal(t, url, *atts[0].URL)
}

func TestGenerateErrors(t *testing.T) {
	f := setup(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusPaymentRequired)
		_, _ = w.Write([]byte(`{"message":"insufficient balance"}`))
	})
	ctx := tooltest.Context(f.env)

	text, isErr, err := tooltest.Call(ctx, generationVeniceSD35, map[string]any{"prompt": "x"})
	require.NoError(t, err)
	assert.True(t, isErr)
	assert.Contains(t, text, "insufficient balance")

	text, isErr, err = tooltest.Call(ctx, generationVeniceSD35, map[string]any{"prompt": "x", "width": 4096})
	require.NoError(t, err)
	assert.True(t, isErr)
	assert.True(t, strings.HasPrefix(text, "validation error"), text)

	f.env.Storage = nil
	text, isErr, err = tooltest.Call(ctx, generationVeniceSD35, map[string]any{"prompt": "x"})
	require.NoError(t, err)
	assert.True(t, isErr)
	assert.Contains(t, text, "storage is not configured")
}

func TestGenerateNoImage(t *testing.T) {
	f := setup(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"id":"x","images":[]}`))
	})
	text, isErr, err := tooltest.Call(tooltest.Context(f.env), generationPonyRealism, map[string]any{"prompt": "x"})
	require.NoError(t, err)
	assert.True(t, isErr)
	assert.Contains(t, text, "no image data")
}

func TestUpscale(t *testing.T) {
	img := pngBytes(t)
	f := setup(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(img)
	})
	resp, err := tooltest.Result(tooltest.Context(f.env), imageUpscale, map[string]any{
		"image_url": f.imageURL, "scale": 4,
	})
	require.NoError(t, err)
	require.False(t, resp.IsError, resp.Content)

	body := f.body("/api/v1/image/upscale")
	assert.EqualValues(t, 4, body["scale"])
	assert.EqualValues(t, 0.35, body["replication"])
	sent, err := base64.StdEncoding.DecodeString(body["image"].(string))
	require.NoError(t, err)
	assert.Equal(t, img, sent, "PNG input passes through unchanged")

	var out map[string]any
	require.NoError(t, json.Unmarshal([]byte(resp.Content), &out))
	assert.Equal(t, true, out["success"])
	url := out["result"].(string)
	assert.True(t, strings.HasPrefix(url, "https://cdn.test/agent1/venice_image/venice_image_upscale/"), url)
	assert.Len(t, attachments(t, resp.Metadata), 1)
	assert.Equal(t, map[string]string{strings.TrimPrefix(url, "https://cdn.test/"): "image/png"}, f.storage.puts)
}

func TestUpscaleBinaryAnswer(t *testing.T) {
	f := setup(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		_, _ = w.Write([]byte{0x00, 0x01, 0xfe})
	})
	text, isErr, err := tooltest.Call(tooltest.Context(f.env), imageUpscale, map[string]any{"image_url": f.imageURL})
	require.NoError(t, err)
	assert.True(t, isErr)
	assert.Contains(t, text, "failed to parse JSON response")
	assert.Empty(t, f.storage.puts)
}

func TestUpscaleValidation(t *testing.T) {
	f := setup(t, func(http.ResponseWriter, *http.Request) { t.Error("API must not be called") })
	ctx := tooltest.Context(f.env)
	text, isErr, err := tooltest.Call(ctx, imageUpscale, map[string]any{"image_url": f.imageURL, "scale": 3})
	require.NoError(t, err)
	assert.True(t, isErr)
	assert.True(t, strings.HasPrefix(text, "validation error"), text)

	_, isErr, err = tooltest.Call(ctx, imageUpscale, map[string]any{"image_url": "file:///etc/passwd"})
	require.NoError(t, err)
	assert.True(t, isErr)

	text, isErr, err = tooltest.Call(ctx, imageUpscale, map[string]any{"image_url": strings.Replace(f.imageURL, "a.png", "page.html", 1)})
	require.NoError(t, err)
	assert.True(t, isErr)
	assert.Contains(t, text, "did not return a recognizable image format")

	text, isErr, err = tooltest.Call(ctx, imageUpscale, map[string]any{"image_url": strings.Replace(f.imageURL, "a.png", "missing", 1)})
	require.NoError(t, err)
	assert.True(t, isErr)
	assert.Contains(t, text, "Status 404")
}

func TestEnhanceConvertsGIF(t *testing.T) {
	img := pngBytes(t)
	f := setup(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(img)
	})
	resp, err := tooltest.Result(tooltest.Context(f.env), imageEnhance, map[string]any{
		"image_url": f.gifURL, "enhancePrompt": "gold", "enhanceCreativity": 0,
	})
	require.NoError(t, err)
	require.False(t, resp.IsError, resp.Content)

	body := f.body("/api/v1/image/upscale")
	assert.EqualValues(t, 1, body["scale"])
	assert.Equal(t, true, body["enhance"])
	assert.EqualValues(t, 0, body["enhanceCreativity"], "explicit zero is kept")
	assert.Equal(t, "gold", body["enhancePrompt"])
	sent, err := base64.StdEncoding.DecodeString(body["image"].(string))
	require.NoError(t, err)
	assert.Equal(t, "image/png", http.DetectContentType(sent), "GIF is converted to PNG")
	assert.Len(t, attachments(t, resp.Metadata), 1)
}

func TestEnhanceValidation(t *testing.T) {
	f := setup(t, func(http.ResponseWriter, *http.Request) { t.Error("API must not be called") })
	ctx := tooltest.Context(f.env)
	for _, in := range []map[string]any{
		{"image_url": f.imageURL, "enhancePrompt": ""},
		{"image_url": f.imageURL, "enhancePrompt": "x", "replication": 2},
		{"image_url": f.imageURL, "enhancePrompt": "x", "enhanceCreativity": 1.5},
	} {
		text, isErr, err := tooltest.Call(ctx, imageEnhance, in)
		require.NoError(t, err)
		assert.True(t, isErr)
		assert.True(t, strings.HasPrefix(text, "validation error"), text)
	}
}

func TestVision(t *testing.T) {
	f := setup(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"choices": [{"message": {"content": "a red pixel"}}]}`))
	})
	text, isErr, err := tooltest.Call(tooltest.Context(f.env), imageVision, map[string]any{"image_url": f.imageURL})
	require.NoError(t, err)
	require.False(t, isErr, text)
	assert.Equal(t, `{"choices":[{"message":{"content":"a red pixel"}}]}`, text)

	body := f.body("/api/v1/chat/completions")
	assert.Equal(t, visionModel, body["model"])
	msgs := body["messages"].([]any)
	user := msgs[1].(map[string]any)["content"].([]any)
	assert.Equal(t, f.imageURL, user[1].(map[string]any)["image_url"].(map[string]any)["url"])
}

func TestVisionRejectsNonImage(t *testing.T) {
	f := setup(t, func(http.ResponseWriter, *http.Request) { t.Error("API must not be called") })
	text, isErr, err := tooltest.Call(tooltest.Context(f.env), imageVision, map[string]any{
		"image_url": strings.Replace(f.imageURL, "a.png", "page.html", 1),
	})
	require.NoError(t, err)
	assert.True(t, isErr)
	assert.Contains(t, text, "did not return a recognizable image format")
}

func TestVisionAPIError(t *testing.T) {
	f := setup(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte("boom"))
	})
	text, isErr, err := tooltest.Call(tooltest.Context(f.env), imageVision, map[string]any{"image_url": f.imageURL})
	require.NoError(t, err)
	assert.True(t, isErr)
	assert.Contains(t, text, "status code 500")
	assert.Contains(t, text, "boom")
}
