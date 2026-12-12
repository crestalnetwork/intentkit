// Package alert sends operational alerts to the operators' chat: Telegram
// when configured, else Slack, else only the log, the order of the Python
// service. Messages use Slack's attachment layout; Telegram receives them
// rendered as HTML.
package alert

import (
	"context"
	"errors"
	"fmt"
	"html"
	"net/http"
	"strings"
	"time"

	"go.uber.org/zap"

	"github.com/crestalnetwork/intentkit/server/config"
	"github.com/crestalnetwork/intentkit/server/tool"
)

// Attachment colors.
const (
	ColorGood    = "good"
	ColorWarning = "warning"
	ColorDanger  = "danger"
)

// ChannelMention notifies everyone in the Slack channel; it is dropped for
// Telegram.
const ChannelMention = "<!channel>"

// Field is a short key-value pair of an attachment.
type Field struct {
	Title string `json:"title"`
	Value string `json:"value"`
	Short bool   `json:"short"`
}

// Attachment is a Slack message attachment.
type Attachment struct {
	Color  string  `json:"color,omitempty"`
	Title  string  `json:"title,omitempty"`
	Text   string  `json:"text,omitempty"`
	Fields []Field `json:"fields,omitempty"`
}

const (
	slackPostURL = "https://slack.com/api/chat.postMessage"
	telegramAPI  = "https://api.telegram.org/bot"
	sendTimeout  = 10 * time.Second
	// telegramMaxRunes is Telegram's message length limit.
	telegramMaxRunes = 4096
)

// Sender delivers alerts. It is safe for concurrent use; a nil Sender
// drops alerts.
type Sender struct {
	cfg  config.Alert
	http *http.Client
	log  *zap.Logger
}

// New returns a sender over the shared HTTP client.
func New(cfg config.Alert, client *http.Client, log *zap.Logger) *Sender {
	return &Sender{cfg: cfg, http: client, log: log.Named("alert")}
}

// Send delivers message with its attachments. Without a configured service
// the alert is only logged.
func (s *Sender) Send(ctx context.Context, message string, attachments ...Attachment) error {
	if s == nil {
		return nil
	}
	switch {
	case s.telegram():
		return s.sendTelegram(ctx, message, attachments)
	case s.slack():
		return s.sendSlack(ctx, message, attachments)
	}
	s.log.Info("alert (no alert service configured)", zap.String("message", message), zap.Any("attachments", attachments))
	return nil
}

func (s *Sender) telegram() bool { return s.cfg.TelegramBotToken != "" && s.cfg.TelegramChatID != "" }
func (s *Sender) slack() bool    { return s.cfg.SlackToken != "" && s.cfg.SlackChannel != "" }

// configured reports whether alerts reach a chat rather than only the log.
func (s *Sender) configured() bool { return s != nil && (s.telegram() || s.slack()) }

// reply is the answer envelope of both APIs; they report most failures
// with ok=false.
type reply struct {
	OK          bool   `json:"ok"`
	Error       string `json:"error"`       // Slack
	Description string `json:"description"` // Telegram
}

func (r reply) err(api string) error {
	if r.OK {
		return nil
	}
	return fmt.Errorf("%s: %s%s", api, r.Error, r.Description)
}

func (s *Sender) sendSlack(ctx context.Context, message string, attachments []Attachment) error {
	var out reply
	err := tool.DoJSONWith(ctx, s.http, tool.Request{Method: http.MethodPost, URL: slackPostURL,
		Body:    map[string]any{"channel": s.cfg.SlackChannel, "text": message, "attachments": attachments},
		Headers: map[string]string{"Authorization": "Bearer " + s.cfg.SlackToken}, Timeout: sendTimeout}, &out)
	if err != nil {
		return fmt.Errorf("slack chat.postMessage: %w", err)
	}
	return out.err("slack chat.postMessage")
}

func (s *Sender) sendTelegram(ctx context.Context, message string, attachments []Attachment) error {
	body := map[string]any{"chat_id": s.cfg.TelegramChatID, "text": telegramText(message, attachments),
		"disable_web_page_preview": true}
	if len(attachments) > 0 {
		body["parse_mode"] = "HTML"
	}
	var out reply
	err := tool.DoJSONWith(ctx, s.http, tool.Request{Method: http.MethodPost,
		URL: telegramAPI + s.cfg.TelegramBotToken + "/sendMessage", Body: body, Timeout: sendTimeout}, &out)
	if err != nil {
		// The URL carries the bot token: report API rejections, never
		// transport errors (which quote the URL).
		if he, ok := errors.AsType[*tool.HTTPError](err); ok {
			return fmt.Errorf("telegram sendMessage: %w", he)
		}
		return errors.New("telegram sendMessage failed")
	}
	return out.err("telegram sendMessage")
}

// telegramText renders a Slack-style alert for Telegram: HTML when there
// are attachments, the plain message otherwise.
func telegramText(message string, attachments []Attachment) string {
	message = strings.TrimSpace(strings.ReplaceAll(message, ChannelMention, ""))
	if len(attachments) == 0 {
		return truncate(message)
	}
	lines := []string{"<b>" + html.EscapeString(message) + "</b>"}
	for _, a := range attachments {
		lines = append(lines, "")
		if a.Title != "" {
			lines = append(lines, colorMark(a.Color)+" <b>"+html.EscapeString(a.Title)+"</b>")
		}
		if a.Text != "" {
			lines = append(lines, html.EscapeString(a.Text))
		}
		for _, f := range a.Fields {
			lines = append(lines, "• <b>"+html.EscapeString(f.Title)+"</b>: "+html.EscapeString(f.Value))
		}
	}
	return truncate(strings.TrimSpace(strings.Join(lines, "\n")))
}

func colorMark(color string) string {
	switch color {
	case ColorGood:
		return "🟢"
	case ColorDanger:
		return "🔴"
	case ColorWarning:
		return "🟡"
	}
	return "⚪"
}

func truncate(s string) string {
	if r := []rune(s); len(r) > telegramMaxRunes {
		return string(r[:telegramMaxRunes])
	}
	return s
}
