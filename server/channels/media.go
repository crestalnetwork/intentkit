package channels

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"

	"github.com/crestalnetwork/intentkit/server/models"
	"github.com/crestalnetwork/intentkit/server/tool"
)

// MaxMedia caps a media file a channel moves either way.
const MaxMedia = 50 << 20

// MediaTimeout bounds one media download or upload.
const MediaTimeout = 2 * time.Minute

// Open starts downloading url through client (Env.Guarded for URLs from
// model output or users), refusing a declared size over MaxMedia. The
// caller bounds ctx, closes the body and reads it with ReadMedia.
func Open(ctx context.Context, client *http.Client, url string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	return OpenRequest(client, req)
}

// OpenRequest is Open for a prepared request (one with credentials).
func OpenRequest(client *http.Client, req *http.Request) (*http.Response, error) {
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("download: %w", tool.RedactURL(err))
	}
	if resp.StatusCode != http.StatusOK {
		_ = resp.Body.Close()
		return nil, fmt.Errorf("download: HTTP %d", resp.StatusCode)
	}
	if resp.ContentLength > MaxMedia {
		_ = resp.Body.Close()
		return nil, errTooLarge
	}
	return resp, nil
}

var errTooLarge = fmt.Errorf("file larger than %d MB", MaxMedia>>20)

// ReadMedia reads a media body of at most MaxMedia.
func ReadMedia(r io.Reader, size int64) ([]byte, error) {
	return ReadLimited(r, size, MaxMedia)
}

// ReadLimited reads a body of at most limit bytes (an error past it) into
// a buffer sized from the declared length, so a large body is not regrown
// and copied.
func ReadLimited(r io.Reader, size, limit int64) ([]byte, error) {
	buf := bytes.NewBuffer(make([]byte, 0, min(max(size, 0), limit)+bytes.MinRead))
	n, err := buf.ReadFrom(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, tool.RedactURL(err)
	}
	if n > limit {
		return nil, fmt.Errorf("body larger than %d MB", limit>>20)
	}
	return buf.Bytes(), nil
}

// Stream is a download being read: Head is its first bytes (for type
// sniffing), still to be read; Size is the declared length, -1 when
// unknown.
type Stream struct {
	*bufio.Reader
	Head []byte
	Size int64
}

// WithFile streams the file at url (at most MaxMedia, within
// MediaTimeout) into use: an upload then holds the only copy of it.
func WithFile(ctx context.Context, client *http.Client, url string, use func(*Stream) error) error {
	ctx, cancel := context.WithTimeout(ctx, MediaTimeout)
	defer cancel()
	resp, err := Open(ctx, client, url)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	// An undeclared length is capped while it streams.
	r := bufio.NewReaderSize(&capped{r: resp.Body, left: MaxMedia}, 512)
	head, _ := r.Peek(512) // shorter for a small file
	return use(&Stream{Reader: r, Head: head, Size: resp.ContentLength})
}

// capped fails a read past left bytes, where io.LimitReader would cut the
// file short silently.
type capped struct {
	r    io.Reader
	left int64
}

func (c *capped) Read(p []byte) (int, error) {
	if int64(len(p)) > c.left+1 {
		p = p[:c.left+1]
	}
	n, err := c.r.Read(p)
	if c.left -= int64(n); c.left < 0 {
		return n, errTooLarge
	}
	return n, err
}

// Download fetches the file at url through client, at most MaxMedia.
func Download(ctx context.Context, client *http.Client, url string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, MediaTimeout)
	defer cancel()
	resp, err := Open(ctx, client, url)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	return ReadMedia(resp.Body, resp.ContentLength)
}

// FileNote tells the lead a user sent a file.
func FileNote(name string) string {
	if name == "" {
		return "User sent a file."
	}
	return "User sent a file: " + name
}

// VoiceNote tells the lead a user sent a voice message (of seconds, when
// known).
func VoiceNote(seconds int) string {
	if seconds <= 0 {
		return "User sent a voice message."
	}
	return fmt.Sprintf("User sent a voice message (%d seconds).", seconds)
}

// VideoNote tells the lead a user sent a video (of seconds, when known).
func VideoNote(seconds int) string {
	if seconds <= 0 {
		return "User sent a video."
	}
	return fmt.Sprintf("User sent a video (%d seconds).", seconds)
}

// ImageNote tells the lead a user sent an image.
const ImageNote = "User sent an image."

// Inbound is a file a user sent.
type Inbound struct {
	// Type is the attachment type (models.Attachment*).
	Type string
	Data []byte
	MIME string
	Ext  string
	// Note tells the lead what the user sent ("User sent an image.").
	Note string
}

// StoreInbound puts a file a user sent on the object store, under
// "<channel>/<team>/<type>/", as an attachment the lead reads.
func StoreInbound(ctx context.Context, store tool.Storage, channel, team string, f Inbound) (models.Attachment, error) {
	if store == nil {
		return models.Attachment{}, errors.New("no object storage configured")
	}
	key := fmt.Sprintf("%s/%s/%s/%d_%s.%s", channel, team, f.Type, time.Now().UnixMilli(), models.NewID(), f.Ext)
	u, err := store.Put(ctx, key, f.Data, f.MIME)
	if err != nil {
		return models.Attachment{}, err
	}
	return models.Attachment{Type: f.Type, LeadText: &f.Note, URL: &u}, nil
}

// Describe is the text the lead reads for a message with attachments: the
// model only sees media as URLs, so their notes stand in for a missing
// text, and voice notes (which may carry the length) are always added.
func Describe(text string, atts []models.Attachment) string {
	var notes []string
	for _, a := range atts {
		if a.LeadText != nil && (text == "" || a.Type == models.AttachmentAudio) {
			notes = append(notes, *a.LeadText)
		}
	}
	if len(notes) == 0 {
		return text
	}
	if text == "" {
		return strings.Join(notes, " ")
	}
	return text + "\n\n" + strings.Join(notes, " ")
}

var extensions = map[string]string{
	"image/jpeg": "jpg", "image/png": "png", "image/gif": "gif", "image/webp": "webp",
	"video/mp4": "mp4", "video/quicktime": "mov", "video/webm": "webm",
	"audio/mpeg": "mp3", "audio/mp4": "m4a", "audio/amr": "amr", "audio/wav": "wav", "audio/x-wav": "wav",
	"audio/ogg": "ogg", "application/pdf": "pdf", "application/zip": "zip", "text/plain": "txt",
}

// Extension is the file extension of a MIME type, "" when unknown (an
// image type models do not read, say).
func Extension(mimeType string) string {
	mt, _, _ := strings.Cut(mimeType, ";")
	return extensions[strings.TrimSpace(mt)]
}

// NameExtension is a file name's lower-case extension without the dot.
func NameExtension(name string) string {
	return strings.ToLower(strings.TrimPrefix(path.Ext(name), "."))
}

// FileName is the URL path's last segment.
func FileName(rawURL string) string {
	if u, err := url.Parse(rawURL); err == nil {
		if name := path.Base(u.Path); name != "." && name != "/" {
			return name
		}
	}
	return "file"
}

// WithExtension adds the extension of data's sniffed type to a name
// without one.
func WithExtension(name string, data []byte) string {
	if path.Ext(name) != "" {
		return name
	}
	if ext := Extension(http.DetectContentType(data)); ext != "" {
		return name + "." + ext
	}
	return name
}
