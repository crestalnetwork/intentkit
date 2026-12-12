package models

import (
	"context"
	"errors"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Agent visibility levels.
const (
	VisibilityPrivate = 0
	VisibilityTeam    = 10
	VisibilityPublic  = 20
)

// AgentExample is one example prompt shown on a public agent.
type AgentExample struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Prompt      string `json:"prompt"`
}

// Agent maps the agents table.
type Agent struct {
	ID         string  `gorm:"primaryKey" json:"id"`
	Slug       *string `json:"slug"`
	Owner      *string `json:"owner"`
	TeamID     *string `json:"team_id"`
	TemplateID *string `json:"template_id"`

	Name            *string `json:"name"`
	Picture         *string `json:"picture"`
	Description     *string `json:"description"`
	Model           string  `json:"model"`
	ReasoningEffort *string `json:"reasoning_effort"`
	SystemPrompt    *string `json:"system_prompt"`
	ExtraPrompt     *string `json:"extra_prompt"`

	// Toolsets lists the enabled toolset names.
	Toolsets JSONB[[]string] `json:"toolsets"`
	// Tools lists individual tools for curated agents and for legacy migration.
	Tools JSONB[[]string] `json:"-"`

	SearchInternet *bool           `json:"search_internet"`
	EnableActivity *bool           `json:"enable_activity"`
	EnablePost     *bool           `json:"enable_post"`
	SubAgents      JSONB[[]string] `json:"sub_agents"`
	SubAgentPrompt *string         `json:"sub_agent_prompt"`
	Skills         JSONB[[]string] `json:"skills"`

	TelegramEntrypointEnabled *bool                 `json:"telegram_entrypoint_enabled"`
	TelegramEntrypointPrompt  *string               `json:"telegram_entrypoint_prompt"`
	TelegramConfig            SecretConfig          `json:"telegram_config"`
	DiscordEntrypointEnabled  *bool                 `json:"discord_entrypoint_enabled"`
	DiscordConfig             SecretConfig          `json:"discord_config"`
	XMTPEntrypointPrompt      *string               `gorm:"column:xmtp_entrypoint_prompt" json:"xmtp_entrypoint_prompt"`
	WechatEntrypointPrompt    *string               `json:"wechat_entrypoint_prompt"`
	UpstreamID                *string               `json:"upstream_id"`
	UpstreamExtra             JSONB[map[string]any] `json:"upstream_extra"`
	Version                   *string               `json:"version"`
	Statistics                JSONB[map[string]any] `json:"statistics"`
	Assets                    JSONB[map[string]any] `json:"assets"`
	Extra                     JSONB[map[string]any] `json:"extra"`
	ExternalWebsite           *string               `json:"external_website"`
	Ticker                    *string               `json:"ticker"`
	TokenAddress              *string               `json:"token_address"`
	TokenPool                 *string               `json:"token_pool"`
	ExampleIntro              *string               `json:"example_intro"`
	Examples                  JSONB[[]AgentExample] `json:"examples"`
	Tags                      StringArray           `json:"tags"`
	PublicExtra               JSONB[map[string]any] `json:"public_extra"`
	PublicInfoUpdatedAt       *time.Time            `json:"public_info_updated_at"`
	X402Price                 *float64              `gorm:"column:x402_price" json:"x402_price"`
	Visibility                *int                  `json:"visibility"`
	ArchivedAt                *time.Time            `json:"archived_at"`
	CreatedAt                 time.Time             `gorm:"autoCreateTime:false;default:now()" json:"created_at"`
	UpdatedAt                 time.Time             `gorm:"autoUpdateTime:false;default:now()" json:"updated_at"`
}

// TableName implements gorm's Tabler.
func (Agent) TableName() string { return "agents" }

// DisplayName returns the agent name or its id.
func (a *Agent) DisplayName() string {
	if a.Name != nil && *a.Name != "" {
		return *a.Name
	}
	return a.ID
}

// TeamIDOr returns the owning team id or fallback.
func (a *Agent) TeamIDOr(fallback string) string {
	if a.TeamID != nil && *a.TeamID != "" {
		return *a.TeamID
	}
	return fallback
}

// IsSearchInternet: NULL means enabled.
func (a *Agent) IsSearchInternet() bool { return a.SearchInternet == nil || *a.SearchInternet }

// IsActivityEnabled: NULL means enabled.
func (a *Agent) IsActivityEnabled() bool { return a.EnableActivity == nil || *a.EnableActivity }

// IsPostEnabled: NULL means enabled.
func (a *Agent) IsPostEnabled() bool { return a.EnablePost == nil || *a.EnablePost }

// IsPublic reports whether the agent is published and not archived.
func (a *Agent) IsPublic() bool {
	return a.Visibility != nil && *a.Visibility >= VisibilityPublic && a.ArchivedAt == nil
}

