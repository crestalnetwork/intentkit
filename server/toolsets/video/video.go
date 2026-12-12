// Package video generates videos through OpenRouter's video API: submit a
// job (POST /videos), poll it (GET /videos/{id}) and download the result
// (GET /videos/{id}/content), then store it and show it to the user.
//
// Billing is metered: providers charge on the actual output and OpenRouter
// reports it as usage.cost, which the tool returns as CostUSD. The flat price
// is the fallback for a job that finishes without a cost figure.
package video

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/shopspring/decimal"
	"go.uber.org/zap"

	"github.com/crestalnetwork/intentkit/server/models"
	"github.com/crestalnetwork/intentkit/server/tool"
	"github.com/crestalnetwork/intentkit/server/toolsets/image/media"
)

//go:embed video.svg
var icon []byte

// baseURL is the OpenRouter API; a variable so tests can point it at a fake.
var baseURL = "https://openrouter.ai/api/v1"

// Polling schedule. Jobs run from seconds to minutes, so back off from a
// quick first check. Variables so tests can shrink them.
var (
	firstPollDelay  = 2 * time.Second
	maxPollInterval = 10 * time.Second
	maxPollTime     = 5 * time.Minute
)

const (
	// maxPollErrors is the run of failed status requests tolerated before
	// giving up on a job the provider is already billing for.
	maxPollErrors   = 3
	pollTimeout     = 30 * time.Second
	submitTimeout   = 2 * time.Minute
	downloadTimeout = 2 * time.Minute
	fetchTimeout    = 30 * time.Second
	maxVideoBytes   = 100 << 20
	maxImageBytes   = 20 << 20
)

func init() {
	tool.Register(&tool.Toolset{
		Name:        "video",
		Title:       "Video Generation",
		Description: "Generate videos from text prompts or images using Seedance and MiniMax models.",
		Tags:        []string{"Media", "AI"},
		Icon:        "video.svg",
		IconData:    icon,
		Available: func(env *tool.Env) bool {
			return env.Config.LLM.OpenRouterAPIKey != "" && env.Storage != nil
		},
		Tools: []*tool.Tool{seedanceMini, seedance, hailuo},
	})
}

type input struct {
	Prompt string `json:"prompt" description:"Video description prompt"`
	Image  string `json:"image,omitempty" description:"Optional input image URL, used as the first frame for image-to-video generation"`
}

var (
	seedanceMini = newVideo(tool.Spec{
		Name:  "video_seedance_mini",
		Title: "Seedance 2.0 Mini",
		Description: "Generate videos from text prompts or an input image using ByteDance " +
			"Seedance 2.0 Mini. The cheap, fast option — use it for drafts and " +
			"quick iteration. Up to 720p.",
		Price: decimal.NewFromInt(500),
	}, "bytedance/seedance-2.0-mini")

	seedance = newVideo(tool.Spec{
		Name:  "video_seedance",
		Title: "Seedance 2.5",
		Description: "Generate videos from text prompts or an input image using ByteDance " +
			"Seedance 2.5. Best for long-form storytelling and reference-based " +
			"generation. Up to 720p.",
		Price: decimal.NewFromInt(1500),
	}, "bytedance/seedance-2.5")

	// hailuo keeps the name it had while backed by MiniMax's own Hailuo
	// endpoint, so agents that enabled it keep the tool.
	hailuo = newVideo(tool.Spec{
		Name:  "video_hailuo",
		Title: "MiniMax H3",
		Description: "Generate videos from text prompts or an input image using MiniMax H3. " +
			"Omni-modal generation with native audio. Up to 2K.",
		Price: decimal.NewFromInt(800),
	}, "minimax/hailuo-3")
)

func newVideo(spec tool.Spec, model string) *tool.Tool {
	return tool.New(spec, func(ctx context.Context, in input) (tool.Result, error) {
		return generate(ctx, spec.Name, model, in)
	})
}

func generate(ctx context.Context, name, model string, in input) (tool.Result, error) {
	s := tool.ScopeFrom(ctx)
	if err := media.RequireStorage(ctx); err != nil {
		return tool.Result{}, err
	}
	headers := media.OpenRouterHeaders(s.Env.Config.LLM.OpenRouterAPIKey)

	body := map[string]any{"model": model, "prompt": in.Prompt}
	if in.Image != "" {
		frame, mime, err := media.FetchImage(ctx, s.Env.Guarded, in.Image, maxImageBytes, fetchTimeout)
		if err != nil {
			return tool.Result{}, err
		}
		// Pages and other text are never images. Unrecognized binary types
		// (HEIC, AVIF, ...) are labeled PNG, as the Python port did.
		if strings.HasPrefix(mime, "text/") {
			return tool.Result{}, media.NotImageError(in.Image, mime)
		}
		if _, _, ok := media.ImageType(frame); !ok {
			mime = "image/png"
		}
		body["frame_images"] = []map[string]any{{
			"type":       "image_url",
			"frame_type": "first_frame",
			"image_url":  map[string]string{"url": media.DataURL(mime, frame)},
		}}
	}
	var submitted job
	if err := tool.DoJSON(ctx, tool.Request{
		Method: http.MethodPost, URL: baseURL + "/videos", Headers: headers, Body: body, Timeout: submitTimeout,
	}, &submitted); err != nil {
		return tool.Result{}, fmt.Errorf("OpenRouter video request failed: %w", err)
	}
	if submitted.ID == "" {
		return tool.Result{}, errors.New("no job id in OpenRouter video response")
	}

	done, err := poll(ctx, s, name, submitted.ID, headers)
	if err != nil {
		return tool.Result{}, err
	}
	video, mime, err := download(ctx, s.Env.HTTP, submitted.ID, headers)
	if err != nil {
		return tool.Result{}, err
	}
	cost := done.costUSD()
	if cost == nil {
		s.Env.Log.Warn("video job reported no usage cost; billing at the flat price",
			zap.String("tool", name), zap.String("job", submitted.ID))
	}

	u, att, err := media.Store(ctx, "video/"+name, video, mime, videoExt(mime), models.AttachmentVideo)
	if err != nil {
		return tool.Result{}, err
	}
	return tool.Result{
		Text: fmt.Sprintf("Video generated successfully: %s . "+
			"The video has been displayed to the user via attachment. "+
			"Do not include the video URL in your response unless the user explicitly asks for it.", u),
		Attachments: []models.Attachment{att},
		CostUSD:     cost,
	}, nil
}

