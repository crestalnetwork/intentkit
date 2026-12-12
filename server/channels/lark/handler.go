package lark

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"

	"go.uber.org/zap"

	"github.com/crestalnetwork/intentkit/server/channels"
	"github.com/crestalnetwork/intentkit/server/lead"
	"github.com/crestalnetwork/intentkit/server/models"
	"github.com/crestalnetwork/intentkit/server/textutil"
)

// messageEvent is an im.message.receive_v1 event.
type messageEvent struct {
	Sender struct {
		SenderID struct {
			OpenID string `json:"open_id"`
		} `json:"sender_id"`
		SenderType string `json:"sender_type"`
	} `json:"sender"`
	Message struct {
		MessageID   string `json:"message_id"`
		ChatID      string `json:"chat_id"`
		MessageType string `json:"message_type"`
		// Content is the type's JSON, as a string.
		Content string `json:"content"`
	} `json:"message"`
}

// message queues a user's message behind the chat's earlier ones; the team
// is resolved in the job, so Lark gets its answer at once.
func (s *Service) message(ctx context.Context, env *envelope) (any, bool) {
	var ev messageEvent
	if err := json.Unmarshal(env.Event, &ev); err != nil {
		s.log.Warn("malformed Lark message event", zap.Error(err))
		return struct{}{}, true
	}
	if ev.Sender.SenderType != "user" || ev.Sender.SenderID.OpenID == "" || ev.Message.ChatID == "" {
		return struct{}{}, true
	}
	tenant := env.Header.TenantKey
	return struct{}{}, s.dispatch(ctx, env, ev.Message.ChatID, func() {
		ctx := context.Background()
		if team := s.team(ctx, tenant); team != "" {
			s.handle(ctx, team, tenant, &ev)
		}
	})
}

func (s *Service) handle(ctx context.Context, team, tenant string, ev *messageEvent) {
	out := &sender{s: s, tenant: tenant, chatID: ev.Message.ChatID}
	text, atts, media := s.content(ctx, team, tenant, ev)
	if text == "" {
		if media > 0 {
			_ = out.plain(ctx, "Sorry, I could not read that.")
		}
		return
	}
	in := lead.ChannelInput{TeamID: team, ChannelType: models.ChannelLark, ChannelUserID: ev.Sender.SenderID.OpenID,
		ChatID: ev.Message.ChatID, Message: text, Attachments: atts}
	if len(atts) == 0 && text == channels.PushCommand {
		_ = channels.SetPushTarget(ctx, s.env.DB, s.log, in, out)
		return
	}
	channels.RunLead(ctx, s.eng, s.lead, s.log, in, out)
}

// mentions are the @_user_N (and @_all) placeholders Lark puts in group
// texts, with the space before them.
var mentions = regexp.MustCompile(` ?@_(user_\d+|all)`)

