package models

import (
	"context"
	"strings"
	"time"

	"github.com/shopspring/decimal"
	"gorm.io/gorm"
)

// OwnerType is the kind of owner of a credit account.
type OwnerType string

// Credit account owner types.
const (
	OwnerUser     OwnerType = "user"
	OwnerAgent    OwnerType = "agent"
	OwnerTeam     OwnerType = "team"
	OwnerPlatform OwnerType = "platform"
)

// CreditType names a credit bucket. The values are the credit_accounts
// column names; do not change them.
type CreditType string

// Credit types, in the order an expense consumes them.
const (
	CreditFree      CreditType = "free_credits"
	CreditReward    CreditType = "reward_credits"
	CreditPermanent CreditType = "credits"
)

// EventType classifies a credit event.
type EventType string

// Credit event types.
const (
	EventMemory        EventType = "memory"
	EventMessage       EventType = "message"
	EventToolCall      EventType = "tool_call"
	EventMedia         EventType = "media"
	EventKnowledgeBase EventType = "knowledge_base"
	EventRecharge      EventType = "recharge"
	EventRefund        EventType = "refund"
	EventAdjustment    EventType = "adjustment"
	EventRefill        EventType = "refill"
	EventWithdraw      EventType = "withdraw"
	EventReward        EventType = "reward"
	EventEventReward   EventType = "event_reward"
	EventRechargeBonus EventType = "recharge_bonus"
	EventPlanCredit    EventType = "plan_credit"
)

// IsReward reports whether t is one of the reward event types.
func (t EventType) IsReward() bool {
	return t == EventReward || t == EventEventReward || t == EventRechargeBonus
}

// UpstreamType is the source of a credit event; with the upstream
// transaction id it is unique per event (idempotency key).
type UpstreamType string

// Upstream types.
const (
	UpstreamAPI         UpstreamType = "api"
	UpstreamScheduler   UpstreamType = "scheduler"
	UpstreamExecutor    UpstreamType = "executor"
	UpstreamInitializer UpstreamType = "initializer"
)

// Direction is the flow of credits relative to the event's account.
type Direction string

// Directions.
const (
	DirectionIncome  Direction = "income"
	DirectionExpense Direction = "expense"
)

// TransactionType classifies a credit transaction (one leg of an event).
type TransactionType string

// Transaction types. The reward ones share their values with EventType.
const (
	TxPay                  TransactionType = "pay"
	TxReceiveBaseLLM       TransactionType = "receive_base_llm"
	TxReceiveBaseTool      TransactionType = "receive_base_tool"
	TxReceiveBaseMemory    TransactionType = "receive_base_memory"
	TxReceiveBaseMedia     TransactionType = "receive_base_media"
	TxReceiveBaseKnowledge TransactionType = "receive_base_knowledge"
	TxReceiveFeeDev        TransactionType = "receive_fee_dev"
	TxReceiveFeePlatform   TransactionType = "receive_fee_platform"
	TxRecharge             TransactionType = "recharge"
	TxRefund               TransactionType = "refund"
	TxAdjustment           TransactionType = "adjustment"
	TxRefill               TransactionType = "refill"
	TxReward               TransactionType = "reward"
	TxEventReward          TransactionType = "event_reward"
	TxRechargeBonus        TransactionType = "recharge_bonus"
	TxPlanCredit           TransactionType = "plan_credit"
)

// CreditDebit is the side of a transaction on its account.
type CreditDebit string

// Transaction sides.
const (
	EntryCredit CreditDebit = "credit"
	EntryDebit  CreditDebit = "debit"
)

// Platform virtual accounts. Their account id equals their owner id; they
// make every event balance (double entry).
const (
	PlatformAccountRecharge   = "platform_recharge"
	PlatformAccountRefill     = "platform_refill"
	PlatformAccountAdjustment = "platform_adjustment"
	PlatformAccountReward     = "platform_reward"
	PlatformAccountRefund     = "platform_refund"
	PlatformAccountMessage    = "platform_message"
	PlatformAccountTool       = "platform_tool"
	PlatformAccountMemory     = "platform_memory"
	PlatformAccountMedia      = "platform_media"
	PlatformAccountKnowledge  = "platform_knowledge"
	PlatformAccountFee        = "platform_fee"
	PlatformAccountDev        = "platform_dev"
	PlatformAccountPlanCredit = "platform_plan_credit"
)

// AvatarGenerationBasePrice is the credit price of one avatar generation
// before the platform fee (an anti-abuse floor).
var AvatarGenerationBasePrice = decimal.NewFromInt(5)

