// Package veniceaudio converts text to speech with the Venice AI API.
package veniceaudio

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/crestalnetwork/intentkit/server/models"
	"github.com/crestalnetwork/intentkit/server/tool"
	"github.com/crestalnetwork/intentkit/server/toolsets/image/media"
)

//go:embed venice_logo.jpg
var icon []byte

// baseURL is the Venice API; a variable so tests can point it at a fake.
var baseURL = "https://api.venice.ai"

const (
	// ttsModel is the Venice speech engine.
	ttsModel = "tts-kokoro"
	// maxAudioBytes caps a generated clip.
	maxAudioBytes = 20 << 20
	maxInputChars = 4096
	apiTimeout    = 120 * time.Second
)

var audioFormats = []string{"mp3", "opus", "aac", "flac", "wav", "pcm"}

func init() {
	tool.Register(&tool.Toolset{
		Name:        "venice_audio",
		Title:       "Venice Audio Tools",
		Description: "Configuration for the Venice Audio tool.",
		Tags:        []string{"AI", "Audio"},
		Icon:        "venice_logo.jpg",
		IconData:    icon,
		Available: func(env *tool.Env) bool {
			return env.Config.Tools.Venice != "" && env.Storage != nil
		},
		Tools: []*tool.Tool{textToSpeech},
	})
}

type ttsInput struct {
	VoiceInput     string  `json:"voice_input" description:"Text to generate audio for (max 4096 chars)."`
	VoiceModel     string  `json:"voice_model" description:"Voice model for TTS generation."`
	Speed          float64 `json:"speed,omitempty" description:"Audio speed, 0.25-4.0. Default 1.0."`
	ResponseFormat string  `json:"response_format,omitempty" description:"Output audio format." enum:"mp3,opus,aac,flac,wav,pcm"`
}

var textToSpeech = tool.New(tool.Spec{
	Name:  "venice_audio_text_to_speech",
	Title: "Text to Speech",
	Description: "Convert text to speech using Venice AI. " +
		"Supports speed adjustment and multiple audio formats.",
}, func(ctx context.Context, in ttsInput) (tool.Result, error) {
	chars := utf8.RuneCountInString(in.VoiceInput)
	if chars == 0 || chars > maxInputChars {
		return tool.Result{}, fmt.Errorf("validation error: voice_input must be 1-%d characters", maxInputChars)
	}
	if in.VoiceModel == "" {
		return tool.Result{}, errors.New("validation error: voice_model is required")
	}
	speed := cmp.Or(in.Speed, 1.0)
	if speed < 0.25 || speed > 4 {
		return tool.Result{}, errors.New("validation error: speed must be between 0.25 and 4.0")
	}
	format := cmp.Or(in.ResponseFormat, "mp3")
	if !slices.Contains(audioFormats, format) {
		return tool.Result{}, fmt.Errorf("validation error: response_format must be one of %s", strings.Join(audioFormats, ", "))
	}
	if err := media.RequireStorage(ctx); err != nil {
		return tool.Result{}, err
	}

	audio, mime, err := speak(ctx, map[string]any{
		"model":           ttsModel,
		"input":           in.VoiceInput,
		"voice":           in.VoiceModel,
		"response_format": format,
		"speed":           speed,
		"streaming":       false,
	})
	if err != nil {
		return tool.Result{}, err
	}

	url, att, err := media.Store(ctx, "venice_audio", audio, mime, format, models.AttachmentAudio)
	if err != nil {
		return tool.Result{}, err
	}
	sum := sha256.Sum256(audio)
	res, err := tool.JSON(map[string]any{
		"audio_url":          url,
		"audio_bytes_sha256": hex.EncodeToString(sum[:]),
		"content_type":       mime,
		"voice_model":        in.VoiceModel,
		"tts_engine":         ttsModel,
		"speed":              speed,
		"response_format":    format,
		"input_text_length":  chars,
		"error":              false,
		"status_code":        http.StatusOK,
	})
	if err != nil {
		return tool.Result{}, err
	}
	res.Attachments = []models.Attachment{att}
	return res, nil
})

// speak calls /audio/speech and returns the audio bytes and their MIME type.
// The body is binary, so this reads it directly instead of through tool.Do.
func speak(ctx context.Context, payload map[string]any) ([]byte, string, error) {
	s := tool.ScopeFrom(ctx)
	ctx, cancel := context.WithTimeout(ctx, apiTimeout)
	defer cancel()
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+"/api/v1/audio/speech", bytes.NewReader(body))
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("Authorization", "Bearer "+s.Env.Config.Tools.Venice)
	req.Header.Set("Content-Type", "application/json")
	resp, err := s.Env.HTTP.Do(req)
	if err != nil {
		return nil, "", fmt.Errorf("venice audio request failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	contentType := strings.ToLower(resp.Header.Get("Content-Type"))
	if resp.StatusCode != http.StatusOK || !strings.HasPrefix(contentType, "audio/") {
		return nil, "", fmt.Errorf("venice audio API returned a non-success status or unexpected content type (HTTP %d): %s",
			resp.StatusCode, media.ErrorBody(resp))
	}
	audio, err := media.ReadBody(resp, maxAudioBytes)
	if err != nil {
		return nil, "", fmt.Errorf("failed to read generated audio: %w", err)
	}
	if len(audio) == 0 {
		return nil, "", errors.New("API returned success status but response body was empty")
	}
	mime, _, _ := strings.Cut(contentType, ";")
	return audio, strings.TrimSpace(mime), nil
}
