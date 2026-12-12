package credit

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"
	"gorm.io/gorm"

	"github.com/crestalnetwork/intentkit/server/config"
	"github.com/crestalnetwork/intentkit/server/engine"
	"github.com/crestalnetwork/intentkit/server/internal/testdb"
	"github.com/crestalnetwork/intentkit/server/llm"
	"github.com/crestalnetwork/intentkit/server/models"
	"github.com/crestalnetwork/intentkit/server/tool"
)

func d(s string) decimal.Decimal { return decimal.RequireFromString(s) }

// requireDec compares decimals by value.
func requireDec(t *testing.T, want string, got decimal.Decimal, msg ...any) {
	t.Helper()
	require.Truef(t, d(want).Equal(got), "want %s, got %s %v", want, got, msg)
}

func requireDecPtr(t *testing.T, want string, got *decimal.Decimal, msg ...any) {
	t.Helper()
	require.NotNil(t, got, msg...)
	requireDec(t, want, *got, msg...)
}

var testModel = &llm.ModelInfo{
	ID:               "test-model",
	InputPrice:       d("2.5"),
	CachedInputPrice: new(d("0.25")),
	OutputPrice:      d("10"),
}

type fixture struct {
	db *gorm.DB
	b  *Billing
	l  *Ledger
}

// newFixture opens a test database with a platform fee of 12.5% and
// payment enabled unless disabled.
func newFixture(t *testing.T, payment bool, opts ...func(*config.Config, *tool.Env)) *fixture {
	t.Helper()
	db := testdb.New(t)
	require.NoError(t, db.Exec(`INSERT INTO app_settings (key, value) VALUES ('payment', ?::jsonb)`,
		`{"credit_per_usdc": 1000, "fee_platform_percentage": 12.5}`).Error)
	cfg := &config.Config{PaymentEnabled: payment}
	env := &tool.Env{Config: cfg, DB: db, Settings: models.NewSettings(db), Log: zaptest.NewLogger(t)}
	for _, o := range opts {
		o(cfg, env)
	}
	b := New(env)
	return &fixture{db: db, b: b, l: b.Ledger()}
}

func (f *fixture) team(t *testing.T, id, plan string) {
	t.Helper()
	require.NoError(t, f.db.Create(&models.Team{ID: id, Name: id, Plan: plan}).Error)
}

func (f *fixture) agent(t *testing.T, id, teamID, owner string) *models.Agent {
	t.Helper()
	a := &models.Agent{ID: id, Model: "test-model", TeamID: &teamID, Owner: &owner,
		CreatedAt: time.Now(), UpdatedAt: time.Now()}
	require.NoError(t, f.db.Create(a).Error)
	return a
}

func (f *fixture) account(t *testing.T, typ models.OwnerType, id string) *models.CreditAccount {
	t.Helper()
	a, err := f.l.FindAccount(context.Background(), typ, id)
	require.NoError(t, err)
	return a
}

// requireBalanced checks the double-entry invariants: every event's debit
// legs equal its credit legs, and all balances together sum to zero (true
// unless a fee allocation leaves a negative base part, which is not
// credited, as in Python).
func (f *fixture) requireBalanced(t *testing.T) {
	t.Helper()
	var unbalanced int64
	require.NoError(t, f.db.Raw(`SELECT count(*) FROM (
		SELECT event_id FROM credit_transactions GROUP BY event_id
		HAVING sum(CASE WHEN credit_debit = 'debit' THEN change_amount ELSE -change_amount END) <> 0
	) x`).Scan(&unbalanced).Error)
	assert.Zero(t, unbalanced, "events with unbalanced legs")
	var total decimal.Decimal
	require.NoError(t, f.db.Raw(`SELECT COALESCE(sum(free_credits + reward_credits + credits), 0) FROM credit_accounts`).Scan(&total).Error)
	requireDec(t, "0", total, "sum of all balances")
}

func run(agent *models.Agent, payer string) engine.BillingRun {
	return engine.BillingRun{Agent: agent, Payer: payer, UserID: "u1", StartMessageID: "start-" + payer}
}

