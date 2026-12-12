package image

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	stdimage "image"
	"image/color"
	"image/gif"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/crestalnetwork/intentkit/server/config"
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
	img := stdimage.NewRGBA(stdimage.Rect(0, 0, 2, 2))
	img.Set(0, 0, color.RGBA{G: 255, A: 255})
	var buf bytes.Buffer
	require.NoError(t, png.Encode(&buf, img))
	return buf.Bytes()
}

func gifBytes(t *testing.T) []byte {
	img := stdimage.NewPaletted(stdimage.Rect(0, 0, 2, 2), color.Palette{color.Black, color.White})
	var buf bytes.Buffer
	require.NoError(t, gif.Encode(&buf, img, nil))
	return buf.Bytes()
}

// request is one call the fake provider received.
type request struct {
	path    string
	header  http.Header
	body    map[string]any
	form    map[string]string
	file    []byte
	fileCT  string
	rawBody []byte
}

// fixture serves every provider under its own path prefix, plus a static
// image host.
type fixture struct {
	t       *testing.T
	env     *tool.Env
	storage *fakeStorage
	png     []byte
	gif     []byte
	host    string
	// fileHits counts downloads from the image host.
	fileHits atomic.Int32
	mu       sync.Mutex
	reqs     []request
	reply    func(w http.ResponseWriter, r request)
}

func (f *fixture) last() request {
	f.mu.Lock()
	defer f.mu.Unlock()
	require.NotEmpty(f.t, f.reqs)
	return f.reqs[len(f.reqs)-1]
}

func setup(t *testing.T) *fixture {
	f := &fixture{t: t, png: pngBytes(t), gif: gifBytes(t)}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/files/") {
			f.fileHits.Add(1)
		}
		switch r.URL.Path {
		case "/files/a.png":
			_, _ = w.Write(f.png)
			return
		case "/files/a.gif":
			_, _ = w.Write(f.gif)
			return
		}
		if r.URL.Path == "/files/page.html" {
			_, _ = w.Write([]byte("<html><body>not an image</body></html>"))
			return
		}
		if strings.HasPrefix(r.URL.Path, "/files/") {
			http.NotFound(w, r)
			return
		}
		rec := request{path: r.URL.Path, header: r.Header.Clone()}
		if strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/") {
			require.NoError(t, r.ParseMultipartForm(1<<20))
			rec.form = map[string]string{}
			for k, v := range r.MultipartForm.Value {
				rec.form[k] = v[0]
			}
			fh := r.MultipartForm.File["image"][0]
			file, err := fh.Open()
			require.NoError(t, err)
			rec.file, _ = io.ReadAll(file)
			rec.fileCT = fh.Header.Get("Content-Type")
		} else {
			rec.rawBody, _ = io.ReadAll(r.Body)
			_ = json.Unmarshal(rec.rawBody, &rec.body)
		}
		f.mu.Lock()
		f.reqs = append(f.reqs, rec)
		f.mu.Unlock()
		f.reply(w, rec)
	}))
	t.Cleanup(srv.Close)
	f.host = srv.URL

	olds := []*string{&openAIBaseURL, &xaiBaseURL, &geminiBaseURL, &vertexGlobalURL, &miniMaxBaseURL, &openRouterBaseURL}
	saved := make([]string, len(olds))
	for i, p := range olds {
		saved[i] = *p
	}
	t.Cleanup(func() {
		for i, p := range olds {
			*p = saved[i]
		}
	})
	openAIBaseURL = srv.URL + "/openai"
	xaiBaseURL = srv.URL + "/xai"
	geminiBaseURL = srv.URL + "/gemini"
	vertexGlobalURL = srv.URL + "/vertex"
	miniMaxBaseURL = srv.URL + "/minimax"
	openRouterBaseURL = srv.URL + "/or"

	f.env = tooltest.Env(t)
	f.storage = &fakeStorage{}
	f.env.Storage = f.storage
	return f
}

func (f *fixture) b64() string { return base64.StdEncoding.EncodeToString(f.png) }

func find(t *testing.T, name string) *tool.Tool {
	ts, ok := tool.Get("image")
	require.True(t, ok)
	for _, tl := range ts.Tools {
		if tl.Name == name {
			return tl
		}
	}
	t.Fatalf("tool %s not registered", name)
	return nil
}

