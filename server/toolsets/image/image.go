// Package image generates images from text prompts with several providers
// (OpenAI, Gemini, xAI, MiniMax), falling back to OpenRouter when a
// provider's own key is not configured.
package image

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"strings"
	"sync"
	"time"

	"github.com/shopspring/decimal"

	"github.com/crestalnetwork/intentkit/server/config"
	"github.com/crestalnetwork/intentkit/server/models"
	"github.com/crestalnetwork/intentkit/server/tool"
	"github.com/crestalnetwork/intentkit/server/toolsets/image/media"
)

//go:embed image.svg
var icon []byte

const (
	// genTimeout bounds one generation request; image models take tens of
	// seconds, more at high resolution.
	genTimeout = 3 * time.Minute
	// fetchTimeout bounds one image download.
	fetchTimeout = 30 * time.Second
	// maxResponseBytes caps an API response: images arrive base64-encoded,
	// beyond tool.Do's cap.
	maxResponseBytes = 64 << 20
	// maxImageBytes caps a generated image fetched from a provider URL.
	maxImageBytes = 32 << 20
	// The reference images of a call: count, size of one, and total size.
	maxInputImages    = 8
	maxReferenceBytes = 20 << 20
	maxInputBytes     = 50 << 20
)

func init() {
	tools := make([]*tool.Tool, len(imageModels))
	for i := range imageModels {
		tools[i] = imageModels[i].tool()
	}
	tool.Register(&tool.Toolset{
		Name:  "image",
		Title: "Image Generation",
		Description: "Generate images from text prompts using multiple AI providers. " +
			"Supports GPT, Gemini, Grok, FLUX, and Riverflow models with automatic API fallback to OpenRouter.",
		Tags:     []string{"Media", "AI"},
		Icon:     "image.svg",
		IconData: icon,
		Available: func(env *tool.Env) bool {
			if env.Storage == nil {
				return false
			}
			for i := range imageModels {
				if imageModels[i].usable(env.Config) {
					return true
				}
			}
			return false
		},
		Tools: tools,
	})
}

// backend is a provider's own image API.
type backend struct {
	configured func(cfg *config.Config) bool
	// maxImages is how many reference images the API takes (-1: any);
	// extra ones are not downloaded, and 0 means it cannot edit images.
	maxImages int
	generate  func(ctx context.Context, model, prompt string, images []inputImage) ([]byte, error)
}

// imageModel is one tool: a model served natively, through OpenRouter, or
// both.
type imageModel struct {
	name, title, description string
	price                    int64
	native                   *backend
	nativeModel              string
	openRouterModel          string
	// openRouterImagesAPI routes to OpenRouter's /images endpoint; OpenAI
	// image models are served only there, the rest only by chat completions.
	openRouterImagesAPI bool
}

