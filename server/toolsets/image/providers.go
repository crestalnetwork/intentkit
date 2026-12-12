package image

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"sync"

	"cloud.google.com/go/auth"
	"cloud.google.com/go/auth/credentials"

	"github.com/crestalnetwork/intentkit/server/config"
	"github.com/crestalnetwork/intentkit/server/tool"
	"github.com/crestalnetwork/intentkit/server/toolsets/image/media"
)

// Provider endpoints; variables so tests can point them at fakes.
var (
	openAIBaseURL     = "https://api.openai.com/v1"
	xaiBaseURL        = "https://api.x.ai/v1"
	geminiBaseURL     = "https://generativelanguage.googleapis.com/v1beta"
	vertexGlobalURL   = "https://aiplatform.googleapis.com/v1"
	miniMaxBaseURL    = "https://api.minimax.io/v1"
	openRouterBaseURL = "https://openrouter.ai/api/v1"
)

// imagesResponse is the OpenAI-style /images answer (OpenAI, xAI,
// OpenRouter). encoding/json decodes b64_json straight into bytes.
type imagesResponse struct {
	Data []struct {
		B64JSON []byte `json:"b64_json"`
		URL     string `json:"url"`
	} `json:"data"`
}

// first returns the first image, decoded or downloaded from its URL.
func (r *imagesResponse) first(ctx context.Context, provider string) ([]byte, error) {
	if len(r.Data) == 0 {
		return nil, fmt.Errorf("empty response from %s image API", provider)
	}
	d := r.Data[0]
	switch {
	case len(d.B64JSON) > 0:
		return d.B64JSON, nil
	case d.URL != "":
		img, err := download(ctx, tool.ScopeFrom(ctx).Env.Guarded, d.URL, maxImageBytes)
		return img.data, err
	}
	return nil, fmt.Errorf("no image data in %s response", provider)
}

var openAI = &backend{
	configured: func(cfg *config.Config) bool { return cfg.LLM.OpenAIAPIKey != "" },
	// The edits endpoint takes the first image.
	maxImages: 1,
	generate: func(ctx context.Context, model, prompt string, images []inputImage) ([]byte, error) {
		headers := bearer(tool.ScopeFrom(ctx).Env.Config.LLM.OpenAIAPIKey)
		var resp imagesResponse
		var err error
		if len(images) > 0 {
			err = postMultipart(ctx, openAIBaseURL+"/images/edits", headers,
				map[string]string{"model": model, "prompt": prompt}, images[0], &resp)
		} else {
			err = postJSON(ctx, openAIBaseURL+"/images/generations", headers,
				map[string]any{"model": model, "prompt": prompt, "n": 1}, &resp)
		}
		if err != nil {
			return nil, fmt.Errorf("OpenAI API error: %w", err)
		}
		return resp.first(ctx, "OpenAI")
	},
}

var xai = &backend{
	configured: func(cfg *config.Config) bool { return cfg.LLM.XAIAPIKey != "" },
	maxImages:  0, // no image editing
	generate: func(ctx context.Context, model, prompt string, _ []inputImage) ([]byte, error) {
		var resp imagesResponse
		if err := postJSON(ctx, xaiBaseURL+"/images/generations", bearer(tool.ScopeFrom(ctx).Env.Config.LLM.XAIAPIKey),
			map[string]any{"model": model, "prompt": prompt, "n": 1}, &resp); err != nil {
			return nil, fmt.Errorf("xAI API error: %w", err)
		}
		return resp.first(ctx, "xAI")
	},
}

var gemini = &backend{
	configured: func(cfg *config.Config) bool {
		if cfg.LLM.GoogleUseVertex {
			return cfg.LLM.GoogleProject != "" || cfg.LLM.GoogleAPIKey != ""
		}
		return cfg.LLM.GoogleAPIKey != ""
	},
	maxImages: -1,
	generate: func(ctx context.Context, model, prompt string, images []inputImage) ([]byte, error) {
		endpoint, headers, err := geminiEndpoint(ctx, &tool.ScopeFrom(ctx).Env.Config.LLM, model)
		if err != nil {
			return nil, fmt.Errorf("gemini API error: %w", err)
		}
		parts := []map[string]any{{"text": prompt}}
		for _, img := range images {
			// Gemini does not take GIF; convert it as the Python SDK did.
			if img.mime == "image/gif" {
				if converted, err := media.ToPNG(img.data); err == nil {
					img = inputImage{data: converted, mime: "image/png"}
				}
			}
			parts = append(parts, map[string]any{"inlineData": map[string]string{
				"mimeType": img.mime, "data": media.Base64(img.data),
			}})
		}
		var resp struct {
			Candidates []struct {
				Content struct {
					Parts []struct {
						InlineData *struct {
							Data []byte `json:"data"`
						} `json:"inlineData"`
					} `json:"parts"`
				} `json:"content"`
			} `json:"candidates"`
		}
		if err := postJSON(ctx, endpoint, headers, map[string]any{
			"contents":         []map[string]any{{"role": "user", "parts": parts}},
			"generationConfig": map[string]any{"responseModalities": []string{"TEXT", "IMAGE"}},
		}, &resp); err != nil {
			return nil, fmt.Errorf("gemini API error: %w", err)
		}
		for _, c := range resp.Candidates {
			for _, p := range c.Content.Parts {
				if p.InlineData != nil && len(p.InlineData.Data) > 0 {
					return p.InlineData.Data, nil
				}
			}
		}
		return nil, errors.New("no image found in Gemini response")
	},
}

