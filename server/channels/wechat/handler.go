package wechat

import (
	"cmp"
	"context"
	"fmt"
	"strings"
	"time"

	"go.uber.org/zap"

	"github.com/crestalnetwork/intentkit/server/channels"
	"github.com/crestalnetwork/intentkit/server/lead"
	"github.com/crestalnetwork/intentkit/server/models"
)

// dispatch queues a user's message behind their earlier ones. A message
// redelivered to the next poller (after a crash) is dropped when iLink
// identifies it.
func (s *Service) dispatch(ctx context.Context, e *entry, m message) {
	if m.FromUserID == "" || m.MessageType == messageTypeBot {
		return
	}
	var claim string
	if m.MessageID != 0 {
		claim = fmt.Sprintf("wechat:message:%s:%d", e.team, m.MessageID)
	}
	channels.Enqueue(ctx, s.cache, &s.queue, claim, time.Hour, e.team+":"+m.FromUserID, func() { s.handle(context.Background(), e, &m) })
}

// handle runs the team lead on a message; /default makes the chat the
// team's push target instead.
func (s *Service) handle(ctx context.Context, e *entry, m *message) {
	out := &sender{s: s, e: e, to: m.FromUserID, context: m.ContextToken}
	text, atts, media := s.content(ctx, e.team, m)
	if text == "" {
		s.remember(ctx, e, m)
		if media > 0 {
			_ = out.SendText(ctx, "Sorry, I could not read that.")
		}
		return
	}
	in := lead.ChannelInput{TeamID: e.team, ChannelType: models.ChannelWechat, ChannelUserID: m.FromUserID,
		ChatID: m.FromUserID, Message: text, Attachments: atts}
	isPush := len(atts) == 0 && text == channels.PushCommand
	if isPush && channels.SetPushTarget(ctx, s.env.DB, s.log, in, out) == nil {
		e.setTarget(m.FromUserID)
	}
	s.remember(ctx, e, m)
	if !isPush {
		channels.RunLead(ctx, s.eng, s.lead, s.log, in, out)
	}
}

// remember saves what proactive messages to the push target need when it
// writes: its context token (a token belongs to one user's conversation)
// and the start of its reply window.
func (s *Service) remember(ctx context.Context, e *entry, m *message) {
	if e.getTarget() != m.FromUserID {
		return
	}
	patch := map[string]any{sessionKey: session{User: m.FromUserID, LastUserMessageAt: time.Now().UnixMilli()}}
	if m.ContextToken != "" {
		patch["context_token"] = m.ContextToken
	}
	if err := models.MergeChannelData(ctx, s.env.DB, e.team, models.ChannelWechat, nil, patch); err != nil {
		s.log.Warn("save WeChat channel data", zap.String("team", e.team), zap.Error(err))
	}
}

// content is the message's text and its media as stored attachments, with
// the number of media items (stored or not).
func (s *Service) content(ctx context.Context, team string, m *message) (string, []models.Attachment, int) {
	var text string
	var atts []models.Attachment
	media := 0
	for _, it := range m.ItemList {
		var f channels.Inbound
		var err error
		switch {
		case it.Type == itemText && it.TextItem != nil:
			text = it.TextItem.Text
			continue
		case it.Type == itemImage && it.ImageItem != nil:
			f, err = s.image(ctx, it.ImageItem)
		case it.Type == itemVoice && it.VoiceItem != nil:
			f, err = s.voice(ctx, team, it.VoiceItem)
		case it.Type == itemVideo && it.VideoItem != nil:
			f, err = s.video(ctx, it.VideoItem)
		case it.Type == itemFile && it.FileItem != nil:
			f, err = s.file(ctx, it.FileItem)
		default:
			continue
		}
		media++
		var a models.Attachment
		if err == nil {
			a, err = channels.StoreInbound(ctx, s.env.Storage, models.ChannelWechat, team, f)
		}
		if err != nil {
			s.log.Warn("WeChat inbound media dropped", zap.String("team", team), zap.Int("item", it.Type), zap.Error(err))
			continue
		}
		atts = append(atts, a)
	}
	return strings.TrimSpace(channels.Describe(strings.TrimSpace(text), atts)), atts, media
}

func (s *Service) image(ctx context.Context, it *imageItem) (channels.Inbound, error) {
	data, mt, err := s.fetchMedia(ctx, it.mediaItem, true)
	if err != nil {
		return channels.Inbound{}, err
	}
	ext := channels.Extension(mt)
	if ext == "" {
		// Vision models read the common formats only (not HEIC, say).
		return channels.Inbound{}, fmt.Errorf("unsupported image type %s", mt)
	}
	return channels.Inbound{Type: models.AttachmentImage, Data: data, MIME: mt, Ext: ext, Note: channels.ImageNote}, nil
}

// voice transcodes SILK to MP3 for the models; without the transcoders
// the SILK file goes as is.
func (s *Service) voice(ctx context.Context, team string, it *voiceItem) (channels.Inbound, error) {
	data, _, err := s.fetchMedia(ctx, it.mediaItem, false)
	if err != nil {
		return channels.Inbound{}, err
	}
	note := channels.VoiceNote(it.Duration)
	mp3, err := silkToMP3(ctx, data)
	if err != nil {
		s.log.Warn("WeChat voice not transcoded; forwarding SILK", zap.String("team", team), zap.Error(err))
		return channels.Inbound{Type: models.AttachmentFile, Data: data, MIME: "audio/silk", Ext: "silk", Note: note}, nil
	}
	return channels.Inbound{Type: models.AttachmentAudio, Data: mp3, MIME: "audio/mpeg", Ext: "mp3", Note: note}, nil
}

func (s *Service) video(ctx context.Context, it *videoItem) (channels.Inbound, error) {
	data, mt, err := s.fetchMedia(ctx, it.mediaItem, false)
	if err != nil {
		return channels.Inbound{}, err
	}
	ext := channels.Extension(mt)
	if ext == "" {
		ext, mt = "mp4", "video/mp4"
	}
	note := channels.VideoNote(it.Duration)
	return channels.Inbound{Type: models.AttachmentVideo, Data: data, MIME: mt, Ext: ext, Note: note}, nil
}

func (s *Service) file(ctx context.Context, it *fileItem) (channels.Inbound, error) {
	data, mt, err := s.fetchMedia(ctx, it.mediaItem, false)
	if err != nil {
		return channels.Inbound{}, err
	}
	// The name's extension survives tools that rewrite content types.
	ext := channels.NameExtension(it.FileName)
	if ext == "" {
		ext = channels.Extension(mt)
	}
	return channels.Inbound{Type: models.AttachmentFile, Data: data, MIME: mt, Ext: cmp.Or(ext, "bin"),
		Note: channels.FileNote(it.FileName)}, nil
}
