package veniceimage

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/shopspring/decimal"

	"github.com/crestalnetwork/intentkit/server/models"
	"github.com/crestalnetwork/intentkit/server/tool"
	"github.com/crestalnetwork/intentkit/server/toolsets/image/media"
)

// Generation defaults (the Python VeniceImageConfig).
const (
	defaultNegativePrompt = "(worst quality: 1.4), bad quality, nsfw"
	defaultSize           = 1024
	maxSize               = 2048
	defaultCFGScale       = 7.5
	defaultStylePreset    = "Photographic"
	generationSteps       = 30
)

var stylePresets = []string{
	"3D Model", "Analog Film", "Anime", "Cinematic", "Comic Book", "Craft Clay",
	"Digital Art", "Enhance", "Fantasy Art", "Isometric Style", "Line Art",
	"Lowpoly", "Neon Punk", "Origami", "Photographic", "Pixel Art", "Texture",
	"Advertising", "Food Photography", "Real Estate", "Abstract", "Cubist",
	"Graffiti", "Hyperrealism", "Impressionist", "Pointillism", "Pop Art",
	"Psychedelic", "Renaissance", "Steampunk", "Surrealist", "Typography",
	"Watercolor", "Fighting Game", "GTA", "Super Mario", "Minecraft", "Pokemon",
	"Retro Arcade", "Retro Game", "RPG Fantasy Game", "Strategy Game",
	"Street Fighter", "Legend of Zelda", "Architectural", "Disco", "Dreamscape",
	"Dystopian", "Fairy Tale", "Gothic", "Grunge", "Horror", "Minimalist",
	"Monochrome", "Nautical", "Space", "Stained Glass", "Techwear Fashion",
	"Tribal", "Zentangle", "Collage", "Flat Papercut", "Kirigami", "Paper Mache",
	"Paper Quilling", "Papercut Collage", "Papercut Shadow Box",
	"Stacked Papercut", "Thick Layered Papercut", "Alien", "Film Noir", "HDR",
	"Long Exposure", "Neon Noir", "Silhouette", "Tilt-Shift",
}

// generationInput mirrors VeniceImageGenerationInput. The style_preset
// description is the Python STYLE_PRESETS_DESCRIPTION spelled out, since
// struct tags must be constants (a test keeps it in sync with stylePresets).
// The Python schema's inpainting argument is omitted: it was never sent.
type generationInput struct {
	Prompt         string  `json:"prompt" description:"The main text prompt describing what should be included in the generated image."`
	Seed           *int64  `json:"seed,omitempty" description:"Random seed value to control image generation randomness. Use the same seed to reproduce identical results. If not set, a random seed will be used."`
	NegativePrompt string  `json:"negative_prompt,omitempty" description:"Text describing what should be excluded from the generated image. If not provided, the default agent configuration will be used."`
	Width          int     `json:"width,omitempty" description:"Width of the generated image in pixels. Maximum allowed is 2048. Default is 1024."`
	Height         int     `json:"height,omitempty" description:"Height of the generated image in pixels. Maximum allowed is 2048. Default is 1024."`
	Format         string  `json:"format,omitempty" description:"Output image format. Options are 'png', 'jpeg', or 'webp'. Defaults to 'png'." enum:"png,jpeg,webp"`
	CFGScale       float64 `json:"cfg_scale,omitempty" description:"Classifier-Free Guidance (CFG) scale controls how closely the image follows the prompt. Higher values (1-20) result in more adherence. Default is 7.5."`
	StylePreset    string  `json:"style_preset,omitempty" description:"Optional style preset to apply. Available options: '3D Model', 'Analog Film', 'Anime', 'Cinematic', 'Comic Book', 'Craft Clay', 'Digital Art', 'Enhance', 'Fantasy Art', 'Isometric Style', 'Line Art', 'Lowpoly', 'Neon Punk', 'Origami', 'Photographic', 'Pixel Art', 'Texture', 'Advertising', 'Food Photography', 'Real Estate', 'Abstract', 'Cubist', 'Graffiti', 'Hyperrealism', 'Impressionist', 'Pointillism', 'Pop Art', 'Psychedelic', 'Renaissance', 'Steampunk', 'Surrealist', 'Typography', 'Watercolor', 'Fighting Game', 'GTA', 'Super Mario', 'Minecraft', 'Pokemon', 'Retro Arcade', 'Retro Game', 'RPG Fantasy Game', 'Strategy Game', 'Street Fighter', 'Legend of Zelda', 'Architectural', 'Disco', 'Dreamscape', 'Dystopian', 'Fairy Tale', 'Gothic', 'Grunge', 'Horror', 'Minimalist', 'Monochrome', 'Nautical', 'Space', 'Stained Glass', 'Techwear Fashion', 'Tribal', 'Zentangle', 'Collage', 'Flat Papercut', 'Kirigami', 'Paper Mache', 'Paper Quilling', 'Papercut Collage', 'Papercut Shadow Box', 'Stacked Papercut', 'Thick Layered Papercut', 'Alien', 'Film Noir', 'HDR', 'Long Exposure', 'Neon Noir', 'Silhouette', 'Tilt-Shift'. Defaults to 'Photographic'."`
}

