package slack

import (
	"cmp"
	"strconv"

	"github.com/crestalnetwork/intentkit/server/channels"
	"github.com/crestalnetwork/intentkit/server/textutil"
)

// Replies are Block Kit messages: a markdown block renders the model's
// markdown natively (Slack's own mrkdwn differs), and choices are buttons
// whose clicks come back as block actions.

// choicePrefix starts a choice button's action id (ids must be unique in a
// message, so the index follows).
const choicePrefix = "ik_choice_"

// Block Kit limits (characters).
const (
	maxButtonLabel = 75
	maxButtonValue = 2000
	maxHeader      = 150
	// maxMarkdown is the markdown of one message (Slack takes 12000 over
	// all its blocks, with a margin here); longer text goes as several
	// messages.
	maxMarkdown = 11000
	// maxComment bounds a file's comment; a longer caption follows it as
	// a message.
	maxComment = 3000
)

type block = map[string]any

func plain(s string) map[string]any {
	return map[string]any{"type": "plain_text", "text": s, "emoji": true}
}

func markdown(s string) block { return block{"type": "markdown", "text": s} }

// choiceBlocks renders the question and a button per option; nil when an
// option is too long for a button value (a click would answer it cut).
func choiceBlocks(question string, options []string) []block {
	var out []block
	if question != "" {
		out = append(out, markdown(question))
	}
	buttons := make([]block, 0, len(options))
	for i, opt := range options {
		if channels.UTF16Len(opt) > maxButtonValue {
			return nil
		}
		buttons = append(buttons, block{"type": "button", "action_id": choicePrefix + strconv.Itoa(i),
			"text": plain(cmp.Or(textutil.Shorten(opt, maxButtonLabel), strconv.Itoa(i+1))), "value": opt})
	}
	if len(buttons) > 0 {
		out = append(out, block{"type": "actions", "elements": buttons})
	}
	return out
}

// cardBlocks renders a card: a header, the description, the image and a
// link button, each when set.
func cardBlocks(c channels.Card) []block {
	var out []block
	if c.Title != "" {
		out = append(out, block{"type": "header", "text": plain(textutil.Shorten(c.Title, maxHeader))})
	}
	if c.Description != "" {
		out = append(out, markdown(c.Description))
	}
	if c.ImageURL != "" {
		out = append(out, block{"type": "image", "image_url": c.ImageURL, "alt_text": cmp.Or(c.Title, "image")})
	}
	if c.LinkURL != "" {
		out = append(out, block{"type": "actions", "elements": []block{{"type": "button", "action_id": "ik_link",
			"text": plain(textutil.Shorten(cmp.Or(c.Label, "View"), maxButtonLabel)), "url": c.LinkURL, "style": "primary"}}})
	}
	if len(out) == 0 {
		out = append(out, markdown(" "))
	}
	return out
}
