package systools

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/crestalnetwork/intentkit/server/models"
	"github.com/crestalnetwork/intentkit/server/tool"
)

type currentTimeInput struct {
	Timezone string `json:"timezone,omitempty" description:"Timezone name, e.g. 'UTC', 'US/Pacific', 'Asia/Tokyo'."`
}

var commonTimezones = []string{
	"US/Eastern", "US/Central", "US/Pacific", "Europe/London", "Europe/Paris",
	"Europe/Berlin", "Asia/Shanghai", "Asia/Tokyo", "Asia/Singapore", "Australia/Sydney",
}

var currentTime = tool.New(tool.Spec{
	Name:        "current_time",
	Title:       "Current Time",
	Description: "Get the current time in a specified timezone, including the Unix timestamp (seconds since epoch).",
	Parallel:    true,
}, func(_ context.Context, in currentTimeInput) (tool.Result, error) {
	now := time.Now().UTC()
	name := in.Timezone
	if name == "" || strings.EqualFold(name, "UTC") {
		name = "UTC"
	}
	loc, err := loadLocation(name)
	if err != nil {
		quoted := make([]string, len(commonTimezones))
		for i, tz := range commonTimezones {
			quoted[i] = "'" + tz + "'"
		}
		return tool.Result{}, fmt.Errorf("unknown timezone '%s'.\nSome common timezone options: %s", in.Timezone, strings.Join(quoted, ", "))
	}
	return tool.Text(fmt.Sprintf("Current time: %s\nUnix timestamp: %d",
		now.In(loc).Format("2006-01-02 15:04:05 MST"), now.Unix())), nil
})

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

// locations caches parsed zones: LoadLocation re-reads the zone database
// on every call. Only valid names are cached, so the map stays bounded.
var locations sync.Map

func loadLocation(name string) (*time.Location, error) {
	if l, ok := locations.Load(name); ok {
		return l.(*time.Location), nil
	}
	l, err := time.LoadLocation(name)
	if err != nil {
		return nil, err
	}
	locations.Store(name, l)
	return l, nil
}