// content is the message's text and its media as stored attachments
// (downloaded with the tenant's token), with the number of media items.
func (s *Service) content(ctx context.Context, team, tenant string, ev *messageEvent) (string, []models.Attachment, int) {
	var c struct {
		Text     string `json:"text"`
		Title    string `json:"title"`
		ImageKey string `json:"image_key"`
		FileKey  string `json:"file_key"`
		FileName string `json:"file_name"`
		Duration int    `json:"duration"` // milliseconds
		Content  [][]struct {
			Tag      string `json:"tag"`
			Text     string `json:"text"`
			Href     string `json:"href"`
			ImageKey string `json:"image_key"`
		} `json:"content"`
	}
	if json.Unmarshal([]byte(ev.Message.Content), &c) != nil {
		return "", nil, 0
	}
	var atts []models.Attachment
	media := 0
	add := func(key string, f channels.Inbound) {
		if key == "" {
			return
		}
		media++
		a, err := s.inbound(ctx, team, tenant, ev.Message.MessageID, key, f)
		if err != nil {
			s.log.Warn("Lark inbound media dropped", zap.String("team", team), zap.String("type", f.Type), zap.Error(err))
			return
		}
		atts = append(atts, a)
	}
	var text string
	switch ev.Message.MessageType {
	case "text":
		text = mentions.ReplaceAllString(c.Text, "")
	case "post":
		// Rich text: the title and paragraphs, links with their target,
		// images as attachments.
		var b strings.Builder
		if c.Title != "" {
			b.WriteString(c.Title + "\n")
		}
		for _, line := range c.Content {
			for _, el := range line {
				switch el.Tag {
				case "text":
					b.WriteString(el.Text)
				case "a":
					b.WriteString(el.Text)
					if el.Href != "" {
						b.WriteString("(" + el.Href + ")")
					}
				case "img":
					add(el.ImageKey, channels.Inbound{Type: models.AttachmentImage, Note: channels.ImageNote})
				}
			}
			b.WriteByte('\n')
		}
		text = mentions.ReplaceAllString(b.String(), "")
	case "image":
		add(c.ImageKey, channels.Inbound{Type: models.AttachmentImage, Note: channels.ImageNote})
	case "file":
		add(c.FileKey, channels.Inbound{Type: models.AttachmentFile, Ext: channels.NameExtension(c.FileName),
			Note: channels.FileNote(c.FileName)})
	case "audio":
		add(c.FileKey, channels.Inbound{Type: models.AttachmentAudio, MIME: "audio/opus", Ext: "opus",
			Note: channels.VoiceNote((c.Duration + 500) / 1000)})
	case "media":
		add(c.FileKey, channels.Inbound{Type: models.AttachmentVideo, Ext: channels.NameExtension(c.FileName),
			Note: channels.VideoNote((c.Duration + 500) / 1000)})
	default:
		return "", nil, 0
	}
	return strings.TrimSpace(channels.Describe(strings.TrimSpace(text), atts)), atts, media
}

// inbound downloads a resource and stores it as an attachment; f carries
// what is known before the download (a type, a name's extension).
func (s *Service) inbound(ctx context.Context, team, tenant, messageID, key string, f channels.Inbound) (models.Attachment, error) {
	// Images download as images, everything else (voice, video) as files.
	kind := "file"
	if f.Type == models.AttachmentImage {
		kind = "image"
	}
	data, err := s.app.resource(ctx, tenant, messageID, key, kind)
	if err != nil {
		return models.Attachment{}, err
	}
	sniffed := http.DetectContentType(data)
	f.Data = data
	f.MIME = cmp.Or(f.MIME, sniffed)
	f.Ext = cmp.Or(f.Ext, channels.Extension(sniffed))
	switch {
	case f.Ext != "":
	case f.Type == models.AttachmentImage:
		// Vision models read the common formats only.
		return models.Attachment{}, fmt.Errorf("unsupported image type %s", sniffed)
	case f.Type == models.AttachmentVideo:
		f.Ext = "mp4"
	default:
		f.Ext = "bin"
	}
	return channels.StoreInbound(ctx, s.env.Storage, models.ChannelLark, team, f)
}

// cardEvent is a card.action.trigger event: a choice button click.
type cardEvent struct {
	Operator struct {
		OpenID string `json:"open_id"`
	} `json:"operator"`
	Action struct {
		Value map[string]any `json:"value"`
	} `json:"action"`
	Context struct {
		OpenChatID string `json:"open_chat_id"`
	} `json:"context"`
}

// cardAction runs the lead on the clicked option as the user's message and
// answers with a toast at once.
func (s *Service) cardAction(ctx context.Context, env *envelope) (any, bool) {
	var ev cardEvent
	if err := json.Unmarshal(env.Event, &ev); err != nil {
		s.log.Warn("malformed Lark card event", zap.Error(err))
		return struct{}{}, true
	}
	option, _ := ev.Action.Value[choiceKey].(string)
	chatID := ev.Context.OpenChatID
	if option == "" || chatID == "" {
		return struct{}{}, true
	}
	tenant := env.Header.TenantKey
	ok := s.dispatch(ctx, env, chatID, func() {
		ctx := context.Background()
		if team := s.team(ctx, tenant); team != "" {
			channels.RunLead(ctx, s.eng, s.lead, s.log, lead.ChannelInput{TeamID: team, ChannelType: models.ChannelLark,
				ChannelUserID: ev.Operator.OpenID, ChatID: chatID, Message: option}, &sender{s: s, tenant: tenant, chatID: chatID})
		}
	})
	// Toasts are short.
	return map[string]any{"toast": map[string]string{"type": "info", "content": "✅ " + textutil.Shorten(option, 24)}}, ok
}
