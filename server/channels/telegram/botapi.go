package telegram

import (
	"bytes"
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
)

// apiBase is the Bot API endpoint (tests point bots elsewhere).
const apiBase = "https://api.telegram.org"

// bot is a minimal Bot API client for one token, covering the methods the
// channel uses. Request URLs carry the token, so errors never quote them.
type bot struct {
	token string
	base  string
	http  *http.Client
}

// botID is the bot's user id, the token's public prefix. It keys the bot's
// webhook URL.
func botID(token string) string {
	id, _, ok := strings.Cut(token, ":")
	if !ok {
		return ""
	}
	if _, err := strconv.ParseInt(id, 10, 64); err != nil {
		return ""
	}
	return id
}

// apiError is a Bot API rejection.
type apiError struct {
	Method      string
	Code        int
	Description string
	RetryAfter  int
}

func (e *apiError) Error() string {
	return fmt.Sprintf("telegram %s: %d %s", e.Method, e.Code, e.Description)
}

const callTimeout = 30 * time.Second

// call posts JSON params and decodes the result into out (when not nil).
func (b *bot) call(ctx context.Context, method string, params, out any) error {
	return b.callWithin(ctx, method, params, out, callTimeout)
}

// maxRetryAfter is the longest flood-control wait (seconds) a call sits
// out before retrying; longer ones fail the call.
const maxRetryAfter = 10

func (b *bot) callWithin(ctx context.Context, method string, params, out any, timeout time.Duration) error {
	body, err := json.Marshal(params)
	if err != nil {
		return err
	}
	for attempt := 0; ; attempt++ {
		err = b.do(ctx, method, "application/json", bytes.NewReader(body), out, timeout)
		var ae *apiError
		if attempt == 2 || !errors.As(err, &ae) || ae.Code != http.StatusTooManyRequests ||
			ae.RetryAfter <= 0 || ae.RetryAfter > maxRetryAfter {
			return err
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(time.Duration(ae.RetryAfter) * time.Second):
		}
	}
}

func (b *bot) do(ctx context.Context, method, contentType string, body io.Reader, out any, timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, b.base+"/bot"+b.token+"/"+method, body)
	if err != nil {
		return fmt.Errorf("telegram %s: build request", method)
	}
	req.Header.Set("Content-Type", contentType)
	resp, err := b.http.Do(req)
	if err != nil {
		// *url.Error quotes the URL (and so the token): keep only its cause.
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return fmt.Errorf("telegram %s: %w", method, err)
	}
	defer func() { _ = resp.Body.Close() }()
	var discard json.RawMessage
	if out == nil {
		out = &discard
	}
	r := struct {
		OK          bool   `json:"ok"`
		Result      any    `json:"result"`
		ErrorCode   int    `json:"error_code"`
		Description string `json:"description"`
		Parameters  struct {
			RetryAfter int `json:"retry_after"`
		} `json:"parameters"`
	}{Result: out}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&r); err != nil {
		return fmt.Errorf("telegram %s: HTTP %d", method, resp.StatusCode)
	}
	if !r.OK {
		return &apiError{Method: method, Code: r.ErrorCode, Description: r.Description, RetryAfter: r.Parameters.RetryAfter}
	}
	return nil
}

// Bot API types (only the fields the channel reads).

type user struct {
	ID        int64  `json:"id"`
	IsBot     bool   `json:"is_bot"`
	FirstName string `json:"first_name"`
	LastName  string `json:"last_name"`
	Username  string `json:"username"`
}

func (u *user) fullName() string {
	return strings.TrimSpace(u.FirstName + " " + u.LastName)
}

type chat struct {
	ID        int64  `json:"id"`
	Title     string `json:"title"`
	FirstName string `json:"first_name"`
	LastName  string `json:"last_name"`
}

// name is the chat's display name: a group's title or a person's name.
func (c *chat) name() string {
	if c.Title != "" {
		return c.Title
	}
	return strings.TrimSpace(c.FirstName + " " + c.LastName)
}

type message struct {
	From *user  `json:"from"`
	Chat chat   `json:"chat"`
	Text string `json:"text"`
}

type callbackQuery struct {
	ID      string   `json:"id"`
	From    user     `json:"from"`
	Message *message `json:"message"`
	Data    string   `json:"data"`
}

type update struct {
	UpdateID      int64          `json:"update_id"`
	Message       *message       `json:"message"`
	CallbackQuery *callbackQuery `json:"callback_query"`
}

type webhookInfo struct {
	URL                string `json:"url"`
	PendingUpdateCount int    `json:"pending_update_count"`
	LastErrorDate      int64  `json:"last_error_date"`
	LastErrorMessage   string `json:"last_error_message"`
}

type inlineButton struct {
	Text         string `json:"text"`
	URL          string `json:"url,omitempty"`
	CallbackData string `json:"callback_data,omitempty"`
}

type inlineKeyboard struct {
	InlineKeyboard [][]inlineButton `json:"inline_keyboard"`
}

// sendOpts are a message's optional fields.
type sendOpts struct {
	caption   string
	parseMode string
	keyboard  *inlineKeyboard
}

// params returns the method parameters for chatID with the options set.
func (o sendOpts) params(chatID int64) map[string]any {
	p := map[string]any{"chat_id": chatID}
	if o.caption != "" {
		p["caption"] = o.caption
	}
	if o.parseMode != "" {
		p["parse_mode"] = o.parseMode
	}
	if o.keyboard != nil {
		p["reply_markup"] = o.keyboard
	}
	return p
}

// Methods.

func (b *bot) getMe(ctx context.Context) (*user, error) {
	var u user
	return &u, b.call(ctx, "getMe", struct{}{}, &u)
}

// allowedUpdates are the update kinds the channel handles.
var allowedUpdates = []string{"message", "callback_query"}

func (b *bot) setWebhook(ctx context.Context, hookURL, secret string) error {
	return b.call(ctx, "setWebhook", map[string]any{
		"url": hookURL, "secret_token": secret, "allowed_updates": allowedUpdates,
	}, nil)
}

func (b *bot) deleteWebhook(ctx context.Context) error {
	return b.call(ctx, "deleteWebhook", map[string]any{"drop_pending_updates": false}, nil)
}

func (b *bot) getWebhookInfo(ctx context.Context) (*webhookInfo, error) {
	var w webhookInfo
	return &w, b.call(ctx, "getWebhookInfo", struct{}{}, &w)
}

// getUpdates long-polls for updates after offset for up to wait.
func (b *bot) getUpdates(ctx context.Context, offset int64, wait time.Duration) ([]update, error) {
	var out []update
	err := b.callWithin(ctx, "getUpdates", map[string]any{
		"offset": offset, "timeout": int(wait.Seconds()), "allowed_updates": allowedUpdates,
	}, &out, wait+15*time.Second)
	return out, err
}

func (b *bot) sendMessage(ctx context.Context, chatID int64, text string, o sendOpts) error {
	p := o.params(chatID)
	p["text"] = text
	return b.call(ctx, "sendMessage", p, nil)
}

func (b *bot) sendChatAction(ctx context.Context, chatID int64, action string) error {
	return b.call(ctx, "sendChatAction", map[string]any{"chat_id": chatID, "action": action}, nil)
}

func (b *bot) answerCallbackQuery(ctx context.Context, id string) error {
	return b.call(ctx, "answerCallbackQuery", map[string]any{"callback_query_id": id}, nil)
}
