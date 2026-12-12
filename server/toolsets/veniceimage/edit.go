package veniceimage

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"unicode/utf8"

	"github.com/crestalnetwork/intentkit/server/models"
	"github.com/crestalnetwork/intentkit/server/tool"
	"github.com/crestalnetwork/intentkit/server/toolsets/image/media"
)

const defaultReplication = 0.35

type upscaleInput struct {
	ImageURL    string  `json:"image_url" description:"The URL of the image to upscale. Must be a publicly accessible URL."`
	Replication float64 `json:"replication,omitempty" description:"How strongly lines and noise in the base image are preserved. Higher values are noisier but less plastic/AI \"generated\"/hallucinated. Must be between 0.1 and 1.Required range: 0.1 <= x <= 1"`
	Scale       int     `json:"scale,omitempty" description:"The factor by which to upscale the image (either 2 or 4). Defaults to 2."`
}

var imageUpscale = tool.New(tool.Spec{
	Name:  "venice_image_upscale",
	Title: "Image Upscale",
	Description: "Upscales an existing image from a URL using Venice AI.\n" +
		"Provide the public URL of the image to upscale.\n" +
		"Specify the desired scale factor: 2 (for 2x upscale) or 4 (for 4x upscale).\n" +
		"Returns the URL of the upscaled image.",
}, func(ctx context.Context, in upscaleInput) (tool.Result, error) {
	scale := cmp.Or(in.Scale, 2)
	if scale != 2 && scale != 4 {
		return tool.Result{}, errors.New("validation error: scale must be 2 or 4")
	}
	if err := media.RequireStorage(ctx); err != nil {
		return tool.Result{}, err
	}
	image, err := fetchImage(ctx, in.ImageURL)
	if err != nil {
		return tool.Result{}, err
	}
	resp, err := post(ctx, "/api/v1/image/upscale", map[string]any{
		"image":       media.Base64(image),
		"scale":       scale,
		"replication": cmp.Or(in.Replication, defaultReplication),
	})
	if err != nil {
		return tool.Result{}, fmt.Errorf("venice image upscale API error: %w", err)
	}
	return imageResult(ctx, "venice_image_upscale", resp)
})

type enhanceInput struct {
	ImageURL          string   `json:"image_url" description:"The URL of the image to enhance. Must be a publicly accessible URL."`
	EnhancePrompt     string   `json:"enhancePrompt" description:"Required prompt describing the desired enhancement style. Best used with short descriptors like 'gold', 'marble', or 'angry, menacing'."`
	Replication       float64  `json:"replication,omitempty" description:"How strongly lines and noise in the base image are preserved. Higher values retain more noise and detail but are less smooth."`
	EnhanceCreativity *float64 `json:"enhanceCreativity,omitempty" description:"How much the enhancement AI is allowed to change the image. 0 = minimal change, 1 = generate a new image entirely."`
}

var imageEnhance = tool.New(tool.Spec{
	Name:  "venice_image_enhance",
	Title: "Image Enhance",
	Description: "Enhances an existing image from a URL using Venice AI.\n" +
		"Provide the public URL of the image to enhance.\n" +
		"Specify enhancement creativity level and a required prompt for style.\n" +
		"Returns the URL of the enhanced image.",
}, func(ctx context.Context, in enhanceInput) (tool.Result, error) {
	if in.EnhancePrompt == "" || utf8.RuneCountInString(in.EnhancePrompt) > 1500 {
		return tool.Result{}, errors.New("validation error: enhancePrompt must be 1-1500 characters")
	}
	replication := cmp.Or(in.Replication, defaultReplication)
	if replication < 0.1 || replication > 1 {
		return tool.Result{}, errors.New("validation error: replication must be between 0.1 and 1")
	}
	creativity := 0.5
	if in.EnhanceCreativity != nil {
		creativity = *in.EnhanceCreativity
	}
	if creativity < 0 || creativity > 1 {
		return tool.Result{}, errors.New("validation error: enhanceCreativity must be between 0 and 1")
	}
	if err := media.RequireStorage(ctx); err != nil {
		return tool.Result{}, err
	}
	image, err := fetchImage(ctx, in.ImageURL)
	if err != nil {
		return tool.Result{}, err
	}
	resp, err := post(ctx, "/api/v1/image/upscale", map[string]any{
		"image":             media.Base64(image),
		"scale":             1,
		"enhance":           true,
		"replication":       replication,
		"enhanceCreativity": creativity,
		"enhancePrompt":     in.EnhancePrompt,
	})
	if err != nil {
		return tool.Result{}, fmt.Errorf("venice image enhance API error: %w", err)
	}
	return imageResult(ctx, "venice_image_enhance", resp)
})