func TestModelCost(t *testing.T) {
	cpu := d("1000")
	// Each token class is rounded on its own: 25 + 0.58625→0.5863 + 6.78.
	requireDec(t, "32.3663", modelCost(testModel, cpu, engine.Usage{InputTokens: 12345, OutputTokens: 678, CachedInputTokens: 2345}))
	cheap := &llm.ModelInfo{InputPrice: d("0.075"), OutputPrice: d("0.3")}
	requireDec(t, "0.0014", modelCost(cheap, cpu, engine.Usage{InputTokens: 7, OutputTokens: 3}))
	// Cached tokens are capped at the input.
	requireDec(t, "0.0003", modelCost(testModel, cpu, engine.Usage{InputTokens: 1, CachedInputTokens: 5}))
	requireDec(t, "1.2346", usdToCredits(d("0.00123456"), cpu))
}

func TestAddMonth(t *testing.T) {
	utc := func(s string) time.Time {
		v, err := time.Parse(time.RFC3339, s)
		require.NoError(t, err)
		return v
	}
	cases := map[string]string{
		"2026-01-15T10:30:00Z": "2026-02-15T10:30:00Z",
		"2026-01-31T10:30:00Z": "2026-03-01T00:00:00Z",
		"2026-03-31T08:00:00Z": "2026-05-01T00:00:00Z",
		"2026-12-31T23:00:00Z": "2027-01-31T23:00:00Z",
		"2028-01-29T01:00:00Z": "2028-02-29T01:00:00Z",
	}
	for in, want := range cases {
		assert.Equal(t, utc(want), addMonth(utc(in)), in)
	}
	// Computed in UTC whatever the location of the input.
	cst := time.FixedZone("CST", 8*3600)
	assert.Equal(t, utc("2026-03-01T00:00:00Z"), addMonth(time.Date(2026, 2, 1, 7, 0, 0, 0, cst)))
}

// TestExpenseSplitParity checks a charge spanning all three credit types
// against values computed with the Python implementation.
func TestExpenseSplitParity(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t, true)
	f.team(t, "payer", models.PlanFree) // 50 free credits
	f.team(t, "owner-team", models.PlanNone)
	agent := f.agent(t, "agent1", "owner-team", "owner")
	_, err := f.l.Reward(ctx, "payer", d("3.3333"), "rw1", "", "")
	require.NoError(t, err)
	_, err = f.l.Recharge(ctx, "payer", d("1000"), "rc1", "first")
	require.NoError(t, err)

	charge, err := f.b.ChargeTool(ctx, run(agent, "payer"), "web_search", "call1", "msg1", d("60"), nil)
	require.NoError(t, err)
	require.NotNil(t, charge)
	requireDec(t, "67.5", charge.Amount)

	e, err := f.l.Event(ctx, charge.EventID)
	require.NoError(t, err)
	assert.Equal(t, models.EventToolCall, e.EventType)
	assert.Equal(t, "msg1_call1", e.UpstreamTxID)
	assert.Equal(t, models.CreditPermanent, e.CreditType)
	assert.Equal(t, models.StringArray{"free_credits", "reward_credits", "credits"}, e.CreditTypes)
	requireDecPtr(t, "50", e.FreeAmount)
	requireDecPtr(t, "3.3333", e.RewardAmount)
	requireDecPtr(t, "14.1667", e.PermanentAmount)
	requireDecPtr(t, "7.5", e.FeePlatformAmount)
	requireDecPtr(t, "5.5556", e.FeePlatformFreeAmount)
	requireDecPtr(t, "0.3704", e.FeePlatformRewardAmount)
	requireDecPtr(t, "1.5740", e.FeePlatformPermanentAmount)
	requireDecPtr(t, "44.4444", e.BaseFreeAmount)
	requireDecPtr(t, "2.9629", e.BaseRewardAmount)
	requireDecPtr(t, "12.5927", e.BasePermanentAmount)
	requireDecPtr(t, "60", e.BaseToolAmount)
	requireDecPtr(t, "0", e.BaseLLMAmount)
	requireDecPtr(t, "985.8333", e.BalanceAfter)
	assert.Equal(t, "web_search", *e.ToolName)
	assert.Equal(t, "start-payer", *e.StartMessageID)
	assert.Equal(t, "u1", *e.UserID)

	team := f.account(t, models.OwnerTeam, "payer")
	requireDec(t, "0", team.FreeCredits)
	requireDec(t, "0", team.RewardCredits)
	requireDec(t, "985.8333", team.Credits)
	requireDec(t, "67.5", team.TotalExpense)
	tool := f.account(t, models.OwnerPlatform, models.PlatformAccountTool)
	requireDec(t, "44.4444", tool.FreeCredits)
	requireDec(t, "2.9629", tool.RewardCredits)
	requireDec(t, "12.5927", tool.Credits)
	fee := f.account(t, models.OwnerPlatform, models.PlatformAccountFee)
	requireDec(t, "7.5", fee.Balance())
	_, err = f.l.FindAccount(ctx, models.OwnerAgent, "agent1")
	require.ErrorIs(t, err, models.ErrNotFound)

	txs, err := f.l.EventTransactions(ctx, e.ID)
	require.NoError(t, err)
	assert.Len(t, txs, 3, "pay, base, platform fee")
	f.requireBalanced(t)

	// The same pricing applies to the agent’s own team.
	_, err = f.l.Recharge(ctx, "owner-team", d("10"), "rc2", "")
	require.NoError(t, err)
	charge, err = f.b.ChargeTool(ctx, run(agent, "owner-team"), "web_search", "call2", "msg2", d("1"), nil)
	require.NoError(t, err)
	requireDec(t, "1.125", charge.Amount)
}

