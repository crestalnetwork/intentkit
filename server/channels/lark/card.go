package lark

import (
	"cmp"

	"github.com/crestalnetwork/intentkit/server/channels"
)

// Replies are interactive cards: markdown renders natively (plain text
// messages show it raw), and choices are buttons whose clicks come back as
// card.action.trigger events.

// choiceKey carries a choice button's option in its value.
const choiceKey = "option"

type card struct {
	Config   cardConfig  `json:"config"`
	Header   *cardHeader `json:"header,omitempty"`
	Elements []any       `json:"elements"`
}

type cardConfig struct {
	WideScreenMode bool `json:"wide_screen_mode"`
	// UpdateMulti shows button-driven updates to everyone in a group.
	UpdateMulti bool `json:"update_multi"`
}

// textElement is plain text or markdown, by tag.
type textElement struct {
	Tag     string `json:"tag"`
	Content string `json:"content"`
}

type cardHeader struct {
	Template string      `json:"template,omitempty"`
	Title    textElement `json:"title"`
}

type image struct {
	Tag    string      `json:"tag"`
	ImgKey string      `json:"img_key"`
	Alt    textElement `json:"alt"`
}

type button struct {
	Tag   string         `json:"tag"`
	Text  textElement    `json:"text"`
	Type  string         `json:"type"`
	Value map[string]any `json:"value,omitempty"`
	URL   string         `json:"url,omitempty"`
}

type action struct {
	Tag     string   `json:"tag"`
	Actions []button `json:"actions"`
}

func text(s string) textElement { return textElement{Tag: "plain_text", Content: s} }

func md(s string) textElement { return textElement{Tag: "markdown", Content: s} }

func newCard(elements ...any) *card {
	return &card{Config: cardConfig{WideScreenMode: true, UpdateMulti: true}, Elements: elements}
}

// textCard renders markdown text.
func textCard(s string) *card { return newCard(md(s)) }

// richCard renders a card attachment: a header, the cover image (an
// uploaded image key), the description and a link button, each when set.
func richCard(c channels.Card, imgKey string) *card {
	out := newCard()
	if c.Title != "" {
		out.Header = &cardHeader{Template: "blue", Title: text(c.Title)}
	}
	if imgKey != "" {
		out.Elements = append(out.Elements, image{Tag: "img", ImgKey: imgKey, Alt: text(c.Title)})
	}
	if c.Description != "" {
		out.Elements = append(out.Elements, md(c.Description))
	}
	if c.LinkURL != "" {
		out.Elements = append(out.Elements, action{Tag: "action", Actions: []button{
			{Tag: "button", Text: text(cmp.Or(c.Label, "View")), Type: "primary", URL: c.LinkURL},
		}})
	}
	// An empty card is refused.
	if out.Header == nil && len(out.Elements) == 0 {
		out.Elements = append(out.Elements, md(" "))
	}
	return out
}

// maxValue bounds a button's option value (Lark caps the card size).
const maxValue = 1000

// choiceCard renders the question with a button per option; nil when an
// option is too long for a button value (a click would answer it cut).
func choiceCard(question string, options []string) *card {
	c := newCard()
	c.Header = &cardHeader{Template: "turquoise", Title: text("Please choose")}
	if question != "" {
		c.Elements = append(c.Elements, md(question))
	}
	buttons := make([]button, 0, len(options))
	for _, opt := range options {
		if len(opt) > maxValue {
			return nil
		}
		buttons = append(buttons, button{Tag: "button", Text: text(opt), Type: "primary", Value: map[string]any{choiceKey: opt}})
	}
	if len(buttons) > 0 {
		c.Elements = append(c.Elements, action{Tag: "action", Actions: buttons})
	}
	return c
}