// CreditAccount maps the credit_accounts table. Balances are numeric(22,4).
type CreditAccount struct {
	ID        string    `gorm:"primaryKey" json:"id"`
	OwnerType OwnerType `json:"owner_type"`
	OwnerID   string    `json:"owner_id"`
	// FreeQuota caps the daily free credits; RefillAmount is added daily
	// up to the quota.
	FreeQuota     decimal.Decimal `json:"free_quota"`
	RefillAmount  decimal.Decimal `json:"refill_amount"`
	FreeCredits   decimal.Decimal `json:"free_credits"`
	RewardCredits decimal.Decimal `json:"reward_credits"`
	// Credits are the permanent (purchased) credits.
	Credits     decimal.Decimal `json:"credits"`
	IncomeAt    *time.Time      `json:"income_at"`
	ExpenseAt   *time.Time      `json:"expense_at"`
	LastEventID *string         `json:"last_event_id"`

	TotalIncome           decimal.Decimal `json:"total_income"`
	TotalFreeIncome       decimal.Decimal `json:"total_free_income"`
	TotalRewardIncome     decimal.Decimal `json:"total_reward_income"`
	TotalPermanentIncome  decimal.Decimal `json:"total_permanent_income"`
	TotalExpense          decimal.Decimal `json:"total_expense"`
	TotalFreeExpense      decimal.Decimal `json:"total_free_expense"`
	TotalRewardExpense    decimal.Decimal `json:"total_reward_expense"`
	TotalPermanentExpense decimal.Decimal `json:"total_permanent_expense"`

	CreatedAt time.Time `gorm:"autoCreateTime:false;default:now()" json:"created_at"`
	UpdatedAt time.Time `gorm:"autoUpdateTime:false;default:now()" json:"updated_at"`
}

// TableName implements gorm's Tabler.
func (CreditAccount) TableName() string { return "credit_accounts" }

// Balance is the spendable total of all credit types.
func (a *CreditAccount) Balance() decimal.Decimal {
	return a.FreeCredits.Add(a.RewardCredits).Add(a.Credits)
}

// GetCreditAccount loads the account of an owner. Legacy rows may hold
// duplicates per owner; the oldest one is the owner's account.
func GetCreditAccount(ctx context.Context, db *gorm.DB, ownerType OwnerType, ownerID string) (*CreditAccount, error) {
	var a CreditAccount
	err := db.WithContext(ctx).Where("owner_type = ? AND owner_id = ?", ownerType, ownerID).
		Order("created_at, id").Take(&a).Error
	if err != nil {
		return nil, notFound(err)
	}
	return &a, nil
}

// CreditEvent maps the credit_events table: one business event (a message,
// a tool call, a recharge, ...) with its full amount breakdown. Nullable
// numeric columns are pointers.
type CreditEvent struct {
	ID                 string           `gorm:"primaryKey" json:"id"`
	AccountID          string           `json:"account_id"`
	EventType          EventType        `json:"event_type"`
	UserID             *string          `json:"user_id"`
	TeamID             *string          `json:"team_id"`
	UpstreamType       UpstreamType     `json:"upstream_type"`
	UpstreamTxID       string           `json:"upstream_tx_id"`
	AgentID            *string          `json:"agent_id"`
	AgentWalletAddress *string          `json:"agent_wallet_address"`
	StartMessageID     *string          `json:"start_message_id"`
	MessageID          *string          `json:"message_id"`
	Model              *string          `json:"model"`
	ToolCallID         *string          `json:"tool_call_id"`
	ToolName           *string          `json:"tool_name"`
	Direction          Direction        `json:"direction"`
	TotalAmount        decimal.Decimal  `json:"total_amount"`
	CreditType         CreditType       `json:"credit_type"`
	CreditTypes        StringArray      `json:"credit_types"`
	BalanceAfter       *decimal.Decimal `json:"balance_after"`

	BaseAmount          decimal.Decimal  `json:"base_amount"`
	BaseDiscountAmount  *decimal.Decimal `json:"base_discount_amount"`
	BaseOriginalAmount  *decimal.Decimal `json:"base_original_amount"`
	BaseLLMAmount       *decimal.Decimal `gorm:"column:base_llm_amount" json:"base_llm_amount"`
	BaseToolAmount      *decimal.Decimal `json:"base_tool_amount"`
	BaseFreeAmount      *decimal.Decimal `json:"base_free_amount"`
	BaseRewardAmount    *decimal.Decimal `json:"base_reward_amount"`
	BasePermanentAmount *decimal.Decimal `json:"base_permanent_amount"`

	FeePlatformAmount          *decimal.Decimal `json:"fee_platform_amount"`
	FeePlatformFreeAmount      *decimal.Decimal `json:"fee_platform_free_amount"`
	FeePlatformRewardAmount    *decimal.Decimal `json:"fee_platform_reward_amount"`
	FeePlatformPermanentAmount *decimal.Decimal `json:"fee_platform_permanent_amount"`

	FeeDevAccount         *string          `json:"fee_dev_account"`
	FeeDevAmount          *decimal.Decimal `json:"fee_dev_amount"`
	FeeDevFreeAmount      *decimal.Decimal `json:"fee_dev_free_amount"`
	FeeDevRewardAmount    *decimal.Decimal `json:"fee_dev_reward_amount"`
	FeeDevPermanentAmount *decimal.Decimal `json:"fee_dev_permanent_amount"`

	FreeAmount      *decimal.Decimal `json:"free_amount"`
	RewardAmount    *decimal.Decimal `json:"reward_amount"`
	PermanentAmount *decimal.Decimal `json:"permanent_amount"`
	Note            *string          `json:"note"`
	CreatedAt       time.Time        `gorm:"autoCreateTime:false;default:now()" json:"created_at"`
}

