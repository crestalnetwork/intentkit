package models

import (
	"context"
	"time"

	"github.com/crestalnetwork/intentkit/server/textutil"
	"github.com/rs/xid"
	"github.com/shopspring/decimal"
	"gorm.io/gorm"
)

// AuthorType identifies who wrote a chat message.
type AuthorType string

// Output author types.
const (
	AuthorAgent    AuthorType = "agent"
	AuthorTool     AuthorType = "tool"
	AuthorThinking AuthorType = "thinking"
	AuthorSystem   AuthorType = "system"
)

// Input author types (entrypoints).
const (
	AuthorTrigger  AuthorType = "trigger"
	AuthorTelegram AuthorType = "telegram"
	AuthorTwitter  AuthorType = "twitter"
	AuthorDiscord  AuthorType = "discord"
	AuthorWeb      AuthorType = "web"
	AuthorAPI      AuthorType = "api"
	AuthorWechat   AuthorType = "wechat"
	AuthorLark     AuthorType = "lark"
	AuthorSlack    AuthorType = "slack"
	AuthorXMTP     AuthorType = "xmtp"
	AuthorX402     AuthorType = "x402"
	// AuthorInternal is a message sent by another agent (call_agent); the
	// real entry channel is in ThreadType.
	AuthorInternal AuthorType = "internal"
)

// IsChannel reports whether the author type is an IM channel whose chat id
// identifies a shared conversation.
func (a AuthorType) IsChannel() bool {
	switch a {
	case AuthorTelegram, AuthorSlack, AuthorLark, AuthorWechat, AuthorDiscord:
		return true
	}
	return false
}

// SystemMessageType classifies system (error) messages.
type SystemMessageType string

// System message types.
const (
	SysInsufficientBalance    SystemMessageType = "insufficient_balance"
	SysAgentInternalError     SystemMessageType = "agent_internal_error"
	SysStepLimitExceeded      SystemMessageType = "step_limit_exceeded"
	SysToolInterrupted        SystemMessageType = "tool_interrupted"
	SysHourlyBudgetExceeded   SystemMessageType = "hourly_budget_exceeded"
	SysTimeoutError           SystemMessageType = "timeout_error"
	SysImageInputNotSupported SystemMessageType = "image_input_not_supported"
	SysAudioInputNotSupported SystemMessageType = "audio_input_not_supported"
	SysVideoInputNotSupported SystemMessageType = "video_input_not_supported"
	SysFileInputNotSupported  SystemMessageType = "file_input_not_supported"
	SysThreadBusy             SystemMessageType = "thread_busy"
	SysAgentArchived          SystemMessageType = "agent_archived"
	SysBYOKKeyMissing         SystemMessageType = "byok_key_missing"
	SysBYOKKeyRefused         SystemMessageType = "byok_key_refused"
)

// Chat id prefixes of non-UI threads.
const (
	AutonomousChatPrefix = "autonomous-"
	CallChatPrefix       = "call-"
)

// Attachment types.
const (
	AttachmentLink   = "link"
	AttachmentImage  = "image"
	AttachmentAudio  = "audio"
	AttachmentVideo  = "video"
	AttachmentFile   = "file"
	AttachmentCard   = "card"
	AttachmentChoice = "choice"
)

// Attachment is a link, media or UI element attached to a message.
type Attachment struct {
	Type     string         `json:"type"`
	LeadText *string        `json:"lead_text"`
	URL      *string        `json:"url"`
	JSON     map[string]any `json:"json"`
}

// ToolCall records one tool invocation on a tool message.
type ToolCall struct {
	ID             string           `json:"id,omitempty"`
	Name           string           `json:"name"`
	Parameters     map[string]any   `json:"parameters"`
	Success        *bool            `json:"success,omitempty"`
	DisplayMessage string           `json:"display_message,omitempty"`
	Response       string           `json:"response,omitempty"`
	ErrorMessage   string           `json:"error_message,omitempty"`
	CreditEventID  string           `json:"credit_event_id,omitempty"`
	CreditCost     *decimal.Decimal `json:"credit_cost,omitempty"`
}

// ChatMessage maps the chat_messages table and is the streaming frame.
type ChatMessage struct {
	ID                string              `gorm:"primaryKey" json:"id"`
	AgentID           string              `json:"agent_id"`
	ChatID            string              `json:"chat_id"`
	UserID            *string             `json:"user_id"`
	AuthorID          string              `json:"author_id"`
	AuthorType        AuthorType          `json:"author_type"`
	Model             *string             `json:"model"`
	ThreadType        *AuthorType         `json:"thread_type"`
	ReplyTo           *string             `json:"reply_to"`
	Message           string              `json:"message"`
	Attachments       JSONB[[]Attachment] `json:"attachments"`
	ToolCalls         JSONB[[]ToolCall]   `json:"tool_calls"`
	InputTokens       int64               `json:"input_tokens"`
	OutputTokens      int64               `json:"output_tokens"`
	CachedInputTokens int64               `json:"cached_input_tokens"`
	TimeCost          float64             `json:"time_cost"`
	CreditEventID     *string             `json:"credit_event_id"`
	CreditCost        *decimal.Decimal    `json:"credit_cost"`
	ColdStartCost     float64             `json:"cold_start_cost"`
	Thinking          *string             `json:"thinking"`
	AppID             *string             `json:"app_id"`
	ErrorType         *SystemMessageType  `json:"error_type"`
	CreatedAt         time.Time           `gorm:"autoCreateTime:false" json:"created_at"`
	Pending           bool                `gorm:"-" json:"pending"`
}

