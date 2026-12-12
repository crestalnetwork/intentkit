package slack

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"io"
	"strings"

	"go.uber.org/zap"

	"github.com/crestalnetwork/intentkit/server/channels"
)

// sender implements channels.Sender for one Slack channel or DM. Text and
// structured output go as Block Kit messages, media is uploaded into the
// channel; every rich path falls back to plain text when Slack refuses it.
// Bots have no typing indicator.
type sender struct {
	s       *Service
	c       *client
	channel string
}

var _ channels.Sender = (*sender)(nil)

// rich posts blocks, or the text alone when Slack refuses the blocks (not
// on other errors: a missing channel fails either way, and after a network
// error the message may have arrived).
func (s *sender) rich(ctx context.Context, text string, blocks []block) error {
	err := s.c.post(ctx, s.channel, text, blocks)
	var ae *apiError
	if errors.As(err, &ae) && blocksRefused[ae.Code] {
		s.s.log.Warn("Slack blocks refused; sending text", zap.Error(err))
		return s.c.post(ctx, s.channel, text, nil)
	}
	return err
}

// blocksRefused are the chat.postMessage errors over the blocks.
var blocksRefused = map[string]bool{"invalid_blocks": true, "invalid_blocks_format": true,
	"msg_blocks_too_long": true, "invalid_arguments": true}

func (s *sender) SendText(ctx context.Context, text string) error {
	if text == "" {
		return nil
	}
	for _, part := range channels.SplitText(text, maxMarkdown) {
		if err := s.rich(ctx, part, []block{markdown(part)}); err != nil {
			return err
		}
	}
	return nil
}

func (s *sender) SendImage(ctx context.Context, url, caption string) error {
	return s.sendMedia(ctx, url, "", caption)
}

func (s *sender) SendVideo(ctx context.Context, url, caption string) error {
	return s.sendMedia(ctx, url, "", caption)
}

func (s *sender) SendFile(ctx context.Context, url, name, caption string) error {
	return s.sendMedia(ctx, url, name, caption)
}

// sendMedia uploads the file at url into the channel with the caption as
// its comment (Slack shows images and videos inline), a long caption
// after it; when that fails the URL goes as text.
func (s *sender) sendMedia(ctx context.Context, url, name, caption string) error {
	comment := caption
	if channels.UTF16Len(caption) > maxComment {
		comment = ""
	}
	if err := s.upload(ctx, url, name, comment); err != nil {
		s.s.log.Warn("Slack media send failed; sending its URL", zap.Error(err))
		return s.c.post(ctx, s.channel, strings.TrimSpace(caption+"\n"+url), nil)
	}
	if comment != caption {
		return s.SendText(ctx, caption)
	}
	return nil
}

// upload streams the file when its size is known (Slack wants it up
// front), else reads it first.
func (s *sender) upload(ctx context.Context, url, name, caption string) error {
	return channels.WithFile(ctx, s.s.env.Guarded, url, func(f *channels.Stream) error {
		var body io.Reader = f
		size := f.Size
		if size < 0 {
			data, err := channels.ReadMedia(f, -1)
			if err != nil {
				return err
			}
			body, size = bytes.NewReader(data), int64(len(data))
		}
		return s.c.upload(ctx, s.channel, channels.WithExtension(cmp.Or(name, channels.FileName(url)), f.Head), caption, body, size)
	})
}

func (s *sender) SendCard(ctx context.Context, c channels.Card) error {
	return s.rich(ctx, channels.CardText(c), cardBlocks(c))
}

// SendChoice sends a button per option; a click comes back as the option.
func (s *sender) SendChoice(ctx context.Context, question string, options []string) error {
	text := channels.ChoiceText(question, options)
	blocks := choiceBlocks(question, options)
	if blocks == nil {
		return s.c.post(ctx, s.channel, text, nil)
	}
	return s.rich(ctx, text, blocks)
}
