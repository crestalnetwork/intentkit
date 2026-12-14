package systools

import (
	"context"

	"github.com/crestalnetwork/intentkit/server/models"
	"github.com/crestalnetwork/intentkit/server/tool"
)

type showCardInput struct {
	Title       string `json:"title" description:"Card title"`
	URL         string `json:"url,omitempty" description:"Link target when the card is clicked"`
	Description string `json:"description,omitempty" description:"Card body text"`
	Label       string `json:"label,omitempty" description:"Action label displayed on the card"`
	ImageURL    string `json:"image_url,omitempty" description:"Optional card image URL"`
	LeadText    string `json:"lead_text,omitempty" description:"Text displayed before the card"`
}

func optional(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}

var uiShowCard = tool.New(tool.Spec{
	Name:            "ui_show_card",
	Title:           "Show Card",
	Description:     "Display a rich card to the user. Only title is required. Optionally include description, image, action label, and a clickable URL.",
	InteractiveOnly: true,
}, func(_ context.Context, in showCardInput) (tool.Result, error) {
	return tool.Result{
		Text: "Card displayed successfully.",
		Attachments: []models.Attachment{{
			Type:     models.AttachmentCard,
			LeadText: optional(in.LeadText),
			URL:      optional(in.URL),
			JSON: map[string]any{
				"title": in.Title, "description": nullable(in.Description),
				"label": nullable(in.Label), "image_url": nullable(in.ImageURL),
			},
		}},
	}, nil
})

type askUserInput struct {
	LeadText       string `json:"lead_text" description:"Question/prompt text displayed before the options"`
	OptionATitle   string `json:"option_a_title" description:"Title for option A"`
	OptionAContent string `json:"option_a_content" description:"Description for option A"`
	OptionBTitle   string `json:"option_b_title" description:"Title for option B"`
	OptionBContent string `json:"option_b_content" description:"Description for option B"`
	OptionCTitle   string `json:"option_c_title,omitempty" description:"Optional title for option C"`
	OptionCContent string `json:"option_c_content,omitempty" description:"Optional description for option C"`
}

var uiAskUser = tool.New(tool.Spec{
	Name:            "ui_ask_user",
	Title:           "Ask User",
	Description:     "Present the user with 2-3 clickable options to choose from. Each option has a title and description. The user can click an option to respond.",
	InteractiveOnly: true,
}, func(_ context.Context, in askUserInput) (tool.Result, error) {
	options := map[string]any{
		"a": map[string]string{"title": in.OptionATitle, "content": in.OptionAContent},
		"b": map[string]string{"title": in.OptionBTitle, "content": in.OptionBContent},
	}
	if in.OptionCTitle != "" && in.OptionCContent != "" {
		options["c"] = map[string]string{"title": in.OptionCTitle, "content": in.OptionCContent}
	}
	return tool.Result{
		Text: "Choice displayed successfully.",
		Attachments: []models.Attachment{{
			Type: models.AttachmentChoice, LeadText: optional(in.LeadText), JSON: options,
		}},
		// The turn ends here: the user answers by clicking.
		StopTurn: true,
	}, nil
})
