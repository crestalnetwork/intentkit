package credit

import (
	"context"
	"errors"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/shopspring/decimal"
	"go.uber.org/zap"

	"github.com/crestalnetwork/intentkit/server/engine"
	"github.com/crestalnetwork/intentkit/server/llm"
	"github.com/crestalnetwork/intentkit/server/models"
	"github.com/crestalnetwork/intentkit/server/tool"
)

// budgetKeyPrefix is shared with the Python service, so both count the
// same hourly window while they run side by side.
const budgetKeyPrefix = "intentkit:budget:hourly"

// Billing bills agent runs on the credit ledger. It implements
// engine.Billing and is safe for concurrent use.
//
// The hourly budget caps the base LLM spend of a paying team per UTC hour
// (Redis counter, independent of payment being enabled); the balance check
// and all charges apply only with payment enabled.
type Billing struct {
	ledger *Ledger
	redis  *redis.Client
	budget *decimal.Decimal
	log    *zap.Logger
}

var _ engine.Billing = (*Billing)(nil)

// New returns the billing of env. Without Redis the hourly budget is not
// enforced.
func New(env *tool.Env) *Billing {
	log := env.Log
	if log == nil {
		log = zap.NewNop()
	}
	// Validated when the config was loaded.
	budget, _ := env.Config.HourlyBudgetDecimal()
	return &Billing{
		ledger: NewLedger(env.DB, env.Settings, env.Config.PaymentEnabled),
		redis:  env.Redis,
		budget: budget,
		log:    log.Named("billing"),
	}
}

// Ledger returns the ledger for account operations.
func (b *Billing) Ledger() *Ledger { return b.ledger }

// Precheck implements engine.Billing: the hourly budget first (not for an
// agent on a BYOK model, which spends no budget), then (with payment
// enabled) the payer's balance, which tools
// still draw on. A positive balance allows the run; it may go negative
// during the run.
func (b *Billing) Precheck(ctx context.Context, run engine.BillingRun) (models.SystemMessageType, error) {
	if run.Payer == "" {
		return "", nil
	}
	byok := run.Agent != nil && llm.IsBYOK(run.Agent.Model)
	if !byok && b.budgetExceeded(ctx, run.Payer) {
		return models.SysHourlyBudgetExceeded, nil
	}
	if !b.ledger.paymentEnabled {
		return "", nil
	}
	acct, err := b.ledger.Account(ctx, models.OwnerTeam, run.Payer)
	if err != nil {
		return "", err
	}
	if !acct.Balance().IsPositive() {
		return models.SysInsufficientBalance, nil
	}
	return "", nil
}

// ChargeModel implements engine.Billing. The base LLM amount counts toward
// the hourly budget even with payment disabled; a replayed message counts
// once. A BYOK model runs on the team's own key: its provider bills it, so
// it costs neither credits nor budget and is recorded as BYOK usage.
func (b *Billing) ChargeModel(ctx context.Context, run engine.BillingRun, model *llm.ModelInfo, usage engine.Usage, messageID string) (*engine.Charge, error) {
	if model != nil && model.BYOK != "" {
		return nil, b.recordBYOK(ctx, run, model, usage, messageID)
	}
	paying := b.ledger.paymentEnabled
	if run.Payer == "" || model == nil || (!paying && !b.budgetEnabled()) {
		return nil, nil
	}
	amount := modelCost(model, b.creditPerUSDC(ctx), usage)
	if !paying {
		b.addToBudget(ctx, run.Payer, amount)
		return nil, nil
	}
	x := b.expense(ExpenseMessage, run, amount)
	x.UpstreamTxID = messageID
	x.MessageID = messageID
	if run.Agent != nil {
		x.Model = run.Agent.Model
	}
	c, recorded, err := b.charge(ctx, x)
	if recorded {
		b.addToBudget(ctx, run.Payer, amount)
	}
	return c, err
}

// recordBYOK records a BYOK model call for the key's team (the agent's:
// only its team runs it), priced at the catalog's list price.
func (b *Billing) recordBYOK(ctx context.Context, run engine.BillingRun, model *llm.ModelInfo, usage engine.Usage, messageID string) error {
	if run.Agent == nil || run.Agent.TeamID == nil {
		return nil
	}
	return models.RecordBYOKUsage(ctx, b.ledger.db, &models.BYOKUsage{
		MessageID: messageID, TeamID: *run.Agent.TeamID, AgentID: run.Agent.ID,
		Provider: string(model.BYOK), Model: model.ID,
		InputTokens: usage.InputTokens, CachedInputTokens: usage.CachedInputTokens, OutputTokens: usage.OutputTokens,
		CostUSD: model.CostUSD(usage.InputTokens, usage.OutputTokens, usage.CachedInputTokens),
	})
}

// ChargeTool implements engine.Billing: the flat price in credits, or the
// metered provider cost converted from USD; fees apply on top either way.
func (b *Billing) ChargeTool(ctx context.Context, run engine.BillingRun, toolName, toolCallID, messageID string, price decimal.Decimal, costUSD *decimal.Decimal) (*engine.Charge, error) {
	if run.Payer == "" || !b.ledger.paymentEnabled {
		return nil, nil
	}
	amount := price
	if costUSD != nil {
		amount = usdToCredits(*costUSD, b.creditPerUSDC(ctx))
	}
	x := b.expense(ExpenseTool, run, amount)
	x.UpstreamTxID = messageID + "_" + toolCallID
	x.MessageID = messageID
	x.ToolCallID = toolCallID
	x.ToolName = toolName
	c, _, err := b.charge(ctx, x)
	return c, err
}