// generated runs a tool expecting success and returns the stored URL.
func (f *fixture) generated(name string, in map[string]any) string {
	t := f.t
	resp, err := tooltest.Result(tooltest.Context(f.env), find(t, name), in)
	require.NoError(t, err)
	require.False(t, resp.IsError, resp.Content)
	var meta tool.Metadata
	require.NoError(t, json.Unmarshal([]byte(resp.Metadata), &meta))
	require.Len(t, meta.Attachments, 1)
	att := meta.Attachments[0]
	assert.Equal(t, models.AttachmentImage, att.Type)
	url := *att.URL
	assert.True(t, strings.HasPrefix(url, "https://cdn.test/agent1/image/"+name+"/"), url)
	assert.True(t, strings.HasSuffix(url, ".png"), url)
	assert.Contains(t, resp.Content, "Image generated successfully: "+url+" .")
	assert.Equal(t, "image/png", f.storage.puts[strings.TrimPrefix(url, "https://cdn.test/")])
	return url
}

func (f *fixture) failed(name string, in map[string]any) string {
	text, isErr, err := tooltest.Call(tooltest.Context(f.env), find(f.t, name), in)
	require.NoError(f.t, err)
	assert.True(f.t, isErr, text)
	return text
}

func TestRegistered(t *testing.T) {
	ts, ok := tool.Get("image")
	require.True(t, ok)
	var names, prices []string
	for _, tl := range ts.Tools {
		names = append(names, tl.Name)
		prices = append(prices, tl.Price.String())
		assert.False(t, tl.Parallel)
		assert.False(t, tl.TeamOnly)
	}
	assert.Equal(t, []string{
		"image_gpt", "image_gpt_mini", "image_gemini_pro", "image_gemini_flash",
		"image_gemini_flash_lite", "image_grok", "image_flux_pro", "image_riverflow", "image_minimax",
	}, names)
	assert.Equal(t, []string{"80", "20", "130", "70", "35", "20", "30", "20", "30"}, prices)
	assert.NotEmpty(t, ts.IconData)
	info := ts.Tools[0].Info()
	assert.ElementsMatch(t, []string{"prompt", tool.DisplayMessageArg}, info.Required)

	env := tooltest.Env(t)
	env.Config.LLM.OpenRouterAPIKey = "or"
	assert.False(t, ts.IsAvailable(env), "storage is required")
	env.Storage = &fakeStorage{}
	assert.True(t, ts.IsAvailable(env))
	env.Config.LLM = config.LLM{GoogleUseVertex: true, GoogleProject: "p"}
	assert.True(t, ts.IsAvailable(env))
	env.Config.LLM = config.LLM{}
	assert.False(t, ts.IsAvailable(env))
}

func TestOpenAIGenerate(t *testing.T) {
	f := setup(t)
	f.env.Config.LLM.OpenAIAPIKey = "ok"
	f.env.Config.LLM.OpenRouterAPIKey = "or" // native wins
	f.reply = func(w http.ResponseWriter, _ request) {
		_, _ = w.Write([]byte(`{"data":[{"b64_json":"` + f.b64() + `"}]}`))
	}
	f.generated("image_gpt", map[string]any{"prompt": "a fox", "display_message": "x"})
	r := f.last()
	assert.Equal(t, "/openai/images/generations", r.path)
	assert.Equal(t, "Bearer ok", r.header.Get("Authorization"))
	assert.Equal(t, map[string]any{"model": "gpt-image-2", "prompt": "a fox", "n": 1.0}, r.body)
}

func TestOpenAIEdit(t *testing.T) {
	f := setup(t)
	f.env.Config.LLM.OpenAIAPIKey = "ok"
	f.reply = func(w http.ResponseWriter, _ request) {
		_, _ = w.Write([]byte(`{"data":[{"url":"` + f.host + `/files/a.png"}]}`))
	}
	f.generated("image_gpt_mini", map[string]any{"prompt": "edit", "images": []string{f.host + "/files/a.gif", f.host + "/files/a.png"}})
	r := f.last()
	assert.Equal(t, "/openai/images/edits", r.path)
	assert.Equal(t, map[string]string{"model": "gpt-image-1-mini", "prompt": "edit"}, r.form)
	assert.Equal(t, f.gif, r.file, "only the first image is sent")
	assert.Equal(t, "image/gif", r.fileCT)
	// The edit reference plus the generated image URL; the second
	// reference is never downloaded.
	assert.EqualValues(t, 2, f.fileHits.Load())
}

func TestOpenAIUpstreamError(t *testing.T) {
	f := setup(t)
	f.env.Config.LLM.OpenAIAPIKey = "ok"
	f.reply = func(w http.ResponseWriter, _ request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":{"message":"content policy"}}`))
	}
	text := f.failed("image_gpt", map[string]any{"prompt": "x"})
	assert.Contains(t, text, "OpenAI API error")
	assert.Contains(t, text, "HTTP 400")
	assert.Contains(t, text, "content policy")
	assert.Empty(t, f.storage.puts)
}

