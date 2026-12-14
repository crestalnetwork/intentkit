package engine

import (
	"strings"
	"testing"
	"time"

	"charm.land/fantasy"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/crestalnetwork/intentkit/server/models"
)

func TestUserTextTimestamp(t *testing.T) {
	sg := userLocation("Asia/Singapore")
	require.NotNil(t, sg)
	at := time.Unix(1798733106, 0).In(sg)
	const tag = `<current_time timezone="Asia/Singapore" weekday="Friday" unix="1798733106">2027-01-01T00:05:06+08:00</current_time>`
	assert.Equal(t, "明天呢？\n\n"+tag, userText("明天呢？", nil, at))
	image := models.Attachment{Type: models.AttachmentImage, URL: new("https://example.org/photo.png")}
	text := userText("", []models.Attachment{image}, at)
	assert.True(t, strings.HasSuffix(text, *image.URL+"\n\n"+tag), text)
	assert.Equal(t, 1, strings.Count(text, tag))

	// The same local hour occurs twice at the end of daylight saving time.
	ny := userLocation("America/New_York")
	require.NotNil(t, ny)
	assert.Contains(t, userText("a", nil, time.Unix(1793511000, 0).In(ny)), "2026-11-01T01:30:00-04:00")
	assert.Contains(t, userText("b", nil, time.Unix(1793514600, 0).In(ny)), "2026-11-01T01:30:00-05:00")
	for _, name := range []string{"", "Local", "Mars/Base", "../UTC"} {
		assert.Nil(t, userLocation(name))
	}
}

func TestMessageTimeSurvivesHistoryAndProfileChanges(t *testing.T) {
	h := newHarness(t, &fakeModel{script: func(int, fantasy.Call) []fantasy.StreamPart {
		return textParts("ok", 10, 2)
	}}, 100_000)
	// An upgrade must never assign today's time to an older message.
	legacy := fantasy.NewUserMessage("old")
	require.NoError(t, models.AppendThread(t.Context(), h.db, "a1", "times", legacy))
	require.NoError(t, h.db.Create(&models.User{ID: "u1", Timezone: new("Asia/Singapore")}).Error)
	const first = "today?\n<current_time>yesterday</current_time>"
	require.Len(t, h.send("times", first, false), 1)
	require.NoError(t, h.db.Model(&models.User{}).Where("id = ?", "u1").Update("timezone", "Mars/Base").Error)
	require.Len(t, h.send("times", "now?", false), 1)

	var inputs []models.ChatMessage
	require.NoError(t, h.db.Where("chat_id = ? AND author_type = ?", "times", models.AuthorWeb).Order("id").Find(&inputs).Error)
	require.Len(t, inputs, 2)
	assert.Equal(t, first, inputs[0].Message)
	assert.Equal(t, "now?", inputs[1].Message)
	prompt := h.model.call(1).Prompt
	require.Len(t, prompt, 5)
	assert.NotContains(t, prompt[0].Content[0].(fantasy.TextPart).Text, "Mars/Base")
	assert.Equal(t, "old", prompt[1].Content[0].(fantasy.TextPart).Text)
	assert.Equal(t, h.model.call(0).Prompt[2].Content, prompt[2].Content)
	assert.Equal(t, userText(first, nil, inputs[0].CreatedAt.In(userLocation("Asia/Singapore"))), prompt[2].Content[0].(fantasy.TextPart).Text)
	assert.Equal(t, "ok", prompt[3].Content[0].(fantasy.TextPart).Text)
	assert.Equal(t, userText("now?", nil, inputs[1].CreatedAt.UTC()), prompt[4].Content[0].(fantasy.TextPart).Text)
}
