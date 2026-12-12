package slack

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/crestalnetwork/intentkit/server/channels"
	"github.com/crestalnetwork/intentkit/server/tool"
)

// webAPI is Slack's Web API.
const webAPI = "https://slack.com/api/"

// client calls the Web API with one workspace's bot token.
type client struct {
	token string
	base  string
	http  *http.Client
	// files is the host of users' files (and its subdomains).
	files string
}

// apiError is a call Slack refused (ok false).
type apiError struct {
	Method string
	Code   string
}

func (e *apiError) Error() string { return "slack " + e.Method + ": " + e.Code }

const callTimeout = 30 * time.Second

// call posts a JSON (or, with form set, form-encoded) call and decodes the
// reply into out. A rate limit within ten seconds is waited out once.
func (c *client) call(ctx context.Context, method string, body any, form url.Values, out any) error {
	var payload []byte
	contentType := "application/json; charset=utf-8"
	if form != nil {
		payload, contentType = []byte(form.Encode()), "application/x-www-form-urlencoded"
	} else {
		var err error
		if payload, err = json.Marshal(body); err != nil {
			return err
		}
	}
	for attempt := 0; ; attempt++ {
		wait, err := c.do(ctx, method, contentType, payload, out)
		if wait == 0 || wait > 10*time.Second || attempt == 1 {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(wait):
		}
	}
}

// do is one round trip; wait is the rate limit's Retry-After.
func (c *client) do(ctx context.Context, method, contentType string, payload []byte, out any) (time.Duration, error) {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+method, bytes.NewReader(payload))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", contentType)
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return 0, fmt.Errorf("slack %s: %w", method, tool.RedactURL(err))
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusTooManyRequests {
		s, _ := strconv.Atoi(resp.Header.Get("Retry-After"))
		return max(time.Duration(s)*time.Second, time.Second), &apiError{Method: method, Code: "ratelimited"}
	}
	data, err := channels.ReadLimited(resp.Body, resp.ContentLength, 4<<20)
	if err != nil {
		return 0, fmt.Errorf("slack %s: %w", method, err)
	}
	var head struct {
		OK    bool   `json:"ok"`
		Error string `json:"error"`
	}
	if err := json.Unmarshal(data, &head); err != nil {
		return 0, fmt.Errorf("slack %s: HTTP %d", method, resp.StatusCode)
	}
	if !head.OK {
		return 0, &apiError{Method: method, Code: cmp.Or(head.Error, fmt.Sprintf("HTTP %d without an error code", resp.StatusCode))}
	}
	if out != nil {
		return 0, json.Unmarshal(data, out)
	}
	return 0, nil
}

// post sends a message with blocks (and text, the notification and
// screen-reader fallback).
func (c *client) post(ctx context.Context, channel, text string, blocks []block) error {
	body := map[string]any{"channel": channel, "text": text}
	if len(blocks) > 0 {
		body["blocks"] = blocks
	}
	return c.call(ctx, "chat.postMessage", body, nil, nil)
}

// upload shares a file in the channel with the external upload flow (get
// a URL, send the bytes, complete), the comment posted with it. The file
// is streamed from r; size must be exact.
func (c *client) upload(ctx context.Context, channel, name, comment string, r io.Reader, size int64) error {
	var slot struct {
		UploadURL string `json:"upload_url"`
		FileID    string `json:"file_id"`
	}
	if err := c.call(ctx, "files.getUploadURLExternal", nil,
		url.Values{"filename": {name}, "length": {strconv.FormatInt(size, 10)}}, &slot); err != nil {
		return err
	}
	if err := c.send(ctx, slot.UploadURL, r, size); err != nil {
		return err
	}
	files, err := json.Marshal([]map[string]string{{"id": slot.FileID, "title": name}})
	if err != nil {
		return err
	}
	form := url.Values{"files": {string(files)}, "channel_id": {channel}}
	if comment != "" {
		form.Set("initial_comment", comment)
	}
	return c.call(ctx, "files.completeUploadExternal", nil, form, nil)
}

// send posts the file's bytes to its upload URL (bounded on its own: the
// file may be streaming from a download).
func (c *client) send(ctx context.Context, uploadURL string, r io.Reader, size int64) error {
	ctx, cancel := context.WithTimeout(ctx, channels.MediaTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, uploadURL, r)
	if err != nil {
		return err
	}
	req.ContentLength = size
	req.Header.Set("Content-Type", "application/octet-stream")
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("slack upload: %w", tool.RedactURL(err))
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("slack upload: HTTP %d", resp.StatusCode)
	}
	return nil
}

// download fetches a file a user shared (its private URL takes the bot
// token).
func (c *client) download(ctx context.Context, privateURL string, size int64) ([]byte, error) {
	if size > channels.MaxMedia {
		return nil, fmt.Errorf("file larger than %d MB", channels.MaxMedia>>20)
	}
	// The bot token goes along: only to Slack.
	u, err := url.Parse(privateURL)
	if err != nil || u.Scheme != "https" || (u.Hostname() != c.files && !strings.HasSuffix(u.Hostname(), "."+c.files)) {
		return nil, errors.New("slack file URL is not on " + c.files)
	}
	ctx, cancel := context.WithTimeout(ctx, channels.MediaTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, privateURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	resp, err := channels.OpenRequest(c.http, req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	// A login page instead of the file means the token lacks files:read.
	if strings.HasPrefix(resp.Header.Get("Content-Type"), "text/html") {
		return nil, errors.New("slack file: not authorized (files:read missing?)")
	}
	return channels.ReadMedia(resp.Body, max(resp.ContentLength, size))
}