func TestGeminiAPIKey(t *testing.T) {
	f := setup(t)
	f.env.Config.LLM.GoogleAPIKey = "gk"
	f.reply = func(w http.ResponseWriter, _ request) {
		_, _ = w.Write([]byte(`{"candidates":[{"content":{"parts":[{"text":"here"},{"inlineData":{"mimeType":"image/png","data":"` + f.b64() + `"}}]}}]}`))
	}
	f.generated("image_gemini_flash", map[string]any{"prompt": "a cat", "images": []string{f.host + "/files/a.gif"}})
	r := f.last()
	assert.Equal(t, "/gemini/models/gemini-3.1-flash-image:generateContent", r.path)
	assert.Equal(t, "gk", r.header.Get("x-goog-api-key"))
	var body struct {
		Contents []struct {
			Role  string `json:"role"`
			Parts []struct {
				Text       string `json:"text"`
				InlineData struct {
					MimeType string `json:"mimeType"`
					Data     string `json:"data"`
				} `json:"inlineData"`
			} `json:"parts"`
		} `json:"contents"`
		GenerationConfig struct {
			ResponseModalities []string `json:"responseModalities"`
		} `json:"generationConfig"`
	}
	require.NoError(t, json.Unmarshal(r.rawBody, &body))
	require.Len(t, body.Contents, 1)
	require.Len(t, body.Contents[0].Parts, 2)
	assert.Equal(t, "a cat", body.Contents[0].Parts[0].Text)
	assert.Equal(t, "image/png", body.Contents[0].Parts[1].InlineData.MimeType, "GIF is converted to PNG")
	assert.Equal(t, []string{"TEXT", "IMAGE"}, body.GenerationConfig.ResponseModalities)
}

func TestGeminiVertexExpress(t *testing.T) {
	f := setup(t)
	f.env.Config.LLM.GoogleUseVertex = true
	f.env.Config.LLM.GoogleAPIKey = "gk"
	f.reply = func(w http.ResponseWriter, _ request) {
		_, _ = w.Write([]byte(`{"candidates":[]}`))
	}
	text := f.failed("image_gemini_pro", map[string]any{"prompt": "x"})
	assert.Contains(t, text, "no image found in Gemini response")
	r := f.last()
	assert.Equal(t, "/vertex/publishers/google/models/gemini-3-pro-image:generateContent", r.path)
	assert.Equal(t, "gk", r.header.Get("x-goog-api-key"))
}

func TestVertexBaseURL(t *testing.T) {
	assert.Equal(t, vertexGlobalURL, vertexBaseURL("global"))
	assert.Equal(t, "https://aiplatform.eu.rep.googleapis.com/v1", vertexBaseURL("eu"))
	assert.Equal(t, "https://us-central1-aiplatform.googleapis.com/v1", vertexBaseURL("us-central1"))
}

func TestGrok(t *testing.T) {
	f := setup(t)
	f.env.Config.LLM.XAIAPIKey = "xk"
	f.reply = func(w http.ResponseWriter, _ request) {
		_, _ = w.Write([]byte(`{"data":[{"url":"` + f.host + `/files/a.png"}]}`))
	}
	f.generated("image_grok", map[string]any{"prompt": "a dog"})
	r := f.last()
	assert.Equal(t, "/xai/images/generations", r.path)
	assert.Equal(t, "Bearer xk", r.header.Get("Authorization"))
	assert.Equal(t, "grok-imagine-image", r.body["model"])

	hits := f.fileHits.Load()
	text := f.failed("image_grok", map[string]any{"prompt": "x", "images": []string{f.host + "/files/a.png"}})
	assert.Contains(t, text, "image editing is not supported by Grok Imagine")
	assert.Equal(t, hits, f.fileHits.Load(), "references are not downloaded for a model that rejects them")
}

func TestMiniMax(t *testing.T) {
	f := setup(t)
	f.env.Config.LLM.MiniMaxAPIKey = "mk"
	f.reply = func(w http.ResponseWriter, _ request) {
		_, _ = w.Write([]byte(`{"data":{"image_base64":["` + f.b64() + `"]},"base_resp":{"status_code":0,"status_msg":"success"}}`))
	}
	f.generated("image_minimax", map[string]any{"prompt": "hero", "images": []string{f.host + "/files/a.png"}})
	r := f.last()
	assert.Equal(t, "/minimax/image_generation", r.path)
	assert.Equal(t, "base64", r.body["response_format"])
	refs := r.body["subject_reference"].([]any)
	require.Len(t, refs, 1)
	ref := refs[0].(map[string]any)
	assert.Equal(t, "character", ref["type"])
	assert.True(t, strings.HasPrefix(ref["image_file"].(string), "data:image/png;base64,"))

	f.reply = func(w http.ResponseWriter, _ request) {
		_, _ = w.Write([]byte(`{"base_resp":{"status_code":1026,"status_msg":"sensitive content"}}`))
	}
	text := f.failed("image_minimax", map[string]any{"prompt": "x"})
	assert.Contains(t, text, "MiniMax image generation failed: sensitive content")
}

