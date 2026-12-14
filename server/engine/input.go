package engine

import (
	"context"
	"fmt"
	"io"
	"mime"
	"net/http"
	"path"
	"strings"
	"sync"
	"time"

	"charm.land/fantasy"

	"github.com/crestalnetwork/intentkit/server/llm"
	"github.com/crestalnetwork/intentkit/server/models"
)

// maxMediaBytes caps one downloaded attachment.
const maxMediaBytes = 20 << 20

var mediaDefaults = map[string]string{
	models.AttachmentImage: "image/jpeg",
	models.AttachmentAudio: "audio/mpeg",
	models.AttachmentVideo: "video/mp4",
	models.AttachmentFile:  "application/octet-stream",
}

// unsupportedMedia returns the system message type for the first attachment
// the model cannot read, or "".
func unsupportedMedia(m *llm.ModelInfo, atts []models.Attachment) models.SystemMessageType {
	for _, a := range atts {
		if a.URL == nil || *a.URL == "" {
			continue
		}
		switch a.Type {
		case models.AttachmentImage:
			if !m.SupportsImage {
				return models.SysImageInputNotSupported
			}
		case models.AttachmentAudio:
			if !m.SupportsAudio {
				return models.SysAudioInputNotSupported
			}
		case models.AttachmentVideo:
			if !m.SupportsVideo {
				return models.SysVideoInputNotSupported
			}
		case models.AttachmentFile:
			if !m.SupportsFile {
				return models.SysFileInputNotSupported
			}
		}
	}
	return ""
}

func mediaAttachments(atts []models.Attachment) []models.Attachment {
	var out []models.Attachment
	for _, a := range atts {
		if _, ok := mediaDefaults[a.Type]; ok && a.URL != nil && *a.URL != "" {
			out = append(out, a)
		}
	}
	return out
}

// userText adds attachment URLs and the message's arrival time only to
// the model context. Store the timestamp once so history and retries
// keep the original instant, even if the user changes time zones.
func userText(msg string, atts []models.Attachment, at time.Time) string {
	var b strings.Builder
	b.Grow(len(msg) + 128)
	b.WriteString(msg)
	if media := mediaAttachments(atts); len(media) > 0 {
		b.WriteString("\n\n[Attachments in this message - use these URLs when delegating to other agents]")
		for _, a := range media {
			fmt.Fprintf(&b, "\n- [%s] %s", a.Type, *a.URL)
		}
	}
	fmt.Fprintf(&b, "\n\n<current_time timezone=%q weekday=%q unix=\"%d\">%s</current_time>",
		at.Location().String(), at.Weekday().String(), at.Unix(), at.Format(time.RFC3339))
	return b.String()
}

// fetchMedia downloads the media attachments for the current turn in
// parallel. Media is only sent with the turn it arrives in; the stored
// history keeps the URL list (see userText), which keeps threads small.
func fetchMedia(ctx context.Context, client *http.Client, atts []models.Attachment) ([]fantasy.FilePart, error) {
	media := mediaAttachments(atts)
	if len(media) == 0 {
		return nil, nil
	}
	parts := make([]fantasy.FilePart, len(media))
	errs := make([]error, len(media))
	var wg sync.WaitGroup
	for i, a := range media {
		wg.Go(func() {
			defer captureWorkerPanic(&errs[i])
			parts[i], errs[i] = fetchOne(ctx, client, a)
		})
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return nil, err
		}
	}
	return parts, nil
}

func fetchOne(ctx context.Context, client *http.Client, a models.Attachment) (fantasy.FilePart, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, *a.URL, nil)
	if err != nil {
		return fantasy.FilePart{}, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return fantasy.FilePart{}, fmt.Errorf("fetch attachment: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 400 {
		return fantasy.FilePart{}, fmt.Errorf("fetch attachment: status %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxMediaBytes+1))
	if err != nil {
		return fantasy.FilePart{}, err
	}
	if len(data) > maxMediaBytes {
		return fantasy.FilePart{}, fmt.Errorf("attachment larger than %d MB", maxMediaBytes>>20)
	}
	return fantasy.FilePart{
		Filename:  path.Base(resp.Request.URL.Path),
		Data:      data,
		MediaType: mediaType(a, resp.Header.Get("Content-Type")),
	}, nil
}

// mediaType resolves a MIME type from the response header, then the URL
// extension, then the attachment type's default.
func mediaType(a models.Attachment, header string) string {
	if mt, _, err := mime.ParseMediaType(header); err == nil && mt != "" && mt != "application/octet-stream" {
		return mt
	}
	if a.URL != nil {
		if mt := mime.TypeByExtension(path.Ext(strings.SplitN(*a.URL, "?", 2)[0])); mt != "" {
			mt, _, _ = strings.Cut(mt, ";")
			return mt
		}
	}
	return mediaDefaults[a.Type]
}

// withoutFiles returns m with file parts replaced by nothing; stored
// history never carries binary media.
func withoutFiles(m fantasy.Message) fantasy.Message {
	hasFile := false
	for _, p := range m.Content {
		if _, ok := p.(fantasy.FilePart); ok {
			hasFile = true
			break
		}
	}
	if !hasFile {
		return m
	}
	out := m
	out.Content = nil
	for _, p := range m.Content {
		if _, ok := p.(fantasy.FilePart); !ok {
			out.Content = append(out.Content, p)
		}
	}
	if len(out.Content) == 0 {
		out.Content = []fantasy.MessagePart{fantasy.TextPart{Text: "[media]"}}
	}
	return out
}