// geminiEndpoint picks the Gemini backend as the Python genai client did:
// Vertex with a project (ADC credentials), Vertex express mode (API key),
// or the Gemini API.
func geminiEndpoint(ctx context.Context, cfg *config.LLM, model string) (string, map[string]string, error) {
	model = url.PathEscape(model)
	switch {
	case cfg.GoogleUseVertex && cfg.GoogleProject != "":
		token, err := vertexToken(ctx)
		if err != nil {
			return "", nil, err
		}
		loc := cmp.Or(cfg.GoogleLocation, "global")
		return fmt.Sprintf("%s/projects/%s/locations/%s/publishers/google/models/%s:generateContent",
				vertexBaseURL(loc), url.PathEscape(cfg.GoogleProject), url.PathEscape(loc), model),
			map[string]string{"Authorization": "Bearer " + token}, nil
	case cfg.GoogleUseVertex:
		return vertexGlobalURL + "/publishers/google/models/" + model + ":generateContent",
			map[string]string{"x-goog-api-key": cfg.GoogleAPIKey}, nil
	default:
		return geminiBaseURL + "/models/" + model + ":generateContent",
			map[string]string{"x-goog-api-key": cfg.GoogleAPIKey}, nil
	}
}

// vertexBaseURL returns the Vertex AI host of a location.
func vertexBaseURL(loc string) string {
	switch loc {
	case "global":
		return vertexGlobalURL
	case "us", "eu":
		return "https://aiplatform." + loc + ".rep.googleapis.com/v1"
	}
	return "https://" + loc + "-aiplatform.googleapis.com/v1"
}

// vertexCreds holds the process's Application Default Credentials, found on
// first use; their token provider caches and refreshes tokens.
var vertexCreds struct {
	mu    sync.Mutex
	creds *auth.Credentials
}

func vertexCredentials() (*auth.Credentials, error) {
	vertexCreds.mu.Lock()
	defer vertexCreds.mu.Unlock()
	if vertexCreds.creds == nil {
		c, err := credentials.DetectDefault(&credentials.DetectOptions{
			Scopes: []string{"https://www.googleapis.com/auth/cloud-platform"},
		})
		if err != nil {
			return nil, fmt.Errorf("find Google credentials: %w", err)
		}
		vertexCreds.creds = c
	}
	return vertexCreds.creds, nil
}

func vertexToken(ctx context.Context) (string, error) {
	creds, err := vertexCredentials()
	if err != nil {
		return "", err
	}
	tok, err := creds.Token(ctx)
	if err != nil {
		return "", fmt.Errorf("get Google access token: %w", err)
	}
	return tok.Value, nil
}