// imageResult stores an image answer and returns its URL; a JSON answer is
// passed through as the API sent it.
func imageResult(ctx context.Context, name string, resp apiResponse) (tool.Result, error) {
	if !resp.isImage() {
		return compactJSON(resp.data)
	}
	url, att, err := storeImage(ctx, name, resp.data)
	if err != nil {
		return tool.Result{}, err
	}
	res, err := tool.JSON(map[string]any{"success": true, "result": url})
	if err != nil {
		return tool.Result{}, err
	}
	res.Attachments = []models.Attachment{att}
	return res, nil
}

// compactJSON passes a JSON answer through; anything else is an error, so
// binary bodies never reach the model.
func compactJSON(data []byte) (tool.Result, error) {
	var buf bytes.Buffer
	if err := json.Compact(&buf, data); err != nil {
		return tool.Result{}, fmt.Errorf("failed to parse JSON response: %w", err)
	}
	return tool.Text(buf.String()), nil
}

type visionInput struct {
	ImageURL string `json:"image_url" description:"The URL of the image to to be described by the Vision model. Must be a publicly accessible URL."`
}

const (
	visionModel        = "qwen-2.5-vl"
	visionSystemPrompt = "You are an AI model that provides detailed descriptions of images. " +
		"When given an image, you must respond with a description that is as comprehensive and detailed as possible. " +
		"Focus on identifying all objects, colors, textures, and any other relevant features present in the image. " +
		"Provide a thorough and exhaustive account of what is visible in the image."
	visionUserPrompt = "Provide an extremely detailed description of the image, focusing on every discernible aspect. " +
		"Include information about objects, colors, textures, lighting conditions, artistic style (if applicable), " +
		"composition, and any other relevant details that would allow someone to accurately understand and potentially " +
		"recreate the image. Be as thorough and comprehensive as possible."
)

var imageVision = tool.New(tool.Spec{
	Name:  "venice_image_vision",
	Title: "Image Vision",
	Description: "Describes an image from a URL using Venice AI.\n" +
		"Provide the public URL of the image to describe.\n" +
		"Returns a descriptive text of the image.",
	Parallel: true,
}, func(ctx context.Context, in visionInput) (tool.Result, error) {
	// Venice reads the URL itself; probing it first rejects URLs that do not
	// serve a reachable image before the model call is paid for.
	if err := media.ProbeImage(ctx, tool.ScopeFrom(ctx).Env.Guarded, in.ImageURL, fetchTimeout); err != nil {
		return tool.Result{}, err
	}
	resp, err := post(ctx, "/api/v1/chat/completions", map[string]any{
		"model": visionModel,
		"messages": []map[string]any{
			{"role": "system", "content": []map[string]any{{"type": "text", "text": visionSystemPrompt}}},
			{"role": "user", "content": []map[string]any{
				{"type": "text", "text": visionUserPrompt},
				{"type": "image_url", "image_url": map[string]string{"url": in.ImageURL}},
			}},
		},
	})
	if err != nil {
		return tool.Result{}, fmt.Errorf("venice image vision API error: %w", err)
	}
	return compactJSON(resp.data)
})