var imageModels = []imageModel{
	{
		name: "image_gpt", title: "GPT Image 2",
		description: "Generate images from text prompts using GPT Image 2.",
		price:       80, native: openAI, nativeModel: "gpt-image-2",
		openRouterModel: "openai/gpt-image-2", openRouterImagesAPI: true,
	},
	{
		name: "image_gpt_mini", title: "GPT Image 1 Mini",
		description: "Generate images from text prompts using GPT Image 1 Mini (faster, cheaper).",
		price:       20, native: openAI, nativeModel: "gpt-image-1-mini",
		openRouterModel: "openai/gpt-image-1-mini", openRouterImagesAPI: true,
	},
	{
		name: "image_gemini_pro", title: "Nano Banana Pro",
		description: "Generate images from text prompts using Gemini 3 Pro.",
		price:       130, native: gemini, nativeModel: "gemini-3-pro-image",
		openRouterModel: "google/gemini-3-pro-image",
	},
	{
		name: "image_gemini_flash", title: "Nano Banana 2",
		description: "Generate images from text prompts using Gemini 3.1 Flash (faster, cheaper).",
		price:       70, native: gemini, nativeModel: "gemini-3.1-flash-image",
		openRouterModel: "google/gemini-3.1-flash-image",
	},
	{
		name: "image_gemini_flash_lite", title: "Nano Banana 2 Lite",
		description: "Generate images from text prompts using Gemini 3.1 Flash Lite " +
			"(fastest, cheapest, 1K resolution only).",
		price: 35, native: gemini, nativeModel: "gemini-3.1-flash-lite-image",
		openRouterModel: "google/gemini-3.1-flash-lite-image",
	},
	{
		name: "image_grok", title: "Grok Imagine",
		description: "Generate images from text prompts using Grok Imagine Image.",
		price:       20, native: xai, nativeModel: "grok-imagine-image",
		openRouterModel: "x-ai/grok-imagine-image",
	},
	{
		name: "image_flux_pro", title: "FLUX.2 Pro",
		description:     "Generate images from text prompts using FLUX.2 Pro.",
		price:           30,
		openRouterModel: "black-forest-labs/flux.2-pro",
	},
	{
		name: "image_riverflow", title: "Riverflow v2 Fast",
		description:     "Generate images from text prompts using Riverflow v2 Fast.",
		price:           20,
		openRouterModel: "sourceful/riverflow-v2-fast",
	},
	{
		name: "image_minimax", title: "MiniMax image-01",
		description: "Generate images from text prompts using MiniMax image-01. " +
			"Supports subject reference for character consistency.",
		price: 30, native: miniMax, nativeModel: "image-01",
	},
}

type input struct {
	Prompt string   `json:"prompt" description:"Image description prompt"`
	Images []string `json:"images,omitempty" description:"Optional list of input image URLs for editing/reference"`
}

func (m *imageModel) tool() *tool.Tool {
	return tool.New(tool.Spec{
		Name:        m.name,
		Title:       m.title,
		Description: m.description,
		Price:       decimal.NewFromInt(m.price),
		// Models without a usable key are not offered.
		Available: func(env *tool.Env) bool { return m.usable(env.Config) },
	}, m.run)
}

func (m *imageModel) hasNative(cfg *config.Config) bool {
	return m.native != nil && m.native.configured(cfg)
}

func (m *imageModel) hasOpenRouter(cfg *config.Config) bool {
	return m.openRouterModel != "" && cfg.LLM.OpenRouterAPIKey != ""
}

func (m *imageModel) usable(cfg *config.Config) bool {
	return m.hasNative(cfg) || m.hasOpenRouter(cfg)
}

func (m *imageModel) run(ctx context.Context, in input) (tool.Result, error) {
	s := tool.ScopeFrom(ctx)
	if len(in.Images) > maxInputImages {
		return tool.Result{}, fmt.Errorf("validation error: at most %d input images are supported", maxInputImages)
	}
	if err := media.RequireStorage(ctx); err != nil {
		return tool.Result{}, err
	}
	// The toolset is available when any model is; this one may not be.
	native := m.hasNative(s.Env.Config)
	if !native && !m.hasOpenRouter(s.Env.Config) {
		return tool.Result{}, fmt.Errorf("no API key configured for %s: need native provider key or OpenRouter key", m.name)
	}

	urls := in.Images
	if native && m.native.maxImages >= 0 {
		if m.native.maxImages == 0 && len(urls) > 0 {
			return tool.Result{}, fmt.Errorf("image editing is not supported by %s", m.title)
		}
		urls = urls[:min(len(urls), m.native.maxImages)]
	}
	images, err := downloadAll(ctx, s.Env.Guarded, urls)
	if err != nil {
		return tool.Result{}, err
	}

	var data []byte
	if native {
		data, err = m.native.generate(ctx, m.nativeModel, in.Prompt, images)
	} else {
		data, err = m.generateOpenRouter(ctx, in.Prompt, images)
	}
	if err != nil {
		return tool.Result{}, err
	}
	if len(data) == 0 {
		return tool.Result{}, errors.New("provider returned an empty image")
	}

	mime, ext, ok := media.ImageType(data)
	if !ok {
		mime, ext = "image/png", "png"
	}
	url, att, err := media.Store(ctx, "image/"+m.name, data, mime, ext, models.AttachmentImage)
	if err != nil {
		return tool.Result{}, err
	}
	return tool.Result{
		Text: fmt.Sprintf("Image generated successfully: %s . "+
			"The image has been displayed to the user via attachment. "+
			"Do not include the image URL in your response unless the user explicitly asks for it.", url),
		Attachments: []models.Attachment{att},
	}, nil
}