// TestFeeAllocationTie checks half-up rounding of an exact tie in the fee
// allocation (0.3333 * 1.0001 / 2.0002 = 0.16665).
func TestFeeAllocationTie(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t, true)
	require.NoError(t, f.db.Exec(`UPDATE app_settings SET value = '{"credit_per_usdc": 1000, "fee_platform_percentage": 100}' WHERE key = 'payment'`).Error)
	f.team(t, "t", models.PlanNone)
	_, err := f.l.Adjust(ctx, "t", models.CreditFree, d("0.3333"), "adj1", "test")
	require.NoError(t, err)
	_, err = f.l.Reward(ctx, "t", d("0.3333"), "rw1", "", models.EventRechargeBonus)
	require.NoError(t, err)
	_, err = f.l.Recharge(ctx, "t", d("10"), "rc1", "")
	require.NoError(t, err)

	e, err := f.l.Expense(ctx, Expense{Kind: ExpenseMessage, TeamID: "t", UpstreamType: models.UpstreamExecutor,
		UpstreamTxID: "m1", Amount: d("1.0001")})
	require.NoError(t, err)
	requireDec(t, "2.0002", e.TotalAmount)
	requireDecPtr(t, "0.1667", e.FeePlatformFreeAmount)
	requireDecPtr(t, "0.1667", e.FeePlatformRewardAmount)
	requireDecPtr(t, "0.6667", e.FeePlatformPermanentAmount)
	requireDecPtr(t, "0.1666", e.BaseFreeAmount)
	requireDecPtr(t, "1.0001", e.BaseLLMAmount)
	requireDecPtr(t, "0", e.BaseToolAmount)
	f.requireBalanced(t)
}

func TestPrecheck(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t, true)
	f.team(t, "broke", models.PlanNone)
	agent := f.agent(t, "a1", "other", "owner1")

	got, err := f.b.Precheck(ctx, run(agent, ""))
	require.NoError(t, err)
	assert.Empty(t, got, "nobody pays")

	got, err = f.b.Precheck(ctx, run(agent, "broke"))
	require.NoError(t, err)
	assert.Equal(t, models.SysInsufficientBalance, got)
	f.account(t, models.OwnerTeam, "broke") // created on first use

	_, err = f.l.Recharge(ctx, "broke", d("0.0001"), "rc1", "")
	require.NoError(t, err)
	got, err = f.b.Precheck(ctx, run(agent, "broke"))
	require.NoError(t, err)
	assert.Empty(t, got)

	// A new free-plan team starts with its free quota.
	f.team(t, "fresh", models.PlanFree)
	got, err = f.b.Precheck(ctx, run(agent, "fresh"))
	require.NoError(t, err)
	assert.Empty(t, got)
	fresh := f.account(t, models.OwnerTeam, "fresh")
	requireDec(t, "50", fresh.FreeCredits)
	requireDec(t, "10", fresh.RefillAmount)

	f.requireBalanced(t)
}

