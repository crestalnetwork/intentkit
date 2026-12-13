package models

import (
	"context"
	"encoding/json"
	"sync"
	"sync/atomic"
	"time"

	"github.com/shopspring/decimal"
	"gorm.io/gorm"
)

// AppSetting maps the app_settings key/value table.
type AppSetting struct {
	Key       string          `gorm:"primaryKey"`
	Value     json.RawMessage `gorm:"type:jsonb"`
	CreatedAt time.Time       `gorm:"autoCreateTime:false;default:now()"`
	UpdatedAt time.Time       `gorm:"autoUpdateTime:false;default:now()"`
}

// TableName implements gorm's Tabler.
func (AppSetting) TableName() string { return "app_settings" }

// PaymentSettings is the "payment" app setting.
type PaymentSettings struct {
	CreditPerUSDC         decimal.Decimal `json:"credit_per_usdc"`
	FeePlatformPercentage decimal.Decimal `json:"fee_platform_percentage"`
	FreeQuota             decimal.Decimal `json:"free_quota"`
	RefillAmount          decimal.Decimal `json:"refill_amount"`
	AgentWhitelistEnabled bool            `json:"agent_whitelist_enabled"`
	AgentWhitelist        []string        `json:"agent_whitelist"`
}

// DefaultPaymentSettings supplies fallback values for payment settings.
func DefaultPaymentSettings() PaymentSettings {
	return PaymentSettings{
		CreditPerUSDC:         decimal.NewFromInt(1000),
		FeePlatformPercentage: decimal.NewFromInt(100),
		AgentWhitelist:        []string{},
	}
}

// defaultErrorMessages are the user-facing texts of system messages; the
// "errors" app setting overrides them per type.
var defaultErrorMessages = map[SystemMessageType]string{
	SysInsufficientBalance:    "You don't have enough credits to complete this action.",
	SysAgentInternalError:     "Something went wrong. Please try again.",
	SysStepLimitExceeded:      "The agent reached the step limit of a single turn. Please type 'continue' to resume execution.",
	SysToolInterrupted:        "You were interrupted after executing a tool. Please retry with caution to avoid repeating the tool.",
	SysHourlyBudgetExceeded:   "Hourly budget exceeded. Please try again later.",
	SysTimeoutError:           "Network request timed out or the LLM is overloaded. Please try again.",
	SysImageInputNotSupported: "This agent's current model does not support image input. Please switch to an image-capable model or send text instead.",
	SysAudioInputNotSupported: "This agent's current model does not support audio input. Please switch to an audio-capable model or send text instead.",
	SysVideoInputNotSupported: "This agent's current model does not support video input. Please switch to a video-capable model or send text instead.",
	SysFileInputNotSupported:  "This agent's current model does not support file input. Please switch to a file-capable model or send text instead.",
	SysThreadBusy:             "The agent is still working on the previous message in this conversation. Please wait for it to finish.",
	SysAgentArchived:          "This agent has been archived and no longer responds.",
	SysBYOKKeyMissing:         "This agent's model runs on your team's own API key (BYOK), which has been removed. Add the key again on the BYOK page or switch the agent to another model.",
	SysBYOKKeyRefused:         "The model provider refused the request on your team's own API key (BYOK): the key may be invalid, out of credit, rate-limited or over its plan limits, or not allowed to use this model. Check the key on the BYOK page and your account with the provider.",
}

// Settings caches app settings in memory for a short TTL. Readers never
// wait on the database: they read the current snapshot, and an expired one
// is refreshed by the first reader to notice (others keep the old one).
// Until the first load completes, readers wait for it so they do not serve
// defaults over configured values.
type Settings struct {
	db  *gorm.DB
	ttl time.Duration

	snap       atomic.Pointer[settingsSnapshot]
	refreshing atomic.Bool
	first      sync.Mutex
}

type settingsSnapshot struct {
	loadedAt  time.Time
	payment   PaymentSettings
	errorText map[SystemMessageType]string
}

// NewSettings returns a cache over the app_settings table.
func NewSettings(db *gorm.DB) *Settings {
	return &Settings{db: db, ttl: 3 * time.Minute}
}

func (s *Settings) get(ctx context.Context) *settingsSnapshot {
	if cur := s.snap.Load(); cur != nil {
		if time.Since(cur.loadedAt) >= s.ttl && s.refreshing.CompareAndSwap(false, true) {
			go func() {
				defer s.refreshing.Store(false)
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				s.refresh(ctx, cur)
			}()
		}
		return cur
	}
	s.first.Lock()
	defer s.first.Unlock()
	if cur := s.snap.Load(); cur != nil {
		return cur
	}
	return s.refresh(ctx, nil)
}

// refresh loads the settings. On a database error it keeps prev (or
// defaults when there is none) and stamps the time, so a down database is
// retried once per TTL rather than on every read.
func (s *Settings) refresh(ctx context.Context, prev *settingsSnapshot) *settingsSnapshot {
	next := &settingsSnapshot{loadedAt: time.Now(), payment: DefaultPaymentSettings(), errorText: map[SystemMessageType]string{}}
	var rows []AppSetting
	if err := s.db.WithContext(ctx).Where("key IN ?", []string{"payment", "errors"}).Find(&rows).Error; err != nil {
		if prev != nil {
			next.payment, next.errorText = prev.payment, prev.errorText
		}
		s.snap.Store(next)
		return next
	}
	for _, r := range rows {
		switch r.Key {
		case "payment":
			_ = json.Unmarshal(r.Value, &next.payment)
		case "errors":
			var m map[SystemMessageType]string
			if json.Unmarshal(r.Value, &m) == nil {
				next.errorText = m
			}
		}
	}
	if next.payment.CreditPerUSDC.IsZero() {
		next.payment.CreditPerUSDC = decimal.NewFromInt(1000)
	}
	s.snap.Store(next)
	return next
}

// Payment returns the payment settings.
func (s *Settings) Payment(ctx context.Context) PaymentSettings {
	return s.get(ctx).payment
}

// ErrorMessage returns the user-facing text for a system message type.
func (s *Settings) ErrorMessage(ctx context.Context, t SystemMessageType) string {
	if msg, ok := s.get(ctx).errorText[t]; ok && msg != "" {
		return msg
	}
	if msg, ok := defaultErrorMessages[t]; ok {
		return msg
	}
	return defaultErrorMessages[SysAgentInternalError]
}