// inputImage is a downloaded reference image.
type inputImage struct {
	data []byte
	mime string
	ext  string
}

func (img inputImage) dataURL() string { return media.DataURL(img.mime, img.data) }

// download fetches an image. URLs come from tool arguments or provider
// responses, so they go through the guarded client.
func download(ctx context.Context, client *http.Client, url string, limit int64) (inputImage, error) {
	data, sniffed, err := media.FetchImage(ctx, client, url, limit, fetchTimeout)
	if err != nil {
		return inputImage{}, err
	}
	// Pages and other text are never images. Unrecognized binary types
	// (HEIC, AVIF, ...) are labeled PNG, as the Python port did.
	if strings.HasPrefix(sniffed, "text/") {
		return inputImage{}, media.NotImageError(url, sniffed)
	}
	mime, ext, ok := media.ImageType(data)
	if !ok {
		mime, ext = "image/png", "png"
	}
	return inputImage{data: data, mime: mime, ext: ext}, nil
}

// downloadAll fetches the reference images concurrently.
func downloadAll(ctx context.Context, client *http.Client, urls []string) ([]inputImage, error) {
	images := make([]inputImage, len(urls))
	errs := make([]error, len(urls))
	var wg sync.WaitGroup
	for i, u := range urls {
		wg.Go(func() { images[i], errs[i] = download(ctx, client, u, maxReferenceBytes) })
	}
	wg.Wait()
	total := 0
	for i := range images {
		if errs[i] != nil {
			return nil, errs[i]
		}
		total += len(images[i].data)
	}
	if total > maxInputBytes {
		return nil, fmt.Errorf("input images exceed %d MB in total", maxInputBytes>>20)
	}
	return images, nil
}

// postJSON sends a JSON request to a provider API and decodes the JSON
// answer into out. Unlike tool.DoJSON it reads responses up to
// maxResponseBytes, since they carry base64 images.
func postJSON(ctx context.Context, url string, headers map[string]string, body, out any) error {
	b, err := json.Marshal(body)
	if err != nil {
		return err
	}
	return send(ctx, url, headers, "application/json", bytes.NewReader(b), out)
}

func send(ctx context.Context, url string, headers map[string]string, contentType string, body io.Reader, out any) error {
	ctx, cancel := context.WithTimeout(ctx, genTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, body)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("Accept", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := tool.ScopeFrom(ctx).Env.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return &tool.HTTPError{Status: resp.StatusCode, Body: media.ErrorBody(resp)}
	}
	data, err := media.ReadBody(resp, maxResponseBytes)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("decode upstream response: %w", err)
	}
	return nil
}

// postMultipart sends form fields and one image file as multipart/form-data.
func postMultipart(ctx context.Context, url string, headers map[string]string, fields map[string]string, file inputImage, out any) error {
	var buf bytes.Buffer
	buf.Grow(len(file.data) + 4<<10)
	w := multipart.NewWriter(&buf)
	for k, v := range fields {
		if err := w.WriteField(k, v); err != nil {
			return err
		}
	}
	h := textproto.MIMEHeader{}
	h.Set("Content-Disposition", fmt.Sprintf(`form-data; name="image"; filename="input.%s"`, file.ext))
	h.Set("Content-Type", file.mime)
	part, err := w.CreatePart(h)
	if err != nil {
		return err
	}
	if _, err := part.Write(file.data); err != nil {
		return err
	}
	if err := w.Close(); err != nil {
		return err
	}
	return send(ctx, url, headers, w.FormDataContentType(), &buf, out)
}

func bearer(key string) map[string]string {
	return map[string]string{"Authorization": "Bearer " + key}
}