func TestPaymentDisabled(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t, false)
	agent := f.agent(t, "a1", "t", "o")
	got, err := f.b.Precheck(ctx, run(agent, "t"))
	require.NoError(t, err)
	assert.Empty(t, got)
	c, err := f.b.ChargeModel(ctx, run(agent, "t"), testModel, engine.Usage{InputTokens: 1000, OutputTokens: 1000}, "m1")
	require.NoError(t, err)
	assert.Nil(t, c)
	c, err = f.b.ChargeTool(ctx, run(agent, "t"), "x", "c1", "m1", d("5"), nil)
	require.NoError(t, err)
	assert.Nil(t, c)
	require.NoError(t, f.b.ChargeInternalLLM(ctx, run(agent, "t"), testModel, engine.Usage{InputTokens: 1000}, engine.InternalCharge{}))
	var n int64
	require.NoError(t, f.db.Model(&models.CreditAccount{}).Count(&n).Error)
	assert.Zero(t, n, "nothing touches the ledger")
}

func TestHourlyBudget(t *testing.T) {
	rdb := testdb.Redis(t)
	ctx := context.Background()
	payer := "budget-" + models.NewID()
	t.Cleanup(func() { rdb.Del(context.Background(), budgetKey(payer, time.Now())) })

	// Payment disabled: the budget still applies (as in Python) when the
	// engine names a payer.
	f := newFixture(t, false, func(c *config.Config, env *tool.Env) {
		c.HourlyBudget = "30"
		env.Redis = rdb
	})
	agent := f.agent(t, "a1", "t", "o")
	got, err := f.b.Precheck(ctx, run(agent, payer))
	require.NoError(t, err)
	assert.Empty(t, got)
	_, err = f.b.ChargeModel(ctx, run(agent, payer), testModel, engine.Usage{InputTokens: 12345, OutputTokens: 678, CachedInputTokens: 2345}, "m1")
	require.NoError(t, err)
	got, err = f.b.Precheck(ctx, run(agent, payer))
	require.NoError(t, err)
	assert.Equal(t, models.SysHourlyBudgetExceeded, got)
	byok := *agent
	byok.Model = "byok:openrouter:test-model"
	got, err = f.b.Precheck(ctx, run(&byok, payer))
	require.NoError(t, err)
	assert.Empty(t, got, "a BYOK model spends no budget")
	ttl, err := rdb.TTL(ctx, budgetKey(payer, time.Now())).Result()
	require.NoError(t, err)
	assert.True(t, ttl > 0 && ttl <= time.Hour, "key expires within the hour, got %s", ttl)

	// With payment enabled a replayed message counts once.
	paid := "budget-" + models.NewID()
	t.Cleanup(func() { rdb.Del(context.Background(), budgetKey(paid, time.Now())) })
	pf := newFixture(t, true, func(c *config.Config, env *tool.Env) {
		c.HourlyBudget = "1000"
		env.Redis = rdb
	})
	pagent := pf.agent(t, "a1", paid, "o")
	for range 2 {
		_, err = pf.b.ChargeModel(ctx, run(pagent, paid), testModel, engine.Usage{InputTokens: 1000}, "same")
		require.NoError(t, err)
	}
	total, err := rdb.Get(ctx, budgetKey(paid, time.Now())).Float64()
	require.NoError(t, err)
	assert.InDelta(t, 2.5, total, 1e-9)
}

// TestLockScope pins what a charge locks: the payer for the whole
// transaction, the credited accounts only in its final write statement, in
// id order.
func TestLockScope(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t, true)
	agent := f.agent(t, "a1", "t", "o")
	_, err := f.l.Recharge(ctx, "t", d("100"), "rc1", "")
	require.NoError(t, err)
	_, err = f.b.ChargeTool(ctx, run(agent, "t"), "x", "c0", "m0", d("1"), nil)
	require.NoError(t, err)

	// Hold the fee account, as another charge's write would.
	hold := f.db.Begin()
	defer hold.Rollback()
	require.NoError(t, hold.Exec("SELECT 1 FROM credit_accounts WHERE id = ? FOR UPDATE", models.PlatformAccountFee).Error)
	done := make(chan error, 1)
	go func() {
		_, err := f.b.ChargeTool(ctx, run(agent, "t"), "x", "c1", "m1", d("1"), nil)
		done <- err
	}()

	// The charge waits in its final write (the statement that starts by
	// inserting the event), not before it. pg_stat_activity truncates the
	// text, so only its head is checked.
	require.Eventually(t, func() bool {
		var q string
		f.db.Raw(`SELECT query FROM pg_stat_activity WHERE wait_event_type = 'Lock' AND datname = current_database() LIMIT 1`).Scan(&q)
		return strings.HasPrefix(q, "WITH e AS (INSERT INTO credit_events")
	}, 5*time.Second, 20*time.Millisecond)
	nowait := func(where string, args ...any) error {
		probe := f.db.Begin()
		defer probe.Rollback()
		return probe.Exec("SELECT 1 FROM credit_accounts WHERE "+where+" FOR UPDATE NOWAIT", args...).Error
	}
	assert.Error(t, nowait("owner_type = 'team' AND owner_id = 't'"), "the payer is locked")
	assert.NoError(t, nowait("id = ?", models.PlatformAccountTool), "platform_tool sorts after platform_fee: not locked yet")

	require.NoError(t, hold.Rollback().Error)
	require.NoError(t, <-done)
	f.requireBalanced(t)
}