// ErrNotFound is returned when a row does not exist.
var ErrNotFound = errors.New("not found")

func notFound(err error) error {
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return ErrNotFound
	}
	return err
}

// GetAgent loads an agent by id.
func GetAgent(ctx context.Context, db *gorm.DB, id string) (*Agent, error) {
	var a Agent
	if err := db.WithContext(ctx).Take(&a, "id = ?", id).Error; err != nil {
		return nil, notFound(err)
	}
	return &a, nil
}

// GetAgentByIDOrSlug loads an agent by id, falling back to its slug.
func GetAgentByIDOrSlug(ctx context.Context, db *gorm.DB, ref string) (*Agent, error) {
	var a Agent
	err := db.WithContext(ctx).Where("id = ? OR slug = ?", ref, ref).
		Order(IDFirst(ref)).Take(&a).Error
	if err != nil {
		return nil, notFound(err)
	}
	return &a, nil
}

// IDFirst orders an "id = ref OR slug = ref" match so the id match wins.
// A bare clause.Expr is silently dropped by gorm's Order; it must be
// wrapped in an OrderBy.
func IDFirst(ref string) clause.OrderBy {
	return clause.OrderBy{Expression: clause.Expr{SQL: "(id = ?) DESC", Vars: []any{ref}, WithoutParentheses: true}}
}

// AgentDescriptions resolves agent references (ids or slugs) to their
// descriptions in one query. An id match wins over a slug match, as in
// GetAgentByIDOrSlug; unknown refs are absent from the result.
func AgentDescriptions(ctx context.Context, db *gorm.DB, refs []string) (map[string]string, error) {
	var rows []struct {
		ID          string
		Slug        *string
		Description *string
	}
	err := db.WithContext(ctx).Model(&Agent{}).Select("id, slug, description").
		Where("id IN ? OR slug IN ?", refs, refs).Find(&rows).Error
	if err != nil {
		return nil, err
	}
	byID := make(map[string]string, len(rows))
	bySlug := make(map[string]string, len(rows))
	for _, r := range rows {
		byID[r.ID] = deref(r.Description)
		if r.Slug != nil {
			bySlug[*r.Slug] = deref(r.Description)
		}
	}
	out := make(map[string]string, len(refs))
	for _, ref := range refs {
		if d, ok := byID[ref]; ok {
			out[ref] = d
		} else if d, ok := bySlug[ref]; ok {
			out[ref] = d
		}
	}
	return out, nil
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// AgentUpdatedAt returns the agent's updated_at without loading the row.
// The engine uses it to validate its agent cache.
func AgentUpdatedAt(ctx context.Context, db *gorm.DB, id string) (time.Time, error) {
	var ts time.Time
	err := db.WithContext(ctx).Model(&Agent{}).Select("updated_at").Where("id = ?", id).Scan(&ts).Error
	if err != nil {
		return ts, err
	}
	if ts.IsZero() {
		return ts, ErrNotFound
	}
	return ts, nil
}

// AgentData maps the agent_data table (bot identities, last error).
type AgentData struct {
	ID               string    `gorm:"primaryKey" json:"id"`
	TelegramID       *string   `json:"telegram_id"`
	TelegramUsername *string   `json:"telegram_username"`
	TelegramName     *string   `json:"telegram_name"`
	DiscordID        *string   `json:"discord_id"`
	DiscordUsername  *string   `json:"discord_username"`
	DiscordName      *string   `json:"discord_name"`
	ErrorMessage     *string   `json:"error_message"`
	CreatedAt        time.Time `gorm:"autoCreateTime:false;default:now()" json:"created_at"`
	UpdatedAt        time.Time `gorm:"autoUpdateTime:false;default:now()" json:"updated_at"`
}

// TableName implements gorm's Tabler.
func (AgentData) TableName() string { return "agent_data" }

// GetAgentData loads agent_data; a missing row yields nil without error.
func GetAgentData(ctx context.Context, db *gorm.DB, id string) (*AgentData, error) {
	var d AgentData
	err := db.WithContext(ctx).Take(&d, "id = ?", id).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &d, nil
}

// SaveTelegramIdentity records the identity of an agent's Telegram bot.
func SaveTelegramIdentity(ctx context.Context, db *gorm.DB, agentID, botID, username, name string) error {
	return db.WithContext(ctx).Exec(`INSERT INTO agent_data (id, telegram_id, telegram_username, telegram_name, created_at, updated_at)
		VALUES (?, ?, ?, ?, now(), now())
		ON CONFLICT (id) DO UPDATE SET telegram_id = EXCLUDED.telegram_id,
			telegram_username = EXCLUDED.telegram_username, telegram_name = EXCLUDED.telegram_name, updated_at = now()`,
		agentID, botID, username, name).Error
}