var miniMax = &backend{
	configured: func(cfg *config.Config) bool { return cfg.LLM.MiniMaxAPIKey != "" },
	maxImages:  -1,
	generate: func(ctx context.Context, model, prompt string, images []inputImage) ([]byte, error) {
		body := map[string]any{"model": model, "prompt": prompt, "response_format": "base64"}
		if len(images) > 0 {
			// Subject reference keeps a character consistent.
			refs := make([]map[string]string, len(images))
			for i, img := range images {
				refs[i] = map[string]string{"type": "character", "image_file": img.dataURL()}
			}
			body["subject_reference"] = refs
		}
		var resp struct {
			Data struct {
				// A list of images; tolerate a bare string too.
				ImageBase64 json.RawMessage `json:"image_base64"`
			} `json:"data"`
			BaseResp struct {
				StatusCode int    `json:"status_code"`
				StatusMsg  string `json:"status_msg"`
			} `json:"base_resp"`
		}
		key := tool.ScopeFrom(ctx).Env.Config.LLM.MiniMaxAPIKey
		if err := postJSON(ctx, miniMaxBaseURL+"/image_generation", bearer(key), body, &resp); err != nil {
			return nil, fmt.Errorf("MiniMax API request failed: %w", err)
		}
		if resp.BaseResp.StatusCode != 0 {
			return nil, fmt.Errorf("MiniMax image generation failed: %s", cmp.Or(resp.BaseResp.StatusMsg, "Unknown error"))
		}
		var list [][]byte
		if json.Unmarshal(resp.Data.ImageBase64, &list) != nil {
			var one []byte
			if json.Unmarshal(resp.Data.ImageBase64, &one) == nil {
				list = [][]byte{one}
			}
		}
		if len(list) == 0 || len(list[0]) == 0 {
			return nil, errors.New("no image data in MiniMax response")
		}
		return list[0], nil
	},
}

// generateOpenRouter generates through OpenRouter: the images endpoint for
// models served there, chat completions with image output otherwise.
func (m *imageModel) generateOpenRouter(ctx context.Context, prompt string, images []inputImage) ([]byte, error) {
	s := tool.ScopeFrom(ctx)
	headers := media.OpenRouterHeaders(s.Env.Config.LLM.OpenRouterAPIKey)
	refs := make([]map[string]any, 0, len(images))
	for _, img := range images {
		refs = append(refs, map[string]any{"type": "image_url", "image_url": map[string]string{"url": img.dataURL()}})
	}

	if m.openRouterImagesAPI {
		body := map[string]any{"model": m.openRouterModel, "prompt": prompt}
		if len(refs) > 0 {
			body["input_references"] = refs
		}
		var resp imagesResponse
		if err := postJSON(ctx, openRouterBaseURL+"/images", headers, body, &resp); err != nil {
			return nil, fmt.Errorf("OpenRouter request failed: %w", err)
		}
		return resp.first(ctx, "OpenRouter")
	}

	content := append([]map[string]any{{"type": "text", "text": prompt}}, refs...)
	var resp struct {
		Choices []struct {
			Message struct {
				Images []chatImage `json:"images"`
				// A string, or a list of content parts.
				Content json.RawMessage `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	// Image-only models (seedream/flux/riverflow) reject ["image", "text"];
	// ["image"] works for every model.
	if err := postJSON(ctx, openRouterBaseURL+"/chat/completions", headers, map[string]any{
		"model":      m.openRouterModel,
		"modalities": []string{"image"},
		"messages":   []map[string]any{{"role": "user", "content": content}},
	}, &resp); err != nil {
		return nil, fmt.Errorf("OpenRouter request failed: %w", err)
	}
	if len(resp.Choices) == 0 {
		return nil, errors.New("no image found in OpenRouter response")
	}
	if u := firstImageURL(resp.Choices[0].Message.Images, resp.Choices[0].Message.Content); u != "" {
		return imageFromURL(ctx, u)
	}
	return nil, errors.New("no image found in OpenRouter response")
}

// chatImage is an image entry of a chat completion message, or a content
// part.
type chatImage struct {
	Type     string `json:"type"`
	ImageURL struct {
		URL string `json:"url"`
	} `json:"image_url"`
}

// firstImageURL finds the generated image of a chat completion: models put
// it on message.images or as an image_url content part.
func firstImageURL(images []chatImage, content json.RawMessage) string {
	for _, img := range images {
		if img.ImageURL.URL != "" {
			return img.ImageURL.URL
		}
	}
	var parts []chatImage
	if json.Unmarshal(content, &parts) == nil {
		for _, p := range parts {
			if p.Type == "image_url" && p.ImageURL.URL != "" {
				return p.ImageURL.URL
			}
		}
	}
	return ""
}

// imageFromURL decodes a data URL in process and downloads anything else.
func imageFromURL(ctx context.Context, u string) ([]byte, error) {
	if rest, ok := strings.CutPrefix(u, "data:"); ok {
		_, payload, found := strings.Cut(rest, ",")
		if !found {
			return nil, errors.New("malformed data URL in OpenRouter response")
		}
		data, err := base64.StdEncoding.DecodeString(payload)
		if err != nil {
			return nil, fmt.Errorf("invalid base64 image data: %w", err)
		}
		return data, nil
	}
	img, err := download(ctx, tool.ScopeFrom(ctx).Env.Guarded, u, maxImageBytes)
	return img.data, err
}
