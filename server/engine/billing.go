package engine

import (
	"context"

	"github.com/shopspring/decimal"
	"go.uber.org/zap"

	"github.com/crestalnetwork/intentkit/server/llm"
	"github.com/crestalnetwork/intentkit/server/models"
	"github.com/crestalnetwork/intentkit/server/tool"
)

// Usage is the normalized token usage of one model call. InputTokens
// includes the cached part.
type Usage = llm.Usage

// Charge is the result of billing one item.
type Charge struct {
	EventID string
	Amount  decimal.Decimal
}

// BillingRun identifies who pays for a run and on which agent.
type BillingRun struct {
	Agent          *models.Agent
	Payer          string // team billed; "" when none
	UserID         string
	StartMessageID string
}

// Billing charges agent runs. Implementations must be safe for concurrent
// use; a failed charge is logged by the engine and never fails the run.
type Billing interface {
	// Precheck rejects a run before it starts (budget, balance); it returns
	// the system message type to report, or "" to proceed.
	Precheck(ctx context.Context, run BillingRun) (models.SystemMessageType, error)
	// ChargeModel bills one model call recorded on messageID.
	ChargeModel(ctx context.Context, run BillingRun, model *llm.ModelInfo, usage Usage, messageID string) (*Charge, error)
	// ChargeTool bills one successful tool call. costUSD, when set, is the
	// metered provider cost replacing the flat price.
	ChargeTool(ctx context.Context, run BillingRun, toolName, toolCallID, messageID string, price decimal.Decimal, costUSD *decimal.Decimal) (*Charge, error)
	// ChargeInternalLLM bills an LLM call made outside the agent's own
	// turns: by a tool, or by the engine compacting the context.
	ChargeInternalLLM(ctx context.Context, run BillingRun, model *llm.ModelInfo, usage Usage, item InternalCharge) error
}

// InternalCharge describes what an internal LLM call was for.
type InternalCharge struct {
	// ToolName and ToolCallID identify the calling tool; empty for
	// compaction.
	ToolName   string
	ToolCallID string
	// Compaction marks context summarization (billed as memory upkeep).
	Compaction bool
}

// NoBilling records nothing; used when billing is not wired (tests, local
// development without the credit ledger).
type NoBilling struct{}

// Precheck implements Billing.
func (NoBilling) Precheck(context.Context, BillingRun) (models.SystemMessageType, error) {
	return "", nil
}

// ChargeModel implements Billing.
func (NoBilling) ChargeModel(context.Context, BillingRun, *llm.ModelInfo, Usage, string) (*Charge, error) {
	return nil, nil
}

// ChargeTool implements Billing.
func (NoBilling) ChargeTool(context.Context, BillingRun, string, string, string, decimal.Decimal, *decimal.Decimal) (*Charge, error) {
	return nil, nil
}

// ChargeInternalLLM implements Billing.
func (NoBilling) ChargeInternalLLM(context.Context, BillingRun, *llm.ModelInfo, Usage, InternalCharge) error {
	return nil
}

// internalCharger bills LLM calls tools make on their own. It holds only
// what billing needs, so a scope that outlives its run (a background tool
// task) does not keep the run's history alive.
type internalCharger struct {
	billing Billing
	run     BillingRun
	log     *zap.Logger
}

func (c *internalCharger) charge(ctx context.Context, m *llm.ModelInfo, u llm.Usage) {
	var item InternalCharge
	if call, ok := tool.CallFrom(ctx); ok {
		item.ToolName, item.ToolCallID = call.Name, call.ID
	}
	if err := c.billing.ChargeInternalLLM(ctx, c.run, m, u, item); err != nil {
		c.log.Error("charge internal llm", zap.Error(err))
	}
}