func TestIdempotentReplay(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t, true)
	f.team(t, "t", models.PlanNone)
	agent := f.agent(t, "a1", "t", "o")
	_, err := f.l.Recharge(ctx, "t", d("100"), "rc1", "")
	require.NoError(t, err)
	_, err = f.l.Recharge(ctx, "t", d("100"), "rc1", "")
	require.ErrorIs(t, err, ErrDuplicate)

	first, err := f.b.ChargeTool(ctx, run(agent, "t"), "x", "c1", "m1", d("2"), nil)
	require.NoError(t, err)
	again, err := f.b.ChargeTool(ctx, run(agent, "t"), "x", "c1", "m1", d("2"), nil)
	require.NoError(t, err)
	assert.Equal(t, first.EventID, again.EventID, "a replay returns the recorded charge")
	requireDec(t, "2.25", again.Amount)

	m1, err := f.b.ChargeModel(ctx, run(agent, "t"), testModel, engine.Usage{InputTokens: 1000}, "m2")
	require.NoError(t, err)
	m2, err := f.b.ChargeModel(ctx, run(agent, "t"), testModel, engine.Usage{InputTokens: 1000}, "m2")
	require.NoError(t, err)
	assert.Equal(t, m1.EventID, m2.EventID)
	byok := *testModel
	byok.BYOK = llm.BYOKOpenRouter
	byokUsage := engine.Usage{InputTokens: 1000, CachedInputTokens: 400, OutputTokens: 10}
	m3, err := f.b.ChargeModel(ctx, run(agent, "t"), &byok, byokUsage, "m3")
	require.NoError(t, err)
	assert.Nil(t, m3, "the provider bills calls on the team's own key")
	_, err = f.b.ChargeModel(ctx, run(agent, "t"), &byok, byokUsage, "m3")
	require.NoError(t, err)
	used, err := models.SumBYOKUsage(ctx, f.db, "t", time.Now().Add(-time.Hour))
	require.NoError(t, err)
	require.Len(t, used, 1)
	assert.EqualValues(t, 1, used[0].Calls, "a replay is recorded once")
	assert.Equal(t, "openrouter", used[0].Provider)
	assert.EqualValues(t, 1000, used[0].InputTokens)
	assert.EqualValues(t, 400, used[0].CachedInputTokens)
	assert.EqualValues(t, 10, used[0].OutputTokens)
	requireDec(t, byok.CostUSD(1000, 10, 400).String(), used[0].CostUSD)
	assert.True(t, used[0].CostUSD.IsPositive())

	// 100 - 2.25 - (2.5 + 12.5%) = 94.9375
	requireDec(t, "94.9375", f.account(t, models.OwnerTeam, "t").Balance())
	var n int64
	require.NoError(t, f.db.Model(&models.CreditEvent{}).Where("direction = 'expense'").Count(&n).Error)
	assert.EqualValues(t, 2, n)
	f.requireBalanced(t)
}

