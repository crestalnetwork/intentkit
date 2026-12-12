// Package avatar generates profile pictures: a cheap LLM turns a
// description into an image prompt, the first configured image provider
// renders it (OpenRouter, Google, OpenAI, xAI), and the result is cropped
// to a 512px square PNG and stored on the CDN.
package avatar

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/draw"
	_ "image/gif" // provider output formats
	_ "image/jpeg"
	"image/png"
	"net/http"
	"strings"
	"time"

	"charm.land/fantasy"
	"go.uber.org/zap"

	"github.com/crestalnetwork/intentkit/server/llm"
	"github.com/crestalnetwork/intentkit/server/models"
	"github.com/crestalnetwork/intentkit/server/tool"
	"github.com/crestalnetwork/intentkit/server/toolsets/image/media"
)

// Provider endpoints; variables so tests can point them at fakes.
var (
	openRouterBaseURL = "https://openrouter.ai/api/v1"
	geminiBaseURL     = "https://generativelanguage.googleapis.com/v1beta"
	openAIBaseURL     = "https://api.openai.com/v1"
	xaiBaseURL        = "https://api.x.ai/v1"
)

const (
	// Size is the edge of a stored avatar in pixels.
	Size            = 512
	promptTimeout   = 30 * time.Second
	renderTimeout   = 2 * time.Minute
	maxImageBytes   = 20 << 20
	maxDecodePixels = 40_000_000
)

const userSystemPrompt = `You are an expert avatar designer. Based on the user-provided description below, write a concise visual description for a profile picture (avatar).

Requirements for the avatar:
- Modern, clean, and visually striking design suitable as a profile picture
- A single central subject or icon
- Works well at small sizes (like a chat avatar)
- Abstract or stylized — do NOT include any text, letters, or words in the image
- Square composition with the subject centered

Output ONLY the image generation prompt, nothing else.`

const teamSystemPrompt = `You are an expert logo/avatar designer for teams and organizations. Based on the team name below, write a concise visual description for a team avatar.

Requirements for the avatar:
- Modern, clean, and visually striking design suitable as a team profile picture
- A single central icon or symbol that represents the team's identity
- Professional and memorable, works well at small sizes (like a chat avatar)
- Abstract or stylized — do NOT include any text, letters, or words in the image
- Use colors and shapes that feel collaborative and professional
- Square composition with the subject centered

Output ONLY the image generation prompt, nothing else.`

// ErrUnavailable means no image provider or no storage is configured.
var ErrUnavailable = errors.New("avatar generation is not configured")

// Generator renders and stores avatars. It holds no state beyond env.
type Generator struct {
	env *tool.Env
}

// New returns a generator over env.
func New(env *tool.Env) *Generator { return &Generator{env: env} }

type provider struct {
	name   string
	render func(ctx context.Context, g *Generator, prompt string) ([]byte, error)
}

// providers returns the configured providers in priority order.
func (g *Generator) providers() []provider {
	cfg := g.env.Config.LLM
	var out []provider
	if cfg.OpenRouterAPIKey != "" {
		out = append(out, provider{"OpenRouter/seedream-4.5", renderOpenRouter})
	}
	if cfg.GoogleAPIKey != "" && !cfg.GoogleUseVertex {
		out = append(out, provider{"Google/gemini-3.1-flash-image", renderGemini})
	}
	if cfg.OpenAIAPIKey != "" {
		out = append(out, provider{"OpenAI/gpt-image-1-mini", renderOpenAI})
	}
	if cfg.XAIAPIKey != "" {
		out = append(out, provider{"xAI/grok-imagine-image", renderXAI})
	}
	return out
}

// Available reports whether avatars can be generated and stored.
func (g *Generator) Available() bool {
	return g.env.Storage != nil && len(g.providers()) > 0
}

// FromDescription generates an avatar from a user's free-text description
// and stores it under keyPrefix; it returns the stored path.
func (g *Generator) FromDescription(ctx context.Context, description, keyPrefix string) (string, error) {
	prompt, err := g.imagePrompt(ctx, userSystemPrompt, description)
	if err != nil {
		g.env.Log.Warn("avatar prompt", zap.Error(err))
		prompt = "A modern, minimalist profile avatar. " + description +
			". Abstract geometric design, vibrant colors, clean lines, centered composition, no text."
	}
	return g.renderAndStore(ctx, prompt, keyPrefix)
}

// ForTeam generates a team avatar from the team's name.
func (g *Generator) ForTeam(ctx context.Context, teamID, name string) (string, error) {
	prompt, err := g.imagePrompt(ctx, teamSystemPrompt, "Team Name: "+name)
	if err != nil {
		g.env.Log.Warn("team avatar prompt", zap.String("team", teamID), zap.Error(err))
		prompt = fmt.Sprintf("A modern, minimalist, professional team avatar for a team called '%s'. "+
			"Abstract geometric design, vibrant gradient colors, clean lines, centered composition, no text.", name)
	}
	return g.renderAndStore(ctx, prompt, "avatars/team/"+teamID)
}

