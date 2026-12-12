package content

import (
	"context"
	"errors"
	"time"

	"gorm.io/gorm"

	"github.com/crestalnetwork/intentkit/server/models"
)

// ShareLinkTTL is the lifetime of a new share link.
const ShareLinkTTL = 72 * time.Hour

// maxSharedMessages caps the transcript of a shared chat.
const maxSharedMessages = 500

// CreateShareLink returns a share link for a post or chat. An active link
// for the same target with at least half the TTL left is reused, so
// repeated shares of one post don't pile up rows; a reused link keeps its
// original creator. userID and teamID are empty for agent-initiated links.
func CreateShareLink(ctx context.Context, db *gorm.DB, targetType, targetID, agentID, userID, teamID string) (*models.ShareLink, error) {
	now := time.Now().UTC()
	var existing []models.ShareLink
	err := db.WithContext(ctx).
		Where("target_type = ? AND target_id = ? AND agent_id = ? AND expires_at >= ?",
			targetType, targetID, agentID, now.Add(ShareLinkTTL/2)).
		Order("expires_at DESC").Limit(1).Find(&existing).Error
	if err != nil {
		return nil, err
	}
	if len(existing) > 0 {
		return &existing[0], nil
	}
	link := &models.ShareLink{
		ID: models.NewID(), TargetType: targetType, TargetID: targetID, AgentID: agentID,
		UserID: optional(userID), TeamID: optional(teamID), CreatedAt: now, ExpiresAt: now.Add(ShareLinkTTL),
	}
	if err := db.WithContext(ctx).Create(link).Error; err != nil {
		return nil, err
	}
	return link, nil
}

func optional(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// GetShareLink returns a live share link, or nil when it is missing or
// expired.
func GetShareLink(ctx context.Context, db *gorm.DB, id string) (*models.ShareLink, error) {
	var rows []models.ShareLink
	err := db.WithContext(ctx).Where("id = ? AND expires_at > now()", id).Limit(1).Find(&rows).Error
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	return &rows[0], nil
}

// CountShareView bumps a link's view counter.
func CountShareView(ctx context.Context, db *gorm.DB, id string) error {
	return db.WithContext(ctx).Exec("UPDATE share_links SET view_count = view_count + 1 WHERE id = ?", id).Error
}

// SharedChatInfo is the public projection of a chat: no owner, no counters.
type SharedChatInfo struct {
	ID        string    `json:"id"`
	AgentID   string    `json:"agent_id"`
	Summary   string    `json:"summary"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// SharedChat is a shared chat with its visible messages.
type SharedChat struct {
	Chat     SharedChatInfo       `json:"chat"`
	Messages []models.ChatMessage `json:"messages"`
}

// SharedPost wraps a shared post.
type SharedPost struct {
	Post *Post `json:"post"`
}

// ShareView is the public view of a share link.
type ShareView struct {
	ID         string      `json:"id"`
	TargetType string      `json:"target_type"`
	ExpiresAt  time.Time   `json:"expires_at"`
	Post       *SharedPost `json:"post"`
	Chat       *SharedChat `json:"chat"`
}

// hiddenAuthors are internal message kinds left out of shared chats.
var hiddenAuthors = []models.AuthorType{models.AuthorTool, models.AuthorThinking, models.AuthorSystem}

// SharedView resolves a share link to its public view, or nil when the
// link or its target is gone.
func SharedView(ctx context.Context, db *gorm.DB, id string) (*ShareView, error) {
	link, err := GetShareLink(ctx, db, id)
	if err != nil || link == nil {
		return nil, err
	}
	view := &ShareView{ID: link.ID, TargetType: link.TargetType, ExpiresAt: link.ExpiresAt}
	if link.TargetType == models.ShareTargetPost {
		p, err := GetPost(ctx, db, link.TargetID)
		if errors.Is(err, ErrPostNotFound) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		view.Post = &SharedPost{Post: p}
		return view, nil
	}
	chat, err := models.GetChat(ctx, db, link.TargetID)
	if errors.Is(err, models.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	// Reasoning and tool calls stay private (rendered as null).
	msgs := []models.ChatMessage{}
	err = db.WithContext(ctx).Omit("thinking", "tool_calls").
		Where("agent_id = ? AND chat_id = ? AND author_type NOT IN ? AND error_type IS NULL", chat.AgentID, chat.ID, hiddenAuthors).
		Order("created_at").Limit(maxSharedMessages).Find(&msgs).Error
	if err != nil {
		return nil, err
	}
	view.Chat = &SharedChat{
		Chat: SharedChatInfo{ID: chat.ID, AgentID: chat.AgentID, Summary: chat.Summary,
			CreatedAt: chat.CreatedAt, UpdatedAt: chat.UpdatedAt},
		Messages: msgs,
	}
	return view, nil
}
