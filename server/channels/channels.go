// Package channels holds what the IM channel adapters share: rendering a
// run's frames as chat messages, and leases that let one instance own a
// poller when several run.
package channels

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"go.uber.org/zap"

	"github.com/crestalnetwork/intentkit/server/engine"
	"github.com/crestalnetwork/intentkit/server/models"
)

// Service is a channel adapter: it runs until ctx ends and serves its
// platform's webhooks (by route).
type Service interface {
	Run(ctx context.Context)
	Webhooks() map[string]http.HandlerFunc
}

// Sender delivers rendered output to one chat.
type Sender interface {
	SendText(ctx context.Context, text string) error
	SendImage(ctx context.Context, url, caption string) error
	SendVideo(ctx context.Context, url, caption string) error
	SendFile(ctx context.Context, url, name, caption string) error
	SendCard(ctx context.Context, card Card) error
	SendChoice(ctx context.Context, question string, options []string) error
}

// Typer is a Sender that can show a typing indicator, which lasts a few
// seconds unless repeated.
type Typer interface {
	Typing(ctx context.Context) error
}

// Card is a rich card attachment.
type Card struct {
	Title       string `json:"title"`
	Description string `json:"description"`
	ImageURL    string `json:"image_url"`
	Label       string `json:"label"`
	// LinkURL is the attachment's url, the card's action target.
	LinkURL string `json:"-"`
}

// typingEvery repeats the typing indicator before it fades.
const typingEvery = 4 * time.Second

// Deliver renders a run's frames as they arrive and returns when the run
// ends. A Typer shows the typing indicator meanwhile, until it fails (the
// user blocked the bot, say).
func Deliver(ctx context.Context, run *engine.Run, s Sender, log *zap.Logger) {
	frames := run.Frames()
	var tick <-chan time.Time
	typer, _ := s.(Typer)
	if typer != nil && typer.Typing(ctx) == nil {
		t := time.NewTicker(typingEvery)
		defer t.Stop()
		tick = t.C
	}
	for {
		select {
		case f, ok := <-frames:
			if !ok {
				return
			}
			Dispatch(ctx, &f, s, log)
		case <-tick:
			if typer.Typing(ctx) != nil {
				tick = nil
			}
		}
	}
}

// Dispatch renders one frame. Thinking is never shown; tool calls show as
// status lines from the pending frame, and their result messages only
// contribute attachments (IM channels never show parameters or results).
func Dispatch(ctx context.Context, msg *models.ChatMessage, s Sender, log *zap.Logger) {
	send := func(what string, err error) {
		if err != nil {
			log.Warn("channel send failed", zap.String("what", what), zap.Error(err))
		}
	}
	switch msg.AuthorType {
	case models.AuthorTool:
		if msg.Pending {
			if lines := toolStatus(msg.ToolCalls.Data); lines != "" {
				send("tool status", s.SendText(ctx, lines))
			}
			return
		}
		for i := range msg.Attachments.Data {
			dispatchAttachment(ctx, &msg.Attachments.Data[i], s, send)
		}
	case models.AuthorSystem:
		if msg.Message == "" {
			return
		}
		prefix := "ℹ️ "
		if msg.ErrorType != nil && *msg.ErrorType != "" {
			prefix = "❌ "
		}
		send("system message", s.SendText(ctx, prefix+msg.Message))
	case models.AuthorAgent:
		if msg.Message != "" {
			send("agent text", s.SendText(ctx, msg.Message))
		}
		for i := range msg.Attachments.Data {
			dispatchAttachment(ctx, &msg.Attachments.Data[i], s, send)
		}
	}
}

// toolStatus is one line per tool call, preferring the agent-written status
// over the tool name; write_todos renders its checklist instead.
func toolStatus(calls []models.ToolCall) string {
	lines := make([]string, 0, len(calls))
	for i := range calls {
		tc := &calls[i]
		if tc.Name == "write_todos" {
			if text := todoStatus(tc.Parameters); text != "" {
				lines = append(lines, text)
				continue
			}
		}
		if status := strings.TrimSpace(tc.DisplayMessage); status != "" {
			lines = append(lines, "🔧 "+status)
		} else {
			lines = append(lines, "🔧 Running "+tc.Name+"...")
		}
	}
	return strings.Join(lines, "\n")
}

