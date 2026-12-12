// Package media holds the helpers shared by the media toolsets (image,
// video, venice_image, venice_audio): size-capped downloads, image type
// sniffing and conversion, base64 encoding, and storing generated files on
// the CDN.
package media

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"image"
	_ "image/gif" // GIF input is converted to PNG
	_ "image/jpeg"
	"image/png"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/crestalnetwork/intentkit/server/models"
	"github.com/crestalnetwork/intentkit/server/tool"
)

// ErrNoStorage is returned when object storage is not configured.
var ErrNoStorage = errors.New("S3 storage is not configured")

// RequireStorage fails early, before paying for work whose result could not
// be stored.
func RequireStorage(ctx context.Context) error {
	if tool.ScopeFrom(ctx).Env.Storage == nil {
		return ErrNoStorage
	}
	return nil
}

// Store puts generated media on the CDN under "<agent_id>/<dir>/<id>.<ext>"
// and returns its URL and an attachment of kind (models.AttachmentImage, ...)
// that shows it to the user.
func Store(ctx context.Context, dir string, data []byte, mime, ext, kind string) (string, models.Attachment, error) {
	s := tool.ScopeFrom(ctx)
	if s.Env.Storage == nil {
		return "", models.Attachment{}, ErrNoStorage
	}
	key := s.Agent.ID + "/" + dir + "/" + models.NewID() + "." + ext
	u, err := s.Env.Storage.Put(ctx, key, data, mime)
	if err != nil {
		return "", models.Attachment{}, fmt.Errorf("failed to store %s: %w", kind, err)
	}
	return u, models.Attachment{Type: kind, URL: &u}, nil
}

// ReadBody reads a response body of at most limit bytes. The buffer is
// sized from Content-Length up front, so a large body is not regrown and
// copied while it is read.
func ReadBody(resp *http.Response, limit int64) ([]byte, error) {
	if resp.ContentLength > limit {
		return nil, fmt.Errorf("body larger than %s", size(limit))
	}
	var buf bytes.Buffer
	if resp.ContentLength > 0 {
		// MinRead leaves room for the read that detects EOF.
		buf.Grow(int(resp.ContentLength) + bytes.MinRead)
	}
	if _, err := buf.ReadFrom(io.LimitReader(resp.Body, limit+1)); err != nil {
		return nil, err
	}
	if int64(buf.Len()) > limit {
		return nil, fmt.Errorf("body larger than %s", size(limit))
	}
	return buf.Bytes(), nil
}

func size(n int64) string {
	if n >= 1<<20 && n%(1<<20) == 0 {
		return fmt.Sprintf("%d MB", n>>20)
	}
	return fmt.Sprintf("%d bytes", n)
}

// ErrorBody reads the start of an error response for the error message.
func ErrorBody(resp *http.Response) string {
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
	return tool.Truncate(string(b), 500)
}

// get starts a GET of url; the caller closes the body and calls cancel.
func get(ctx context.Context, client *http.Client, url string, timeout time.Duration) (*http.Response, context.CancelFunc, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		cancel()
		return nil, nil, fmt.Errorf("invalid image URL %q: %w", url, err)
	}
	resp, err := client.Do(req)
	if err != nil {
		cancel()
		return nil, nil, fmt.Errorf("failed to fetch image: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		_ = resp.Body.Close()
		cancel()
		return nil, nil, fmt.Errorf("HTTP error fetching image %s: Status %d", url, resp.StatusCode)
	}
	return resp, cancel, nil
}

// FetchImage downloads url through client (Env.Guarded for URLs from tool
// arguments or model output) and returns the bytes with their sniffed MIME
// type; callers decide what to do with non-images.
func FetchImage(ctx context.Context, client *http.Client, url string, limit int64, timeout time.Duration) ([]byte, string, error) {
	resp, cancel, err := get(ctx, client, url, timeout)
	if err != nil {
		return nil, "", err
	}
	defer cancel()
	defer func() { _ = resp.Body.Close() }()
	data, err := ReadBody(resp, limit)
	if err != nil {
		return nil, "", fmt.Errorf("error fetching image %s: %w", url, err)
	}
	return data, http.DetectContentType(data), nil
}

// ProbeImage checks that url serves an image, reading only the bytes
// content sniffing needs.
func ProbeImage(ctx context.Context, client *http.Client, url string, timeout time.Duration) error {
	resp, cancel, err := get(ctx, client, url, timeout)
	if err != nil {
		return err
	}
	defer cancel()
	defer func() { _ = resp.Body.Close() }()
	head := make([]byte, 512)
	n, err := io.ReadFull(resp.Body, head)
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, io.EOF) {
		return fmt.Errorf("error fetching image %s: %w", url, err)
	}
	if mime := http.DetectContentType(head[:n]); !strings.HasPrefix(mime, "image/") {
		return NotImageError(url, mime)
	}
	return nil
}

// NotImageError reports a URL that did not serve an image.
func NotImageError(url, mime string) error {
	return fmt.Errorf("URL %s did not return a recognizable image format. Detected: %s", url, mime)
}

// ImageType returns the MIME type and file extension of image bytes; ok is
// false when content sniffing does not recognize an image.
func ImageType(data []byte) (mime, ext string, ok bool) {
	mime = http.DetectContentType(data)
	ext, ok = strings.CutPrefix(mime, "image/")
	switch ext {
	case "jpeg":
		ext = "jpg"
	case "x-icon":
		ext = "ico"
	}
	return mime, ext, ok
}

// maxConvertPixels bounds the decode of an image converted to PNG.
const maxConvertPixels = 40_000_000

// pngEncoder favors speed: converted images are only sent on to a provider.
var pngEncoder = png.Encoder{CompressionLevel: png.BestSpeed}

// ToPNG re-encodes an image the standard library decodes (GIF, JPEG, PNG)
// as PNG.
func ToPNG(data []byte) ([]byte, error) {
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("failed to convert image to PNG: %w", err)
	}
	if cfg.Width*cfg.Height > maxConvertPixels {
		return nil, fmt.Errorf("failed to convert image (%s) to PNG: %dx%d is too large", format, cfg.Width, cfg.Height)
	}
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("failed to convert image (%s) to PNG: %w", format, err)
	}
	var buf bytes.Buffer
	if err := pngEncoder.Encode(&buf, img); err != nil {
		return nil, fmt.Errorf("failed to convert image (%s) to PNG: %w", format, err)
	}
	return buf.Bytes(), nil
}

// Base64 encodes data with standard base64 in a single allocation.
func Base64(data []byte) string {
	return encode("", data)
}

// DataURL encodes data as a base64 data URL in a single allocation.
func DataURL(mime string, data []byte) string {
	return encode("data:"+mime+";base64,", data)
}

func encode(prefix string, data []byte) string {
	var b strings.Builder
	b.Grow(len(prefix) + base64.StdEncoding.EncodedLen(len(data)))
	b.WriteString(prefix)
	enc := base64.NewEncoder(base64.StdEncoding, &b)
	_, _ = enc.Write(data) // a strings.Builder never fails
	_ = enc.Close()
	return b.String()
}

// OpenRouterHeaders returns the auth and attribution headers of an
// OpenRouter call; attribution credits IntentKit in OpenRouter's rankings.
func OpenRouterHeaders(key string) map[string]string {
	return map[string]string{
		"Authorization":           "Bearer " + key,
		"HTTP-Referer":            "https://github.com/crestalnetwork/intentkit",
		"X-OpenRouter-Title":      "IntentKit",
		"X-OpenRouter-Categories": "cloud-agent",
	}
}
