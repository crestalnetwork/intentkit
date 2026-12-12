package lark

import (
	"cmp"
	"context"
	"errors"
	"strings"

	"go.uber.org/zap"

	"github.com/crestalnetwork/intentkit/server/channels"
)

// sender implements channels.Sender for one Lark chat. Text and
// structured output go as interactive cards, media is uploaded to Lark;
// every rich path falls back to plain text, so no reply is dropped. Lark
// bots have no typing indicator.
type sender struct {
	s      *Service
	tenant string
	chatID string
}

var _ channels.Sender = (*sender)(nil)

func (s *sender) send(ctx context.Context, msgType string, content any) error {
	return s.s.app.send(ctx, s.tenant, s.chatID, msgType, content)
}

// plain sends a plain text message.
func (s *sender) plain(ctx context.Context, text string) error {
	return s.send(ctx, "text", map[string]string{"text": text})
}

// sendCard sends c, or the fallback text when Lark refuses it (not on a
// network error, after which the card may have arrived).
func (s *sender) sendCard(ctx context.Context, c *card, fallback string) error {
	err := s.send(ctx, "interactive", c)
	var ae *apiError
	if errors.As(err, &ae) {
		s.s.log.Warn("Lark card refused; sending text", zap.Error(err))
		return s.plain(ctx, fallback)
	}
	return err
}

func (s *sender) SendText(ctx context.Context, text string) error {
	if text == "" {
		return nil
	}
	return s.sendCard(ctx, textCard(text), text)
}

func (s *sender) SendImage(ctx context.Context, url, caption string) error {
	return s.sendMedia(ctx, url, caption, func(f *channels.Stream) error {
		key, err := s.s.app.uploadImage(ctx, s.tenant, f)
		if err != nil {
			return err
		}
		return s.send(ctx, "image", map[string]string{"image_key": key})
	})
}

// SendVideo sends an mp4 as inline media, anything else (or media Lark
// refuses) as a file; the upload is reused.
func (s *sender) SendVideo(ctx context.Context, url, caption string) error {
	return s.sendMedia(ctx, url, caption, func(f *channels.Stream) error {
		name := channels.WithExtension(channels.FileName(url), f.Head)
		mp4 := channels.NameExtension(name) == "mp4"
		fileType := "stream"
		if mp4 {
			fileType = "mp4"
		}
		key, err := s.s.app.uploadFile(ctx, s.tenant, fileType, name, f)
		if err != nil {
			return err
		}
		if mp4 && s.send(ctx, "media", map[string]string{"file_key": key}) == nil {
			return nil
		}
		return s.send(ctx, "file", map[string]string{"file_key": key})
	})
}

func (s *sender) SendFile(ctx context.Context, url, name, caption string) error {
	return s.sendMedia(ctx, url, caption, func(f *channels.Stream) error {
		key, err := s.s.app.uploadFile(ctx, s.tenant, "stream", channels.WithExtension(cmp.Or(name, channels.FileName(url)), f.Head), f)
		if err != nil {
			return err
		}
		return s.send(ctx, "file", map[string]string{"file_key": key})
	})
}

// sendMedia sends the file at url with send, then the caption; when that
// fails the URL goes as text.
func (s *sender) sendMedia(ctx context.Context, url, caption string, send func(*channels.Stream) error) error {
	if err := channels.WithFile(ctx, s.s.env.Guarded, url, send); err != nil {
		s.s.log.Warn("Lark media send failed; sending its URL", zap.Error(err))
		return s.plain(ctx, strings.TrimSpace(caption+"\n"+url))
	}
	if caption != "" {
		return s.SendText(ctx, caption)
	}
	return nil
}

// SendCard renders a card; its cover must be uploaded to Lark first, and
// is left out when that fails.
func (s *sender) SendCard(ctx context.Context, c channels.Card) error {
	var imgKey string
	if c.ImageURL != "" {
		err := channels.WithFile(ctx, s.s.env.Guarded, c.ImageURL, func(f *channels.Stream) error {
			var err error
			imgKey, err = s.s.app.uploadImage(ctx, s.tenant, f)
			return err
		})
		if err != nil {
			s.s.log.Warn("Lark card image failed; sending the card without it", zap.Error(err))
		}
	}
	return s.sendCard(ctx, richCard(c, imgKey), channels.CardText(c))
}

// SendChoice sends a button per option; a click comes back as the option.
func (s *sender) SendChoice(ctx context.Context, question string, options []string) error {
	text := channels.ChoiceText(question, options)
	c := choiceCard(question, options)
	if c == nil {
		return s.plain(ctx, text)
	}
	return s.sendCard(ctx, c, text)
}
