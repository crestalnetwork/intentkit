// Package veniceimage generates, upscales, enhances and describes images
// with the Venice AI API.
package veniceimage

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/crestalnetwork/intentkit/server/models"
	"github.com/crestalnetwork/intentkit/server/tool"
	"github.com/crestalnetwork/intentkit/server/toolsets/image/media"
)

//go:embed venice_image.jpg
var icon []byte

// baseURL is the Venice API; a variable so tests can point it at a fake.
var baseURL = "https://api.venice.ai"

const (
	apiTimeout = 180 * time.Second
	// fetchTimeout matches the guarded client's own cap (Python used 90s).
	fetchTimeout = 60 * time.Second
	// maxResponseBytes caps a Venice response: generated images arrive as
	// base64 JSON and upscales as raw bytes, both beyond tool.Do's cap.
	maxResponseBytes = 64 << 20
	// maxInputBytes caps an image fetched from a user-supplied URL.
	maxInputBytes = 20 << 20
)

func init() {
	tool.Register(&tool.Toolset{
		Name:        "venice_image",
		Title:       "Venice Image",
		Description: "Tools for generating images using the Venice AI API.",
		Tags:        []string{"AI", "Image"},
		Icon:        "venice_image.jpg",
		IconData:    icon,
		Available: func(env *tool.Env) bool {
			return env.Config.Tools.Venice != "" && env.Storage != nil
		},
		Tools: []*tool.Tool{
			imageUpscale,
			imageEnhance,
			imageVision,
			generationFluxDev,
			generationFluxDevUncensored,
			generationVeniceSD35,
			generationFluentlyXL,
			generationLustifySDXL,
			generationPonyRealism,
			generationStableDiffusion35,
		},
	})
}

// apiResponse is a successful Venice answer: JSON, or raw image bytes.
type apiResponse struct {
	data        []byte
	contentType string
}

func (r apiResponse) isImage() bool { return strings.HasPrefix(r.contentType, "image/") }

// post sends a JSON request to the Venice API. Non-200 answers become errors
// carrying the API's message.
func post(ctx context.Context, path string, payload any) (apiResponse, error) {
	s := tool.ScopeFrom(ctx)
	ctx, cancel := context.WithTimeout(ctx, apiTimeout)
	defer cancel()
	body, err := json.Marshal(payload)
	if err != nil {
		return apiResponse{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+path, bytes.NewReader(body))
	if err != nil {
		return apiResponse{}, err
	}
	req.Header.Set("Authorization", "Bearer "+s.Env.Config.Tools.Venice)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "image/*, application/json")
	resp, err := s.Env.HTTP.Do(req)
	if err != nil {
		return apiResponse{}, fmt.Errorf("connection error: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return apiResponse{}, apiError(resp.StatusCode, media.ErrorBody(resp))
	}
	data, err := media.ReadBody(resp, maxResponseBytes)
	if err != nil {
		return apiResponse{}, err
	}
	return apiResponse{data: data, contentType: strings.ToLower(resp.Header.Get("Content-Type"))}, nil
}

// apiError renders a Venice error body: its message or detail field when it
// is JSON, the raw text otherwise.
func apiError(status int, body string) error {
	var e struct {
		Message any `json:"message"`
		Detail  any `json:"detail"`
	}
	if json.Unmarshal([]byte(body), &e) == nil {
		for _, v := range []any{e.Message, e.Detail} {
			if v != nil {
				return fmt.Errorf("API returned error: %v", v)
			}
		}
	}
	return fmt.Errorf("API returned status code %d with text: %s", status, body)
}

// fetchImage downloads an image from a user-supplied URL through the guarded
// client. GIF is converted to PNG; other images pass through, as the
// standard library has no decoders for WebP and the like.
func fetchImage(ctx context.Context, url string) ([]byte, error) {
	data, mime, err := media.FetchImage(ctx, tool.ScopeFrom(ctx).Env.Guarded, url, maxInputBytes, fetchTimeout)
	switch {
	case err != nil:
		return nil, err
	case mime == "image/gif":
		return media.ToPNG(data)
	case strings.HasPrefix(mime, "image/"):
		return data, nil
	}
	return nil, media.NotImageError(url, mime)
}

// storeImage puts an image on the CDN and returns its URL and the
// attachment showing it to the user.
func storeImage(ctx context.Context, name string, data []byte) (string, models.Attachment, error) {
	mime, ext, ok := media.ImageType(data)
	if !ok {
		mime, ext = "image/png", "png"
	}
	return media.Store(ctx, "venice_image/"+name, data, mime, ext, models.AttachmentImage)
}