// TestConcurrentCharges runs many charges on one team at once, including
// the first ones that create the accounts.
func TestConcurrentCharges(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t, true)
	f.team(t, "t", models.PlanFree)
	f.team(t, "other", models.PlanNone)
	agent := f.agent(t, "a1", "other", "o")

	const workers, each = 16, 8
	var wg sync.WaitGroup
	errs := make(chan error, workers*each*2)
	for w := range workers {
		wg.Go(func() {
			for i := range each {
				id := fmt.Sprintf("w%d-%d", w, i)
				if _, err := f.b.ChargeTool(ctx, run(agent, "t"), "x", "c", id, d("1"), nil); err != nil {
					errs <- err
				}
				if _, err := f.b.ChargeModel(ctx, run(agent, "t"), testModel, engine.Usage{InputTokens: 400}, "m"+id); err != nil {
					errs <- err
				}
			}
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		require.NoError(t, err)
	}

	var accounts int64
	require.NoError(t, f.db.Model(&models.CreditAccount{}).Where("owner_type = 'team' AND owner_id = 't'").Count(&accounts).Error)
	assert.EqualValues(t, 1, accounts, "one account despite concurrent first use")

	// Tool and model each cost 1 plus a 12.5% platform fee.
	n := workers * each * 2
	spent := d("1.125").Mul(decimal.NewFromInt(int64(n)))
	team := f.account(t, models.OwnerTeam, "t")
	requireDec(t, spent.String(), team.TotalExpense)
	requireDec(t, d("50").Sub(spent).String(), team.Balance())
	var sum decimal.Decimal
	require.NoError(t, f.db.Raw(`SELECT sum(total_amount) FROM credit_events WHERE direction = 'expense'`).Scan(&sum).Error)
	requireDec(t, spent.String(), sum)
	f.requireBalanced(t)
}

func TestRefill(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t, true)
	f.team(t, "t", models.PlanFree) // quota 50, refill 10
	agent := f.agent(t, "a1", "t", "o")
	// 22.2222 + 12.5% (2.777775 → 2.7778) = 25
	c, err := f.b.ChargeTool(ctx, run(agent, "t"), "x", "c1", "m1", d("22.2222"), nil)
	require.NoError(t, err)
	requireDec(t, "25", c.Amount)

	for _, want := range []string{"35", "45", "50"} {
		n, err := f.l.RefillAll(ctx)
		require.NoError(t, err)
		assert.Equal(t, 1, n)
		requireDec(t, want, f.account(t, models.OwnerTeam, "t").FreeCredits)
	}
	n, err := f.l.RefillAll(ctx)
	require.NoError(t, err)
	assert.Zero(t, n, "full accounts are skipped")

	page, err := f.l.ListTeamEvents(ctx, "t", EventFilter{EventType: models.EventRefill}, "", 10)
	require.NoError(t, err)
	require.Len(t, page.Items, 4, "initial refill and three daily refills")
	last := page.Items[0]
	assert.Equal(t, "Daily free credits refill of 5.0000", *last.Note)
	assert.Equal(t, "t", *last.TeamID)
	assert.Nil(t, last.UserID)
	assert.Equal(t, models.UpstreamInitializer, page.Items[3].UpstreamType)
	f.requireBalanced(t)
}

func TestAdjust(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t, true)
	f.team(t, "payer", models.PlanNone)
	agent := f.agent(t, "a1", "owner-team", "owner")
	_, err := f.l.Recharge(ctx, "payer", d("100"), "rc1", "")
	require.NoError(t, err)
	_, err = f.b.ChargeTool(ctx, run(agent, "payer"), "x", "c1", "m1", d("8"), nil)
	require.NoError(t, err)
	acct, err := f.l.Adjust(ctx, "payer", models.CreditPermanent, d("-200"), "adj1", "chargeback")
	require.NoError(t, err)
	requireDec(t, "-109", acct.Credits, "adjustments may go negative")
	_, err = f.l.Adjust(ctx, "payer", models.CreditPermanent, d("0"), "adj2", "noop")
	require.ErrorIs(t, err, ErrInvalid)
	_, err = f.l.Adjust(ctx, "payer", models.CreditPermanent, d("1"), "adj3", "")
	require.ErrorIs(t, err, ErrInvalid)

	f.requireBalanced(t)
}

func TestIssueDuePlanCredits(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t, true)
	due := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	expired := time.Now().Add(-time.Hour)
	require.NoError(t, f.db.Create(&models.Team{ID: "pro", Name: "pro", Plan: models.PlanPro, NextCreditIssueAt: &due}).Error)
	require.NoError(t, f.db.Create(&models.Team{ID: "old", Name: "old", Plan: models.PlanMax, NextCreditIssueAt: &due, PlanExpiresAt: &expired}).Error)

	n, err := f.l.IssueDuePlanCredits(ctx)
	require.NoError(t, err)
	assert.Equal(t, 1, n)
	acct := f.account(t, models.OwnerTeam, "pro")
	requireDec(t, "10000", acct.Credits)
	requireDec(t, "1000", acct.FreeCredits, "the pro plan's free quota")
	team, err := models.GetTeam(ctx, f.db, "pro")
	require.NoError(t, err)
	assert.True(t, team.NextCreditIssueAt.Equal(addMonth(due)), "got %s", team.NextCreditIssueAt)

	n, err = f.l.IssueDuePlanCredits(ctx)
	require.NoError(t, err)
	assert.Zero(t, n, "not due again before next month")
	_, err = f.l.FindAccount(ctx, models.OwnerTeam, "old")
	require.ErrorIs(t, err, models.ErrNotFound, "expired plans get nothing")

	// A team that missed months catches up one month per pass.
	missed := due.AddDate(0, -3, 0)
	require.NoError(t, f.db.Create(&models.Team{ID: "late", Name: "late", Plan: models.PlanPro, NextCreditIssueAt: &missed}).Error)
	n, err = f.l.IssueDuePlanCredits(ctx)
	require.NoError(t, err)
	assert.GreaterOrEqual(t, n, 3)
	f.requireBalanced(t)
}