// TableName implements gorm's Tabler.
func (CreditEvent) TableName() string { return "credit_events" }

// GetCreditEvent loads an event by id.
func GetCreditEvent(ctx context.Context, db *gorm.DB, id string) (*CreditEvent, error) {
	return takeCreditEvent(db.WithContext(ctx).Where("id = ?", id))
}

// GetCreditEventByUpstream loads the event of an upstream transaction id;
// upstreamType "" matches any type.
func GetCreditEventByUpstream(ctx context.Context, db *gorm.DB, upstreamType UpstreamType, upstreamTxID string) (*CreditEvent, error) {
	q := db.WithContext(ctx).Where("upstream_tx_id = ?", upstreamTxID)
	if upstreamType != "" {
		q = q.Where("upstream_type = ?", upstreamType)
	}
	return takeCreditEvent(q)
}

func takeCreditEvent(q *gorm.DB) (*CreditEvent, error) {
	var e CreditEvent
	if err := q.Take(&e).Error; err != nil {
		return nil, notFound(err)
	}
	return &e, nil
}

// CreditTransaction maps the credit_transactions table: one leg of an
// event on one account. The legs of an event balance: debits equal credits.
type CreditTransaction struct {
	ID              string          `gorm:"primaryKey" json:"id"`
	AccountID       string          `json:"account_id"`
	EventID         string          `json:"event_id"`
	TxType          TransactionType `json:"tx_type"`
	CreditDebit     CreditDebit     `json:"credit_debit"`
	ChangeAmount    decimal.Decimal `json:"change_amount"`
	FreeAmount      decimal.Decimal `json:"free_amount"`
	RewardAmount    decimal.Decimal `json:"reward_amount"`
	PermanentAmount decimal.Decimal `json:"permanent_amount"`
	CreditType      CreditType      `json:"credit_type"`
	CreatedAt       time.Time       `gorm:"autoCreateTime:false;default:now()" json:"created_at"`
}

// TableName implements gorm's Tabler.
func (CreditTransaction) TableName() string { return "credit_transactions" }

// Team plans.
const (
	PlanNone = "none"
	PlanFree = "free"
	PlanPro  = "pro"
	PlanMax  = "max"
)

// PlanConfig is the credit allowance and pricing of a team plan.
type PlanConfig struct {
	Name                    string
	Description             string
	FreeQuota               decimal.Decimal
	RefillAmount            decimal.Decimal
	MonthlyPermanentCredits decimal.Decimal
	Seats                   int
	MonthPriceCents         int
	YearPriceCents          int
}

// PlanConfigs defines seat limits, quotas, refills and monthly credits for
// each team plan.
var PlanConfigs = map[string]PlanConfig{
	PlanNone: {
		Name:        "No Plan",
		Description: "No active plan.",
		Seats:       1,
	},
	PlanFree: {
		Name:         "Free",
		Description:  "Basic plan with limited credits. Refills 10 credits/day. No monthly permanent credits.",
		FreeQuota:    decimal.NewFromInt(50),
		RefillAmount: decimal.NewFromInt(10),
		Seats:        1,
	},
	PlanPro: {
		Name:                    "Pro",
		Description:             "Professional plan with enhanced credits. Refills 500 credits/day. 10,000 permanent credits/month.",
		FreeQuota:               decimal.NewFromInt(1000),
		RefillAmount:            decimal.NewFromInt(500),
		MonthlyPermanentCredits: decimal.NewFromInt(10000),
		Seats:                   3,
		MonthPriceCents:         1900,
		YearPriceCents:          19000,
	},
	PlanMax: {
		Name:                    "Max",
		Description:             "Maximum plan with full credits. Refills 5,000 credits/day. 100,000 permanent credits/month.",
		FreeQuota:               decimal.NewFromInt(10000),
		RefillAmount:            decimal.NewFromInt(5000),
		MonthlyPermanentCredits: decimal.NewFromInt(100000),
		Seats:                   15,
		MonthPriceCents:         19900,
		YearPriceCents:          199000,
	},
}

// NormalizePlan maps a stored plan value to a known plan; legacy rows hold
// "TeamPlan.PRO" style values, unknown values map to PlanNone.
func NormalizePlan(plan string) string {
	if rest, ok := strings.CutPrefix(plan, "TeamPlan."); ok {
		plan = strings.ToLower(rest)
	}
	if _, ok := PlanConfigs[plan]; ok {
		return plan
	}
	return PlanNone
}

// PlanConfigFor returns the config of a stored plan value.
func PlanConfigFor(plan string) PlanConfig {
	return PlanConfigs[NormalizePlan(plan)]
}