func TestOpenRouterImagesAPI(t *testing.T) {
	f := setup(t)
	f.env.Config.LLM.OpenRouterAPIKey = "ork"
	f.reply = func(w http.ResponseWriter, _ request) {
		_, _ = w.Write([]byte(`{"created":1,"data":[{"b64_json":"` + f.b64() + `"}]}`))
	}
	f.generated("image_gpt", map[string]any{"prompt": "x", "images": []string{f.host + "/files/a.png"}})
	r := f.last()
	assert.Equal(t, "/or/images", r.path)
	assert.Equal(t, "Bearer ork", r.header.Get("Authorization"))
	assert.Equal(t, "IntentKit", r.header.Get("X-OpenRouter-Title"))
	assert.Equal(t, "openai/gpt-image-2", r.body["model"])
	refs := r.body["input_references"].([]any)
	require.Len(t, refs, 1)
	assert.Equal(t, "image_url", refs[0].(map[string]any)["type"])

	// No references: the field is omitted.
	f.generated("image_gpt", map[string]any{"prompt": "x"})
	assert.NotContains(t, f.last().body, "input_references")
}

func TestOpenRouterChat(t *testing.T) {
	f := setup(t)
	f.env.Config.LLM.OpenRouterAPIKey = "ork"
	f.reply = func(w http.ResponseWriter, _ request) {
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"","images":[{"type":"image_url","image_url":{"url":"data:image/png;base64,` + f.b64() + `"}}]}}]}`))
	}
	f.generated("image_flux_pro", map[string]any{"prompt": "a lake"})
	r := f.last()
	assert.Equal(t, "/or/chat/completions", r.path)
	assert.Equal(t, "black-forest-labs/flux.2-pro", r.body["model"])
	assert.Equal(t, []any{"image"}, r.body["modalities"])

	// Image delivered as a content part pointing at a URL.
	f.reply = func(w http.ResponseWriter, _ request) {
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":[{"type":"text","text":"ok"},{"type":"image_url","image_url":{"url":"` + f.host + `/files/a.png"}}]}}]}`))
	}
	f.generated("image_riverflow", map[string]any{"prompt": "a lake"})

	f.reply = func(w http.ResponseWriter, _ request) {
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"sorry"}}]}`))
	}
	text := f.failed("image_gemini_flash_lite", map[string]any{"prompt": "x"})
	assert.Contains(t, text, "no image found in OpenRouter response")
}

func TestNoKey(t *testing.T) {
	f := setup(t)
	f.env.Config.LLM.OpenRouterAPIKey = "ork"
	f.reply = func(http.ResponseWriter, request) { t.Error("no provider must be called") }
	// MiniMax has no OpenRouter route.
	text := f.failed("image_minimax", map[string]any{"prompt": "x"})
	assert.Contains(t, text, "no API key configured for image_minimax")
}

func TestNoStorage(t *testing.T) {
	f := setup(t)
	f.env.Config.LLM.OpenAIAPIKey = "ok"
	f.env.Storage = nil
	f.reply = func(http.ResponseWriter, request) { t.Error("no provider must be called") }
	text := f.failed("image_gpt", map[string]any{"prompt": "x"})
	assert.Contains(t, text, "storage is not configured")
}

func TestInputImageErrors(t *testing.T) {
	f := setup(t)
	f.env.Config.LLM.OpenAIAPIKey = "ok"
	f.reply = func(http.ResponseWriter, request) { t.Error("no provider must be called") }
	text := f.failed("image_gpt", map[string]any{"prompt": "x", "images": []string{f.host + "/files/missing.png"}})
	assert.Contains(t, text, "Status 404")

	text = f.failed("image_gpt", map[string]any{"prompt": "x", "images": []string{f.host + "/files/page.html"}})
	assert.Contains(t, text, "did not return a recognizable image format")

	many := make([]string, maxInputImages+1)
	text = f.failed("image_gpt", map[string]any{"prompt": "x", "images": many})
	assert.True(t, strings.HasPrefix(text, "validation error"), text)
}