// ChargeInternalLLM implements engine.Billing: a tool call charge priced
// by the tokens. A zero cost records nothing. The call has no stable id,
// so it is not idempotent.
func (b *Billing) ChargeInternalLLM(ctx context.Context, run engine.BillingRun, model *llm.ModelInfo, usage engine.Usage, item engine.InternalCharge) error {
	if run.Payer == "" || !b.ledger.paymentEnabled || model == nil {
		return nil
	}
	amount := modelCost(model, b.creditPerUSDC(ctx), usage)
	if !amount.IsPositive() {
		return nil
	}
	kind := ExpenseTool
	if item.Compaction {
		kind = ExpenseMemory
	}
	x := b.expense(kind, run, amount)
	// A tool may make several LLM calls, so the id only needs to be unique.
	x.UpstreamTxID = run.StartMessageID + "_" + item.ToolCallID + "_llm_" + models.NewID()
	x.ToolName, x.ToolCallID = item.ToolName, item.ToolCallID
	x.Model = model.ID
	_, _, err := b.charge(ctx, x)
	return err
}

func (b *Billing) expense(kind ExpenseKind, run engine.BillingRun, amount decimal.Decimal) Expense {
	return Expense{
		Kind:           kind,
		TeamID:         run.Payer,
		Agent:          run.Agent,
		UserID:         run.UserID,
		UpstreamType:   models.UpstreamExecutor,
		StartMessageID: run.StartMessageID,
		Amount:         amount,
	}
}

// charge posts x and reports whether it was recorded now; a replayed item
// returns its recorded charge.
func (b *Billing) charge(ctx context.Context, x Expense) (*engine.Charge, bool, error) {
	e, err := b.ledger.Expense(ctx, x)
	recorded := err == nil
	if errors.Is(err, ErrDuplicate) {
		e, err = b.ledger.EventByUpstream(ctx, x.UpstreamType, x.UpstreamTxID)
	}
	if err != nil {
		return nil, false, err
	}
	return &engine.Charge{EventID: e.ID, Amount: e.TotalAmount}, recorded, nil
}

func (b *Billing) creditPerUSDC(ctx context.Context) decimal.Decimal {
	return q4(b.ledger.settings.Payment(ctx).CreditPerUSDC)
}

// modelCost is the credit price of a model call. Each token class is
// converted and rounded on its own, as in Python's calculate_cost; cached
// tokens are part of the input and are capped at it.
func modelCost(m *llm.ModelInfo, creditPerUSDC decimal.Decimal, u engine.Usage) decimal.Decimal {
	in := max(u.InputTokens, 0)
	out := max(u.OutputTokens, 0)
	cached := min(max(u.CachedInputTokens, 0), in)
	cachedPrice := m.InputPrice
	if m.CachedInputPrice != nil {
		cachedPrice = *m.CachedInputPrice
	}
	part := func(tokens int64, pricePerMillion decimal.Decimal) decimal.Decimal {
		return q4(creditPerUSDC.Mul(decimal.NewFromInt(tokens)).Mul(pricePerMillion).Shift(-6))
	}
	return q4(part(in-cached, m.InputPrice).Add(part(cached, cachedPrice)).Add(part(out, m.OutputPrice)))
}

// usdToCredits converts a provider cost in USD to credits.
func usdToCredits(usd, creditPerUSDC decimal.Decimal) decimal.Decimal {
	return q4(creditPerUSDC.Mul(usd))
}

func (b *Billing) budgetEnabled() bool { return b.budget != nil && b.redis != nil }

func budgetKey(payer string, now time.Time) string {
	return budgetKeyPrefix + ":base_llm:" + payer + ":" + now.UTC().Format("2006010215")
}

// budgetExceeded reports whether the payer's base LLM spend this hour is
// over the budget. Redis errors fail open.
func (b *Billing) budgetExceeded(ctx context.Context, payer string) bool {
	if !b.budgetEnabled() {
		return false
	}
	v, err := b.redis.Get(ctx, budgetKey(payer, time.Now())).Result()
	if errors.Is(err, redis.Nil) {
		return false
	}
	if err != nil {
		b.log.Warn("read hourly budget", zap.String("payer", payer), zap.Error(err))
		return false
	}
	total, err := decimal.NewFromString(v)
	if err != nil {
		return false
	}
	return total.GreaterThan(*b.budget)
}

// addToBudget adds amount to the payer's counter of the current hour; the
// key expires at the end of the hour. Redis errors are logged and ignored.
func (b *Billing) addToBudget(ctx context.Context, payer string, amount decimal.Decimal) {
	if !b.budgetEnabled() {
		return
	}
	now := time.Now().UTC()
	key := budgetKey(payer, now)
	pipe := b.redis.TxPipeline()
	pipe.IncrByFloat(ctx, key, amount.InexactFloat64())
	pipe.ExpireAt(ctx, key, now.Truncate(time.Hour).Add(time.Hour))
	if _, err := pipe.Exec(ctx); err != nil {
		b.log.Warn("add to hourly budget", zap.String("payer", payer), zap.Error(err))
	}
}