// todoStatus renders a write_todos call: a fresh plan (nothing completed
// yet) as a full checklist, later updates as a one-line progress note, so
// an evolving list costs no more messages than a status line. Only symbols
// plus the model's item text, so it is language neutral. Empty when the
// parameters have another shape.
func todoStatus(params map[string]any) string {
	var in struct {
		Todos []models.TodoItem `json:"todos"`
	}
	if !convert(params, &in) || len(in.Todos) == 0 {
		return ""
	}
	completed, current := 0, ""
	for _, t := range in.Todos {
		if t.Content == "" || t.Status == "" {
			return ""
		}
		switch t.Status {
		case "completed":
			completed++
		case "in_progress":
			if current == "" {
				current = t.Content
			}
		}
	}
	if completed == 0 {
		lines := []string{fmt.Sprintf("📋 0/%d", len(in.Todos))}
		for _, t := range in.Todos {
			marker := "⬜"
			if t.Status == "in_progress" {
				marker = "🔄"
			}
			lines = append(lines, marker+" "+t.Content)
		}
		return strings.Join(lines, "\n")
	}
	if current != "" {
		return fmt.Sprintf("📋 %d/%d · 🔄 %s", completed, len(in.Todos), current)
	}
	return fmt.Sprintf("📋 %d/%d", completed, len(in.Todos))
}

func dispatchAttachment(ctx context.Context, att *models.Attachment, s Sender, send func(string, error)) {
	url, caption := deref(att.URL), deref(att.LeadText)
	switch att.Type {
	case models.AttachmentImage:
		if url != "" {
			send("image", s.SendImage(ctx, url, caption))
		}
	case models.AttachmentVideo:
		if url != "" {
			send("video", s.SendVideo(ctx, url, caption))
		}
	case models.AttachmentFile:
		if url != "" {
			var meta struct {
				Name string `json:"name"`
			}
			convert(att.JSON, &meta)
			send("file", s.SendFile(ctx, url, meta.Name, caption))
		}
	case models.AttachmentCard:
		var card Card
		if !convert(att.JSON, &card) {
			return
		}
		card.LinkURL = url
		send("card", s.SendCard(ctx, card))
	case models.AttachmentChoice:
		if options := choiceOptions(att); len(options) > 0 {
			send("choice", s.SendChoice(ctx, caption, options))
		}
	}
}

// choiceOptions returns a choice attachment's options as "title: content"
// labels, in order.
func choiceOptions(att *models.Attachment) []string {
	type option struct {
		Title   string `json:"title"`
		Content string `json:"content"`
	}
	var opts map[string]option
	if !convert(att.JSON, &opts) {
		return nil
	}
	var out []string
	for _, k := range []string{"a", "b", "c"} {
		if o := opts[k]; o.Title != "" {
			label := o.Title
			if o.Content != "" {
				label += ": " + o.Content
			}
			out = append(out, label)
		}
	}
	return out
}

// convert decodes a loosely typed JSON value (a map built in process or
// decoded from the database) into out; false when it does not fit.
func convert(in, out any) bool {
	if in == nil {
		return false
	}
	b, err := json.Marshal(in)
	return err == nil && json.Unmarshal(b, out) == nil
}

func deref(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

// ChoiceText renders a choice as a numbered list, for channels without
// buttons (or when buttons fail): the user answers with the option.
func ChoiceText(question string, options []string) string {
	var b strings.Builder
	if question != "" {
		b.WriteString("❓ " + question)
	}
	for i, opt := range options {
		if b.Len() > 0 {
			b.WriteByte('\n')
		}
		fmt.Fprintf(&b, "%d. %s", i+1, opt)
	}
	return b.String()
}

// CardText renders a card as text lines (title, description, link); extra
// lines go before the link.
func CardText(c Card, extra ...string) string {
	var parts []string
	if c.Title != "" {
		parts = append(parts, "📋 "+c.Title)
	}
	if c.Description != "" {
		parts = append(parts, c.Description)
	}
	parts = append(parts, extra...)
	if c.LinkURL != "" {
		link := c.LinkURL
		if c.Label != "" {
			link = c.Label + ": " + link
		}
		parts = append(parts, "🔗 "+link)
	}
	return strings.Join(parts, "\n")
}