// imagePrompt asks the summarize model for an image prompt.
func (g *Generator) imagePrompt(ctx context.Context, system, profile string) (string, error) {
	if g.env.LLM == nil {
		return "", errors.New("no LLM registry")
	}
	info := g.env.LLM.Catalog().PickSummarize()
	if info == nil {
		return "", errors.New("no summarize model is configured")
	}
	lm, err := g.env.LLM.LanguageModel(ctx, info)
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, promptTimeout)
	defer cancel()
	settings := info.CallSettings(llm.EffortNone, "")
	resp, err := lm.Generate(ctx, fantasy.Call{
		Prompt:          fantasy.Prompt{fantasy.NewSystemMessage(system), fantasy.NewUserMessage(profile)},
		ProviderOptions: settings.ProviderOptions,
		MaxOutputTokens: settings.MaxOutputTokens,
	})
	if err != nil {
		return "", err
	}
	text := strings.TrimSpace(llm.ResponseText(resp.Content))
	if text == "" {
		return "", errors.New("empty image prompt")
	}
	return text, nil
}

// renderAndStore renders with the first provider that succeeds, then
// normalizes and stores the image.
func (g *Generator) renderAndStore(ctx context.Context, prompt, keyPrefix string) (string, error) {
	if !g.Available() {
		return "", ErrUnavailable
	}
	var data []byte
	var errs []error
	for _, p := range g.providers() {
		rctx, cancel := context.WithTimeout(ctx, renderTimeout)
		img, err := p.render(rctx, g, prompt)
		cancel()
		if err == nil && len(img) > 0 {
			data = img
			break
		}
		g.env.Log.Warn("avatar provider failed", zap.String("provider", p.name), zap.Error(err))
		errs = append(errs, fmt.Errorf("%s: %w", p.name, err))
	}
	if data == nil {
		return "", fmt.Errorf("all image providers failed: %w", errors.Join(errs...))
	}
	out, err := Normalize(data, Size)
	if err != nil {
		return "", err
	}
	key := strings.TrimRight(keyPrefix, "/") + "/" + models.NewID() + ".png"
	url, err := g.env.Storage.Put(ctx, key, out, "image/png")
	if err != nil {
		return "", err
	}
	return g.env.Storage.Relative(url), nil
}