// job is a video generation job as OpenRouter reports it.
type job struct {
	ID     string          `json:"id"`
	Status string          `json:"status"`
	Error  json.RawMessage `json:"error"`
	Usage  *usage          `json:"usage"`
}

// usage is the job's billing; the cost stays raw JSON so a malformed
// figure does not fail the whole status decode.
type usage struct {
	Cost json.RawMessage `json:"cost"`
}

// costUSD returns the job's reported cost, or nil when it reported none.
// The raw JSON number is parsed exactly, without a float round trip.
func (j *job) costUSD() *decimal.Decimal {
	if j.Usage == nil || len(j.Usage.Cost) == 0 {
		return nil
	}
	var n json.Number
	if json.Unmarshal(j.Usage.Cost, &n) != nil {
		return nil // null, or not a number
	}
	d, err := decimal.NewFromString(n.String())
	if err != nil {
		return nil
	}
	return &d
}

func (j *job) errorText() string {
	var s string
	if json.Unmarshal(j.Error, &s) == nil && s != "" {
		return s
	}
	if len(j.Error) > 0 && string(j.Error) != "null" {
		return string(j.Error)
	}
	return "no detail given"
}

// poll waits for a submitted job to complete, fail, or time out.
//
// A failing status request is not a failing job: the provider bills for the
// generation either way, so a flaky poll is retried until a run of errors
// looks like a real outage or the deadline passes. The deadline is
// wall-clock, so request latency counts against it too.
func poll(ctx context.Context, s *tool.Scope, name, id string, headers map[string]string) (*job, error) {
	deadline := time.Now().Add(maxPollTime)
	delay := firstPollDelay
	failures := 0
	for {
		// Checked before sleeping, so an expired budget isn't spent on one
		// more wait and one more request.
		if !time.Now().Before(deadline) {
			return nil, fmt.Errorf("video generation timed out after %d seconds", int(maxPollTime.Seconds()))
		}
		if err := sleep(ctx, delay); err != nil {
			return nil, err
		}
		delay = min(delay*2, maxPollInterval)

		var j job
		err := tool.DoJSON(ctx, tool.Request{
			URL: baseURL + "/videos/" + url.PathEscape(id), Headers: headers, Timeout: pollTimeout,
		}, &j)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			failures++
			if failures >= maxPollErrors || !time.Now().Before(deadline) {
				return nil, fmt.Errorf("failed to poll video generation: %w", err)
			}
			s.Env.Log.Warn("video poll failed, retrying", zap.String("tool", name), zap.String("job", id),
				zap.Int("failures", failures), zap.Error(err))
			continue
		}
		failures = 0

		switch j.Status {
		case "completed":
			return &j, nil
		case "failed", "cancelled", "expired":
			return nil, fmt.Errorf("video generation %s: %s", j.Status, j.errorText())
		}
	}
}

func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// download fetches the finished video, refusing an oversized body without
// buffering it.
func download(ctx context.Context, client *http.Client, id string, headers map[string]string) ([]byte, string, error) {
	ctx, cancel := context.WithTimeout(ctx, downloadTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"/videos/"+url.PathEscape(id)+"/content", nil)
	if err != nil {
		return nil, "", err
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, "", fmt.Errorf("failed to download generated video: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, "", fmt.Errorf("failed to download generated video: HTTP %d %s", resp.StatusCode, media.ErrorBody(resp))
	}
	video, err := media.ReadBody(resp, maxVideoBytes)
	if err != nil {
		return nil, "", fmt.Errorf("failed to read generated video: %w", err)
	}
	// Keep the provider's container; MP4 unless it says otherwise.
	mime, _, _ := strings.Cut(strings.ToLower(resp.Header.Get("Content-Type")), ";")
	mime = strings.TrimSpace(mime)
	if !strings.HasPrefix(mime, "video/") {
		mime = "video/mp4"
	}
	return video, mime, nil
}

// videoExt returns the file extension of a video MIME type.
func videoExt(mime string) string {
	switch mime {
	case "video/webm":
		return "webm"
	case "video/quicktime":
		return "mov"
	}
	return "mp4"
}