func TestListEventsPagination(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t, true)
	f.team(t, "t", models.PlanNone)
	for i := range 5 {
		_, err := f.l.Recharge(ctx, "t", d("1"), fmt.Sprintf("rc%d", i), "")
		require.NoError(t, err)
	}
	p1, err := f.l.ListTeamEvents(ctx, "t", EventFilter{Direction: models.DirectionIncome}, "", 2)
	require.NoError(t, err)
	require.Len(t, p1.Items, 2)
	assert.True(t, p1.HasMore)
	assert.Equal(t, "rc4", p1.Items[0].UpstreamTxID, "newest first")
	p2, err := f.l.ListTeamEvents(ctx, "t", EventFilter{}, *p1.NextCursor, 2)
	require.NoError(t, err)
	assert.Equal(t, "rc2", p2.Items[0].UpstreamTxID)
	p3, err := f.l.ListTeamEvents(ctx, "t", EventFilter{}, *p2.NextCursor, 2)
	require.NoError(t, err)
	assert.Len(t, p3.Items, 1)
	assert.False(t, p3.HasMore)
	assert.Nil(t, p3.NextCursor)

	all, err := f.l.ListEvents(ctx, EventFilter{EventType: models.EventRecharge}, "", 10)
	require.NoError(t, err)
	assert.Len(t, all.Items, 5)
	assert.Equal(t, "rc0", all.Items[0].UpstreamTxID, "oldest first")
	assert.NotNil(t, all.NextCursor, "the export feed always returns a cursor")

	acct := f.account(t, models.OwnerTeam, "t")
	txs, err := f.l.ListTransactions(ctx, acct.ID, "", 3)
	require.NoError(t, err)
	assert.Len(t, txs.Items, 3)
	assert.True(t, txs.HasMore)

	_, err = f.l.ListTeamEvents(ctx, "nobody", EventFilter{}, "", 10)
	require.ErrorIs(t, err, models.ErrNotFound)

	e, err := f.l.UpdateEventNote(ctx, p1.Items[0].ID, "hello")
	require.NoError(t, err)
	assert.Equal(t, "hello", *e.Note)
}

func TestChargeInternalLLMRecordsSource(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t, true)
	agent := f.agent(t, "a1", "t", "o")
	_, err := f.l.Recharge(ctx, "t", d("1000"), "rc-internal", "")
	require.NoError(t, err)

	require.NoError(t, f.b.ChargeInternalLLM(ctx, run(agent, "t"), testModel, engine.Usage{InputTokens: 1000},
		engine.InternalCharge{ToolName: "web_search", ToolCallID: "call-1"}))
	require.NoError(t, f.b.ChargeInternalLLM(ctx, run(agent, "t"), testModel, engine.Usage{InputTokens: 1000},
		engine.InternalCharge{ToolName: "web_search", ToolCallID: "call-1"}))
	require.NoError(t, f.b.ChargeInternalLLM(ctx, run(agent, "t"), testModel, engine.Usage{InputTokens: 1000},
		engine.InternalCharge{Compaction: true}))

	var events []models.CreditEvent
	require.NoError(t, f.db.Where("event_type IN ?", []models.EventType{models.EventToolCall, models.EventMemory}).
		Order("id").Find(&events).Error)
	require.Len(t, events, 3, "two calls from one tool call are both billed")
	assert.Equal(t, models.EventToolCall, events[0].EventType)
	assert.Equal(t, "web_search", *events[0].ToolName)
	assert.Equal(t, "call-1", *events[0].ToolCallID)
	assert.Equal(t, models.EventMemory, events[2].EventType)
	f.requireBalanced(t)
}