// generationPrice is the flat credit price of every generation model.
var generationPrice = decimal.NewFromInt(50)

var presetList = strings.Join(stylePresets, ", ")

var (
	generationFluentlyXL = newGeneration("venice_image_generation_fluently_xl", "Image Generation (Fluently-XL)", "fluently-xl",
		"Generate images using the Fluently-XL model (via Venice AI).\n"+
			"Aims for improved aesthetics, lighting, realism, and anatomy. Good for professional-quality images.\n"+
			"Provide a text prompt describing the image (up to 1500 chars).\n"+
			"Optionally specify a style preset from the list: "+presetList+".\n"+
			"Supports dimensions up to 2048x2048 (multiple of 8).")

	generationFluxDevUncensored = newGeneration("venice_image_generation_flux_dev_uncensored", "Image Generation (Flux-Dev-Uncensored)", "flux-dev-uncensored",
		"Generate images using Venice AI's Flux Dev Uncensored model.\n"+
			"This is an uncensored version of flux-dev, suitable for unrestricted content including NSFW.\n"+
			"Provide a text prompt describing the image (up to 2048 chars).\n"+
			"Optionally specify a style preset from the list: "+presetList+".\n"+
			"Supports dimensions up to 2048x2048 (multiple of 8).")

	generationFluxDev = newGeneration("venice_image_generation_flux_dev", "Image Generation (Flux-Dev)", "flux-dev",
		"Generate images using Venice AI's Flux Dev model (by Black Forest Labs).\n"+
			"This 12B parameter model is good for research and innovative art workflows.\n"+
			"Provide a text prompt describing the image (up to 2048 chars).\n"+
			"Optionally specify a style preset from the list: "+presetList+".\n"+
			"Supports dimensions up to 2048x2048 (multiple of 8).\n"+
			"Use complies with FLUX.1 [dev] Non-Commercial License.")

	generationLustifySDXL = newGeneration("venice_image_generation_lustify_sdxl", "Image Generation (Lustify-SDXL)", "lustify-sdxl",
		"Generate images using the Lustify SDXL model (via Venice AI).\n"+
			"A photorealistic SDXL model focused on NSFW scenes, but can generate SFW images (objects, animals, fantasy).\n"+
			"Provide a text prompt describing the image (up to 1500 chars).\n"+
			"Optionally specify a style preset from the list: "+presetList+".\n"+
			"Supports dimensions up to 2048x2048 (multiple of 8).")

	generationPonyRealism = newGeneration("venice_image_generation_pony_realism", "Image Generation (Pony-Realism)", "pony-realism",
		"Generate images using the Pony Realism model (via Venice AI).\n"+
			"Creates high-detail, realistic images, good for anime/character designs. Benefits from Danbooru tags (e.g., 'score_9', 'female'/'male').\n"+
			"Provide a text prompt describing the image (up to 1500 chars).\n"+
			"Optionally specify a style preset from the list: "+presetList+".\n"+
			"Supports dimensions up to 2048x2048 (multiple of 8). Marked as 'most_uncensored'.")

	generationStableDiffusion35 = newGeneration("venice_image_generation_stable_diffusion_3_5", "Image Generation (Stable Diffusion 3.5 - Alt ID)", "stable-diffusion-3.5",
		"Generate images using Stability AI's Stable Diffusion 3.5 Large model (alternative ID via Venice AI).\n"+
			"Ideal for artworks, design processes, and educational use. Not for factual representations.\n"+
			"Provide a text prompt describing the image (up to 1500 chars).\n"+
			"Optionally specify a style preset from the list: "+presetList+".\n"+
			"Supports dimensions up to 2048x2048 (multiple of 16).\n"+
			"Use must comply with Stability AI's Acceptable Use Policy.")

	generationVeniceSD35 = newGeneration("venice_image_generation_venice_sd35", "Image Generation (Venice SD3.5)", "venice-sd35",
		"Generate images using Stability AI's Stable Diffusion 3.5 Large model (via Venice AI).\n"+
			"Ideal for artworks, design processes, and educational use. Not for factual representations.\n"+
			"Provide a text prompt describing the image (up to 1500 chars).\n"+
			"Optionally specify a style preset from the list: "+presetList+".\n"+
			"Supports dimensions up to 2048x2048 (multiple of 16).\n"+
			"Use must comply with Stability AI's Acceptable Use Policy.")
)

