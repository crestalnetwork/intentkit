package wechat

import (
	"cmp"
	"context"
	"strings"
	"time"

	"go.uber.org/zap"

	"github.com/crestalnetwork/intentkit/server/channels"
)

// sender implements channels.Sender for one WeChat user. Replies echo the
// context token of the user's message. iLink has text, image, voice, file
// and video items only: cards and choices are rendered as text, and media
// that cannot be sent goes as its URL.
type sender struct {
	s       *Service
	e       *entry
	to      string
	context string
	typedAt time.Time
}

var (
	_ channels.Sender = (*sender)(nil)
	_ channels.Typer  = (*sender)(nil)
)

func (s *sender) SendText(ctx context.Context, text string) error {
	return s.e.c.sendText(ctx, s.to, s.context, text)
}

// typingEvery spaces typing indicators (WeChat's lasts longer than the
// shared tick).
const typingEvery = 10 * time.Second

func (s *sender) Typing(ctx context.Context) error {
	if time.Since(s.typedAt) < typingEvery {
		return nil
	}
	ticket, err := s.e.ticket(ctx, s.to, s.context)
	if err != nil {
		return err
	}
	s.typedAt = time.Now()
	if err := s.e.c.sendTyping(ctx, s.to, ticket); err != nil {
		s.e.dropTicket(s.to) // it may have expired: fetch a new one next time
		return err
	}
	return nil
}

func (s *sender) SendImage(ctx context.Context, url, caption string) error {
	return s.sendMedia(ctx, url, "", caption, uploadImage)
}

func (s *sender) SendVideo(ctx context.Context, url, caption string) error {
	return s.sendMedia(ctx, url, "", caption, uploadVideo)
}

func (s *sender) SendFile(ctx context.Context, url, name, caption string) error {
	return s.sendMedia(ctx, url, name, caption, uploadFile)
}

// sendMedia sends the file at url, then the caption; when the file cannot
// be sent its URL goes as text.
func (s *sender) sendMedia(ctx context.Context, url, name, caption string, kind int) error {
	if err := s.trySendMedia(ctx, url, name, kind); err != nil {
		s.s.log.Warn("WeChat media send failed; sending its URL", zap.String("team", s.e.team), zap.Error(err))
		return s.SendText(ctx, strings.TrimSpace(caption+"\n"+url))
	}
	if caption != "" {
		return s.SendText(ctx, caption)
	}
	return nil
}

// trySendMedia uploads the file at url to the CDN and sends it as an item
// of its kind.
func (s *sender) trySendMedia(ctx context.Context, url, name string, kind int) error {
	data, err := channels.Download(ctx, s.s.env.Guarded, url)
	if err != nil {
		return err
	}
	if kind == uploadFile {
		name = channels.WithExtension(cmp.Or(name, channels.FileName(url)), data)
	}
	m, size, err := s.s.upload(ctx, s.e.c, data, kind, s.to)
	if err != nil {
		return err
	}
	media := mediaItem{Media: m}
	var it item
	switch kind {
	case uploadImage:
		it = item{Type: itemImage, ImageItem: &imageItem{mediaItem: media, MidSize: size}}
	case uploadVideo:
		it = item{Type: itemVideo, VideoItem: &videoItem{mediaItem: media}}
	default:
		it = item{Type: itemFile, FileItem: &fileItem{mediaItem: media, FileName: name, FileSize: size}}
	}
	return s.e.c.send(ctx, s.to, s.context, it)
}

// SendCard sends the card's image as an image message and the rest as
// text; an image that fails is linked in the text instead.
func (s *sender) SendCard(ctx context.Context, c channels.Card) error {
	var extra []string
	if c.ImageURL != "" {
		if err := s.trySendMedia(ctx, c.ImageURL, "", uploadImage); err != nil {
			s.s.log.Warn("WeChat card image failed", zap.String("team", s.e.team), zap.Error(err))
			extra = append(extra, "🖼 "+c.ImageURL)
		}
	}
	if text := channels.CardText(c, extra...); text != "" {
		return s.SendText(ctx, text)
	}
	return nil
}

// SendChoice lists the options numbered; the user answers in a message.
func (s *sender) SendChoice(ctx context.Context, question string, options []string) error {
	return s.SendText(ctx, channels.ChoiceText(question, options))
}
