package slack

import (
	"cmp"
	"context"
	"encoding/json"
	"html"
	"net/http"
	"regexp"
	"strings"

	"go.uber.org/zap"

	"github.com/crestalnetwork/intentkit/server/channels"
	"github.com/crestalnetwork/intentkit/server/lead"
	"github.com/crestalnetwork/intentkit/server/models"
)

// message is a message or app_mention event.
type message struct {
	Type    string `json:"type"`
	Subtype string `json:"subtype"`
	User    string `json:"user"`
	BotID   string `json:"bot_id"`
	Text    string `json:"text"`
	Channel string `json:"channel"`
	TS      string `json:"ts"`
	Files   []file `json:"files"`
}

type file struct {
	Name               string `json:"name"`
	Mimetype           string `json:"mimetype"`
	Filetype           string `json:"filetype"`
	Size               int64  `json:"size"`
	URLPrivateDownload string `json:"url_private_download"`
}

// message queues a user's message for its workspace's team. A mention in
// a channel the bot reads arrives twice (message and app_mention), and
// Slack retries slow answers: one claim per message covers both.
func (s *Service) message(ctx context.Context, workspace string, raw json.RawMessage) bool {
	var m message
	if err := json.Unmarshal(raw, &m); err != nil {
		s.log.Warn("malformed Slack event", zap.Error(err))
		return true
	}
	if (m.Type != "message" && m.Type != "app_mention") || m.BotID != "" || m.User == "" || m.Channel == "" ||
		(m.Subtype != "" && m.Subtype != "file_share" && m.Subtype != "thread_broadcast") {
		return true // bots (ourselves included), edits, joins
	}
	// Channel ids are unique per workspace only (Slack Connect shares them).
	var claim string
	if m.TS != "" {
		claim = "slack:message:" + workspace + ":" + m.Channel + ":" + m.TS
	}
	return s.dispatch(ctx, claim, workspace, m.Channel, func(team *models.TeamChannel) {
		s.handle(context.Background(), team, &m)
	})
}

func (s *Service) handle(ctx context.Context, team *models.TeamChannel, m *message) {
	out := s.sender(team, m.Channel)
	text, atts := s.content(ctx, out.c, team.TeamID, m)
	if text == "" {
		if len(m.Files) > 0 {
			_ = out.c.post(ctx, m.Channel, "Sorry, I could not read that.", nil)
		}
		return
	}
	in := lead.ChannelInput{TeamID: team.TeamID, ChannelType: models.ChannelSlack, ChannelUserID: m.User,
		ChatID: m.Channel, Message: text, Attachments: atts}
	if len(atts) == 0 && text == channels.PushCommand {
		_ = channels.SetPushTarget(ctx, s.env.DB, s.log, in, out)
		return
	}
	channels.RunLead(ctx, s.eng, s.lead, s.log, in, out)
}

// content is the message's clean text and its files as stored
// attachments.
func (s *Service) content(ctx context.Context, c *client, team string, m *message) (string, []models.Attachment) {
	var atts []models.Attachment
	for i := range m.Files {
		a, err := s.inbound(ctx, c, team, &m.Files[i])
		if err != nil {
			s.log.Warn("Slack inbound file dropped", zap.String("team", team), zap.Error(err))
			continue
		}
		atts = append(atts, a)
	}
	return strings.TrimSpace(channels.Describe(clean(m.Text), atts)), atts
}

func (s *Service) inbound(ctx context.Context, c *client, team string, f *file) (models.Attachment, error) {
	data, err := c.download(ctx, f.URLPrivateDownload, f.Size)
	if err != nil {
		return models.Attachment{}, err
	}
	in := channels.Inbound{Data: data, MIME: cmp.Or(f.Mimetype, http.DetectContentType(data))}
	switch {
	case strings.HasPrefix(in.MIME, "image/"):
		in.Type, in.Note = models.AttachmentImage, channels.ImageNote
	case strings.HasPrefix(in.MIME, "video/"):
		in.Type, in.Note = models.AttachmentVideo, channels.VideoNote(0)
	case strings.HasPrefix(in.MIME, "audio/"):
		in.Type, in.Note = models.AttachmentAudio, channels.VoiceNote(0)
	default:
		in.Type, in.Note = models.AttachmentFile, channels.FileNote(f.Name)
	}
	in.Ext = cmp.Or(channels.NameExtension(f.Name), channels.Extension(in.MIME), f.Filetype, "bin")
	return channels.StoreInbound(ctx, s.env.Storage, models.ChannelSlack, team, in)
}

// Slack encodes links (<url|label>, <url>, mailto: too) and entities
// (<@U…> users, <#C…|name> channels, <!here>, <!subteam^S…|label>) in
// angle brackets, and escapes &, < and >.
var (
	labeledLink = regexp.MustCompile(`<([a-zA-Z][a-zA-Z0-9+.-]*:[^|>]+)\|([^>]+)>`)
	bareLink    = regexp.MustCompile(`<([a-zA-Z][a-zA-Z0-9+.-]*:[^|>]+)>`)
	userMention = regexp.MustCompile(` ?<@[^>]*>`)
	entity      = regexp.MustCompile(`<([#!])([^>|]*)(?:\|([^>]*))?>`)
)

// clean turns Slack markup into the text the user saw: links keep their
// label, user mentions (the bot's, mostly) go with the space before them,
// channels and groups keep their name. Other whitespace (code) is kept.
func clean(s string) string {
	s = labeledLink.ReplaceAllString(s, "$2")
	s = bareLink.ReplaceAllString(s, "$1")
	s = userMention.ReplaceAllString(s, "")
	s = entity.ReplaceAllStringFunc(s, func(tok string) string {
		m := entity.FindStringSubmatch(tok)
		switch prefix, id, label := m[1], m[2], m[3]; {
		case prefix == "#":
			return "#" + label
		case label != "":
			return label
		default:
			return "@" + id
		}
	})
	return strings.TrimSpace(html.UnescapeString(s))
}