// newGeneration builds the tool of one Venice image model; they differ only
// in the model id they request.
func newGeneration(name, title, modelID, description string) *tool.Tool {
	return tool.New(tool.Spec{
		Name:        name,
		Title:       title,
		Description: description,
		Price:       generationPrice,
	}, func(ctx context.Context, in generationInput) (tool.Result, error) {
		return generate(ctx, modelID, in)
	})
}

func generate(ctx context.Context, modelID string, in generationInput) (tool.Result, error) {
	width, height := cmp.Or(in.Width, defaultSize), cmp.Or(in.Height, defaultSize)
	if width > maxSize || height > maxSize {
		return tool.Result{}, fmt.Errorf("validation error: width and height must be at most %d", maxSize)
	}
	format := cmp.Or(in.Format, "png")
	if format != "png" && format != "jpeg" && format != "webp" {
		return tool.Result{}, errors.New("validation error: format must be one of png, jpeg, webp")
	}
	if err := media.RequireStorage(ctx); err != nil {
		return tool.Result{}, err
	}

	payload := map[string]any{
		"model":               modelID,
		"prompt":              in.Prompt,
		"width":               width,
		"height":              height,
		"format":              format,
		"steps":               generationSteps,
		"safe_mode":           true,
		"hide_watermark":      true,
		"embed_exif_metadata": false,
		"cfg_scale":           cmp.Or(in.CFGScale, defaultCFGScale),
		"style_preset":        cmp.Or(in.StylePreset, defaultStylePreset),
		"negative_prompt":     cmp.Or(in.NegativePrompt, defaultNegativePrompt),
		"return_binary":       false,
	}
	if in.Seed != nil {
		payload["seed"] = *in.Seed
	}
	resp, err := post(ctx, "/api/v1/image/generate", payload)
	if err != nil {
		return tool.Result{}, fmt.Errorf("venice image generation API error: %w", err)
	}

	// Every field but the images is passed through to the model.
	var result map[string]json.RawMessage
	if err := json.Unmarshal(resp.data, &result); err != nil {
		return tool.Result{}, fmt.Errorf("failed to parse JSON response: %w", err)
	}
	var images [][]byte // encoding/json decodes base64 directly
	if raw, ok := result["images"]; ok {
		if err := json.Unmarshal(raw, &images); err != nil {
			return tool.Result{}, errors.New("invalid base64 image data")
		}
	}
	if len(images) == 0 || len(images[0]) == 0 {
		return tool.Result{}, errors.New("no image data found in Venice Image API response")
	}
	image := images[0]
	delete(result, "images")

	url, att, err := storeImage(ctx, modelID, image)
	if err != nil {
		return tool.Result{}, err
	}
	sum := sha256.Sum256(image)
	result["image_url"], _ = json.Marshal(url)
	result["image_bytes_sha256"], _ = json.Marshal(hex.EncodeToString(sum[:]))
	res, err := tool.JSON(result)
	if err != nil {
		return tool.Result{}, err
	}
	res.Attachments = []models.Attachment{att}
	return res, nil
}