// TableName implements gorm's Tabler.
func (ChatMessage) TableName() string { return "chat_messages" }

// ThreadEntrypoint is the channel the conversation came in through.
func (m *ChatMessage) ThreadEntrypoint() AuthorType {
	if m.ThreadType != nil && *m.ThreadType != "" {
		return *m.ThreadType
	}
	return m.AuthorType
}

// NewID returns a new XID string.
func NewID() string {
	return xid.New().String()
}

// InsertChatMessage persists a message, filling id and created_at.
func InsertChatMessage(ctx context.Context, db *gorm.DB, m *ChatMessage) error {
	if m.ID == "" {
		m.ID = NewID()
	}
	if m.CreatedAt.IsZero() {
		m.CreatedAt = time.Now().UTC()
	}
	return db.WithContext(ctx).Create(m).Error
}

// ChatMessagePage is a page of messages, newest first.
type ChatMessagePage struct {
	Data       []ChatMessage `json:"data"`
	HasMore    bool          `json:"has_more"`
	NextCursor *string       `json:"next_cursor"`
}

// ListChatMessages returns messages of a thread, newest first, with ids
// below cursor when set.
func ListChatMessages(ctx context.Context, db *gorm.DB, agentID, chatID, cursor string, limit int) (*ChatMessagePage, error) {
	q := db.WithContext(ctx).Where("agent_id = ? AND chat_id = ?", agentID, chatID)
	if cursor != "" {
		q = q.Where("id < ?", cursor)
	}
	var rows []ChatMessage
	if err := q.Order("id DESC").Limit(limit + 1).Find(&rows).Error; err != nil {
		return nil, err
	}
	page := &ChatMessagePage{Data: rows}
	if len(rows) > limit {
		page.Data = rows[:limit]
		page.HasMore = true
		next := page.Data[limit-1].ID
		page.NextCursor = &next
	}
	if page.Data == nil {
		page.Data = []ChatMessage{}
	}
	return page, nil
}

// FirstThreadMessage returns the oldest message of a thread, or nil.
func FirstThreadMessage(ctx context.Context, db *gorm.DB, agentID, chatID string) (*ChatMessage, error) {
	var m ChatMessage
	err := db.WithContext(ctx).Where("agent_id = ? AND chat_id = ?", agentID, chatID).Order("id ASC").Limit(1).Find(&m).Error
	if err != nil {
		return nil, err
	}
	if m.ID == "" {
		return nil, nil
	}
	return &m, nil
}

// Chat maps the chats table (UI conversation threads).
type Chat struct {
	ID        string    `gorm:"primaryKey" json:"id"`
	AgentID   string    `json:"agent_id"`
	UserID    string    `json:"user_id"`
	Summary   string    `json:"summary"`
	Rounds    int       `json:"rounds"`
	CreatedAt time.Time `gorm:"autoCreateTime:false;default:now()" json:"created_at"`
	UpdatedAt time.Time `gorm:"autoUpdateTime:false;default:now()" json:"updated_at"`
}

// TableName implements gorm's Tabler.
func (Chat) TableName() string { return "chats" }

// GetChat loads a chat by id.
func GetChat(ctx context.Context, db *gorm.DB, id string) (*Chat, error) {
	var c Chat
	if err := db.WithContext(ctx).Take(&c, "id = ?", id).Error; err != nil {
		return nil, notFound(err)
	}
	return &c, nil
}

// MaxListedChats caps a thread list, newest first.
const MaxListedChats = 50

// ListChats returns the user's threads with an agent, most recent first.
func ListChats(ctx context.Context, db *gorm.DB, agentID, userID string) ([]Chat, error) {
	rows := []Chat{}
	err := db.WithContext(ctx).Where("agent_id = ? AND user_id = ?", agentID, userID).
		Order("updated_at DESC").Limit(MaxListedChats).Find(&rows).Error
	return rows, err
}

// CreateChat inserts a chat thread.
func CreateChat(ctx context.Context, db *gorm.DB, c *Chat) error {
	if c.ID == "" {
		c.ID = NewID()
	}
	now := time.Now().UTC()
	c.CreatedAt, c.UpdatedAt = now, now
	return db.WithContext(ctx).Create(c).Error
}

// TouchChat bumps rounds and sets the title when it is still empty.
func TouchChat(ctx context.Context, db *gorm.DB, id, firstMessage string) error {
	title := textutil.Shorten(firstMessage, 20)
	return db.WithContext(ctx).Exec(`UPDATE chats SET rounds = rounds + 1, updated_at = now(),
		summary = CASE WHEN summary = '' THEN ? ELSE summary END WHERE id = ?`, title, id).Error
}

// shorten collapses whitespace and cuts s to at most n runes with "...".
