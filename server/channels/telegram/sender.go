package telegram

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"mime/multipart"
	"net/http"
	"time"

	"github.com/crestalnetwork/intentkit/server/channels"
	"github.com/crestalnetwork/intentkit/server/textutil"
)

// Bot API limits.
const (
	maxText         = 4096     // message text, in UTF-16 code units
	maxCaption      = 1024     // media caption
	maxCallbackData = 64       // inline button callback data, in bytes
	maxUpload       = 50 << 20 // bot file uploads
)

// sender implements channels.Sender for one Telegram chat.
type sender struct {
	b      *bot
	chatID int64
	// fetch downloads media for the upload fallback (SSRF-guarded).
	fetch *http.Client
}

var (
	_ channels.Sender = (*sender)(nil)
	_ channels.Typer  = (*sender)(nil)
)

func (s *sender) SendText(ctx context.Context, text string) error {
	for _, part := range channels.SplitText(text, maxText) {
		if err := s.b.sendMessage(ctx, s.chatID, part, sendOpts{}); err != nil {
			return err
		}
	}
	return nil
}

func (s *sender) Typing(ctx context.Context) error {
	return s.b.sendChatAction(ctx, s.chatID, "typing")
}

func (s *sender) SendImage(ctx context.Context, url, caption string) error {
	return s.sendMedia(ctx, "sendPhoto", "photo", url, "", sendOpts{caption: caption})
}

func (s *sender) SendVideo(ctx context.Context, url, caption string) error {
	return s.sendMedia(ctx, "sendVideo", "video", url, "", sendOpts{caption: caption})
}

func (s *sender) SendFile(ctx context.Context, url, name, caption string) error {
	return s.sendMedia(ctx, "sendDocument", "document", url, name, sendOpts{caption: caption})
}

// SendCard sends the card as a photo with a caption when it has an image
// (falling back to text), with its link as a button. HTML formatting with
// escaping, so model text cannot break the markup.
func (s *sender) SendCard(ctx context.Context, c channels.Card) error {
	o := sendOpts{parseMode: "HTML"}
	if c.LinkURL != "" {
		o.keyboard = &inlineKeyboard{InlineKeyboard: [][]inlineButton{{{Text: cmp.Or(c.Label, "View"), URL: c.LinkURL}}}}
	}
	text := func(desc string) string {
		t := "<b>" + html.EscapeString(c.Title) + "</b>"
		if desc != "" {
			t += "\n" + html.EscapeString(desc)
		}
		return t
	}
	if c.ImageURL != "" {
		o.caption = text(clip(c.Description, maxCaption-channels.UTF16Len(c.Title)-16))
		if s.sendMedia(ctx, "sendPhoto", "photo", c.ImageURL, "", o) == nil {
			return nil
		}
		o.caption = ""
	}
	return s.b.sendMessage(ctx, s.chatID, text(clip(c.Description, maxText-channels.UTF16Len(c.Title)-16)), o)
}

// SendChoice sends the question with one button per option; a click sends
// the option back as a message (cut to the callback data limit).
func (s *sender) SendChoice(ctx context.Context, question string, options []string) error {
	rows := make([][]inlineButton, 0, len(options))
	for _, opt := range options {
		data, _ := textutil.Cut(opt, maxCallbackData)
		rows = append(rows, []inlineButton{{Text: opt, CallbackData: data}})
	}
	return s.b.sendMessage(ctx, s.chatID, cmp.Or(question, "Choose an option:"),
		sendOpts{keyboard: &inlineKeyboard{InlineKeyboard: rows}})
}

// sendMedia lets Telegram fetch the URL. When Telegram cannot use it (a
// 400: unreachable host, unsupported content) the file is downloaded and
// uploaded instead; other errors (blocked bot, rate limit) would fail the
// upload the same way.
func (s *sender) sendMedia(ctx context.Context, method, field, url, name string, o sendOpts) error {
	o.caption = clip(o.caption, maxCaption)
	params := o.params(s.chatID)
	params[field] = url
	err := s.b.call(ctx, method, params, nil)
	var ae *apiError
	if err == nil || !errors.As(err, &ae) || ae.Code != http.StatusBadRequest {
		return err
	}
	if uerr := s.upload(ctx, method, field, url, cmp.Or(name, channels.FileName(url)), params); uerr != nil {
		return fmt.Errorf("%w (upload fallback: %v)", err, uerr)
	}
	return nil
}

// upload copies the file at url straight into a multipart upload, holding
// one copy of it.
func (s *sender) upload(ctx context.Context, method, field, url, name string, params map[string]any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	resp, err := s.fetch.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("download: HTTP %d", resp.StatusCode)
	}
	if resp.ContentLength > maxUpload {
		return errTooLarge
	}
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	for k, v := range params {
		if k == field {
			continue
		}
		str, ok := v.(string)
		if !ok {
			b, err := json.Marshal(v)
			if err != nil {
				return err
			}
			str = string(b)
		}
		if err := w.WriteField(k, str); err != nil {
			return err
		}
	}
	fw, err := w.CreateFormFile(field, name)
	if err != nil {
		return err
	}
	n, err := io.Copy(fw, io.LimitReader(resp.Body, maxUpload+1))
	if err != nil {
		return err
	}
	if n > maxUpload {
		return errTooLarge
	}
	if err := w.Close(); err != nil {
		return err
	}
	return s.b.do(ctx, method, w.FormDataContentType(), &buf, nil, 2*time.Minute)
}

var errTooLarge = errors.New("file exceeds the 50 MB bot upload limit")

// clip cuts s to at most n UTF-16 code units, marking the cut. UTF-8
// bytes bound UTF-16 units, so a byte cut is enough.
func clip(s string, n int) string {
	if channels.UTF16Len(s) <= n {
		return s
	}
	c, _ := textutil.Cut(s, max(n-3, 0))
	return c + "..."
}