// Normalize center-crops an image to a square and scales it to size×size
// (area averaging when shrinking), returning PNG bytes.
func Normalize(data []byte, size int) ([]byte, error) {
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("decode avatar: %w", err)
	}
	if cfg.Width*cfg.Height > maxDecodePixels {
		return nil, fmt.Errorf("avatar image too large: %dx%d", cfg.Width, cfg.Height)
	}
	src, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("decode avatar: %w", err)
	}
	b := src.Bounds()
	side := min(b.Dx(), b.Dy())
	// Crop into premultiplied RGBA once (draw has fast paths for the
	// decoded formats), then box-average its pixels directly.
	sq := image.NewRGBA(image.Rect(0, 0, side, side))
	draw.Draw(sq, sq.Bounds(), src, image.Pt(b.Min.X+(b.Dx()-side)/2, b.Min.Y+(b.Dy()-side)/2), draw.Src)
	dst := image.NewRGBA(image.Rect(0, 0, size, size))
	for y := range size {
		sy0 := y * side / size
		sy1 := max((y+1)*side/size, sy0+1)
		for x := range size {
			sx0 := x * side / size
			sx1 := max((x+1)*side/size, sx0+1)
			var sum [4]uint32
			for sy := sy0; sy < sy1; sy++ {
				row := sq.Pix[sy*sq.Stride+sx0*4 : sy*sq.Stride+sx1*4]
				for i := 0; i < len(row); i += 4 {
					sum[0] += uint32(row[i])
					sum[1] += uint32(row[i+1])
					sum[2] += uint32(row[i+2])
					sum[3] += uint32(row[i+3])
				}
			}
			n := uint32((sy1 - sy0) * (sx1 - sx0))
			o := dst.PixOffset(x, y)
			for i := range 4 {
				dst.Pix[o+i] = uint8(sum[i] / n)
			}
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, dst); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// Providers.

// postJSON posts a JSON body to a provider and decodes its JSON reply.
func postJSON(ctx context.Context, hc *http.Client, url string, headers map[string]string, body, out any) error {
	return tool.DoJSONWith(ctx, hc, tool.Request{
		Method: http.MethodPost, URL: url, Headers: headers, Body: body,
		Timeout: renderTimeout, MaxBytes: 2 * maxImageBytes,
	}, out)
}

// fromURL decodes a data URL or downloads the image (an untrusted URL from
// a provider reply, so through the SSRF-guarded client).
func (g *Generator) fromURL(ctx context.Context, u string) ([]byte, error) {
	if rest, ok := strings.CutPrefix(u, "data:"); ok {
		_, payload, found := strings.Cut(rest, ",")
		if !found {
			return nil, errors.New("malformed data URL")
		}
		return base64.StdEncoding.DecodeString(payload)
	}
	data, _, err := media.FetchImage(ctx, g.env.Guarded, u, maxImageBytes, renderTimeout)
	return data, err
}

func renderOpenRouter(ctx context.Context, g *Generator, prompt string) ([]byte, error) {
	var resp struct {
		Choices []struct {
			Message struct {
				Images []struct {
					ImageURL struct {
						URL string `json:"url"`
					} `json:"image_url"`
				} `json:"images"`
				Content json.RawMessage `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	// Image-only models reject ["image", "text"]; ["image"] works for all.
	err := postJSON(ctx, g.env.HTTP, openRouterBaseURL+"/chat/completions", media.OpenRouterHeaders(g.env.Config.LLM.OpenRouterAPIKey),
		map[string]any{
			"model":      "bytedance-seed/seedream-4.5",
			"modalities": []string{"image"},
			"messages":   []map[string]any{{"role": "user", "content": prompt}},
		}, &resp)
	if err != nil {
		return nil, err
	}
	if len(resp.Choices) == 0 {
		return nil, errors.New("no image in response")
	}
	msg := resp.Choices[0].Message
	for _, img := range msg.Images {
		if img.ImageURL.URL != "" {
			return g.fromURL(ctx, img.ImageURL.URL)
		}
	}
	var parts []struct {
		Type     string `json:"type"`
		ImageURL struct {
			URL string `json:"url"`
		} `json:"image_url"`
	}
	if json.Unmarshal(msg.Content, &parts) == nil {
		for _, p := range parts {
			if p.Type == "image_url" && p.ImageURL.URL != "" {
				return g.fromURL(ctx, p.ImageURL.URL)
			}
		}
	}
	return nil, errors.New("no image in response")
}

func renderGemini(ctx context.Context, g *Generator, prompt string) ([]byte, error) {
	var resp struct {
		Candidates []struct {
			Content struct {
				Parts []struct {
					InlineData *struct {
						MimeType string `json:"mimeType"`
						Data     []byte `json:"data"`
					} `json:"inlineData"`
				} `json:"parts"`
			} `json:"content"`
		} `json:"candidates"`
	}
	err := postJSON(ctx, g.env.HTTP, geminiBaseURL+"/models/gemini-3.1-flash-image:generateContent",
		map[string]string{"x-goog-api-key": g.env.Config.LLM.GoogleAPIKey},
		map[string]any{
			"contents":         []map[string]any{{"parts": []map[string]string{{"text": prompt}}}},
			"generationConfig": map[string]any{"responseModalities": []string{"IMAGE", "TEXT"}},
		}, &resp)
	if err != nil {
		return nil, err
	}
	for _, c := range resp.Candidates {
		for _, p := range c.Content.Parts {
			if p.InlineData != nil && strings.HasPrefix(p.InlineData.MimeType, "image/") {
				return p.InlineData.Data, nil
			}
		}
	}
	return nil, errors.New("no image in response")
}

type imagesResponse struct {
	Data []struct {
		B64JSON []byte `json:"b64_json"`
		URL     string `json:"url"`
	} `json:"data"`
}

func (r *imagesResponse) first(ctx context.Context, g *Generator) ([]byte, error) {
	if len(r.Data) == 0 {
		return nil, errors.New("no image in response")
	}
	if d := r.Data[0]; len(d.B64JSON) > 0 {
		return d.B64JSON, nil
	} else if d.URL != "" {
		return g.fromURL(ctx, d.URL)
	}
	return nil, errors.New("no image in response")
}

func renderOpenAI(ctx context.Context, g *Generator, prompt string) ([]byte, error) {
	var resp imagesResponse
	// gpt-image-1 renders at least 1024x1024.
	err := postJSON(ctx, g.env.HTTP, openAIBaseURL+"/images/generations",
		map[string]string{"Authorization": "Bearer " + g.env.Config.LLM.OpenAIAPIKey},
		map[string]any{"model": "gpt-image-1-mini", "prompt": prompt, "size": "1024x1024", "quality": "low", "n": 1}, &resp)
	if err != nil {
		return nil, err
	}
	return resp.first(ctx, g)
}

func renderXAI(ctx context.Context, g *Generator, prompt string) ([]byte, error) {
	var resp imagesResponse
	err := postJSON(ctx, g.env.HTTP, xaiBaseURL+"/images/generations",
		map[string]string{"Authorization": "Bearer " + g.env.Config.LLM.XAIAPIKey},
		map[string]any{"model": "grok-imagine-image", "prompt": prompt, "n": 1, "response_format": "b64_json"}, &resp)
	if err != nil {
		return nil, err
	}
	return resp.first(ctx, g)
}
