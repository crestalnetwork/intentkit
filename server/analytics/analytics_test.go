package analytics

import (
	"context"
	"database/sql"
	"fmt"
	"testing"
	"time"

	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/crestalnetwork/intentkit/server/internal/testdb"
	"github.com/crestalnetwork/intentkit/server/models"
)

type fixture struct {
	db *gorm.DB
	// created is the creation time of the agents, to check that the
	// refreshes leave updated_at alone.
	created time.Time
}

func newFixture(t *testing.T, agents ...string) *fixture {
	t.Helper()
	db := testdb.New(t)
	f := &fixture{db: db,
		created: time.Now().Add(-48 * time.Hour).Truncate(time.Microsecond)}
	for _, id := range agents {
		owner := "owner"
		require.NoError(t, db.Create(&models.Agent{ID: id, Model: "test-model", Owner: &owner,
			CreatedAt: f.created, UpdatedAt: f.created}).Error)
	}
	return f
}

func dp(s string) *decimal.Decimal { return new(decimal.RequireFromString(s)) }

func sp(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// event inserts a charge with the defaults of an executor message charge
// made an hour ago.
func (f *fixture) event(t *testing.T, e models.CreditEvent) {
	t.Helper()
	e.ID = models.NewID()
	e.UpstreamTxID = e.ID
	e.AccountID = "team_account"
	e.Direction = models.DirectionExpense
	e.CreditType = models.CreditFree
	if e.EventType == "" {
		e.EventType = models.EventMessage
	}
	if e.UpstreamType == "" {
		e.UpstreamType = models.UpstreamExecutor
	}
	if e.CreatedAt.IsZero() {
		e.CreatedAt = time.Now().Add(-time.Hour)
	}
	require.NoError(t, f.db.Create(&e).Error)
}

// run records one agent run by user ("" for none) charging the amounts,
// alternately as a message and a tool call.
func (f *fixture) run(t *testing.T, agent, user string, amounts ...string) {
	t.Helper()
	runID := models.NewID()
	for i, a := range amounts {
		typ := models.EventMessage
		if i%2 == 1 {
			typ = models.EventToolCall
		}
		f.event(t, models.CreditEvent{AgentID: &agent, UserID: sp(user), StartMessageID: &runID,
			EventType: typ, TotalAmount: decimal.RequireFromString(a)})
	}
}

type quota struct {
	MessageCountTotal int64
	AvgActionCost     decimal.Decimal
	MinActionCost     decimal.Decimal
	MaxActionCost     decimal.Decimal
	LowActionCost     decimal.Decimal
	MediumActionCost  decimal.Decimal
	HighActionCost    decimal.Decimal
}

// costs lists the estimates: avg, min, max, low, medium, high.
func (q *quota) costs() []string {
	return fixed(q.AvgActionCost, q.MinActionCost, q.MaxActionCost, q.LowActionCost, q.MediumActionCost, q.HighActionCost)
}

// quota loads an agent's quota row, nil when it has none.
func (f *fixture) quota(t *testing.T, agent string) *quota {
	t.Helper()
	var rows []quota
	require.NoError(t, f.db.Raw(`SELECT message_count_total, avg_action_cost, min_action_cost,
		max_action_cost, low_action_cost, medium_action_cost, high_action_cost
		FROM agent_quotas WHERE id = ?`, agent).Scan(&rows).Error)
	if len(rows) == 0 {
		return nil
	}
	return &rows[0]
}

// storeQuota inserts a quota row with the message count and the estimates
// avg, min, max, low, medium, high.
func (f *fixture) storeQuota(t *testing.T, agent string, messages int, costs ...string) {
	t.Helper()
	require.Len(t, costs, 6)
	args := []any{agent, messages}
	for _, c := range costs {
		args = append(args, c)
	}
	require.NoError(t, f.db.Exec(`INSERT INTO agent_quotas (id, plan,
		message_count_total, message_limit_total, message_count_monthly, message_limit_monthly,
		message_count_daily, message_limit_daily, autonomous_count_total, autonomous_limit_total,
		autonomous_count_monthly, autonomous_limit_monthly, free_income_daily,
		avg_action_cost, min_action_cost, max_action_cost, low_action_cost, medium_action_cost, high_action_cost)
		VALUES (?, 'self-hosted', ?, 99999999, 0, 99999999, 0, 99999999, 0, 99999999, 0, 99999999, 0,
		?, ?, ?, ?, ?, ?)`, args...).Error)
}

func requireDec(t *testing.T, want string, got decimal.Decimal, what string) {
	t.Helper()
	require.Truef(t, decimal.RequireFromString(want).Equal(got), "%s: want %s, got %s", what, want, got)
}

func TestUpdateActionCosts(t *testing.T) {
	f := newFixture(t, "busy", "selfish", "stale")
	ctx := context.Background()
	busy := "busy"

	// Ten runs by users other than the owner; the last one charges a
	// message and a tool call (9.0001 in all). Sorted, NTILE(5) puts two
	// runs in each fifth.
	for _, c := range []string{"6.0002", "1.0001", "2.0000", "2.0002", "3.0000", "1.0000", "3.0000", "4.0000", "4.0001"} {
		f.run(t, busy, "u2", c)
	}
	f.run(t, busy, "u3", "4.0000", "5.0001")
	// Not counted: other event types and upstreams, charges outside a run
	// and runs older than three days.
	f.event(t, models.CreditEvent{AgentID: &busy, StartMessageID: sp("r-mem"), EventType: models.EventMemory, TotalAmount: decimal.NewFromInt(100)})
	f.event(t, models.CreditEvent{AgentID: &busy, StartMessageID: sp("r-api"), UpstreamType: models.UpstreamAPI, TotalAmount: decimal.NewFromInt(100)})
	f.event(t, models.CreditEvent{AgentID: &busy, TotalAmount: decimal.NewFromInt(100)})
	f.event(t, models.CreditEvent{AgentID: &busy, StartMessageID: sp("r-old"), TotalAmount: decimal.NewFromInt(100),
		CreatedAt: time.Now().Add(-4 * 24 * time.Hour)})

	// Ten runs, but only eight by users other than the owner: the owner's
	// own run and a run without a user do not count toward the threshold.
	for range 8 {
		f.run(t, "selfish", "u2", "1")
	}
	f.run(t, "selfish", "owner", "1")
	f.run(t, "selfish", "", "1")

	// Without an owner, every run with a user counts.
	ownerless := "ownerless"
	require.NoError(t, f.db.Create(&models.Agent{ID: ownerless, Model: "test-model",
		CreatedAt: f.created, UpdatedAt: f.created}).Error)
	for range 10 {
		f.run(t, ownerless, "u2", "2")
	}

	// Stored estimates without recent runs are zeroed; other columns stay.
	f.storeQuota(t, "stale", 7, "5", "1", "9", "2", "5", "8")

	n, err := UpdateActionCosts(ctx, f.db)
	require.NoError(t, err)
	assert.Equal(t, 3, n)

	q := f.quota(t, busy)
	require.NotNil(t, q, "a quota row is created for an agent without one")
	// The average is 35.0007 / 10. The low, medium and high estimates of
	// 1.00005, 3.00005 and 7.50015 all test ties to even.
	assert.Equal(t, []string{"3.5001", "1.0000", "9.0001", "1.0000", "3.0000", "7.5002"}, q.costs())
	assert.Equal(t, f.perAgentActionCosts(t, busy), q.costs(), "batch totals agree with the per-agent calculation")

	assert.Nil(t, f.quota(t, "selfish"), "below the threshold no estimates are stored")
	require.NotNil(t, f.quota(t, ownerless))
	assert.Equal(t, []string{"2.0000", "2.0000", "2.0000", "2.0000", "2.0000", "2.0000"}, f.quota(t, ownerless).costs())

	q = f.quota(t, "stale")
	require.NotNil(t, q)
	assert.Equal(t, []string{"0.0000", "0.0000", "0.0000", "0.0000", "0.0000", "0.0000"}, q.costs())
	assert.EqualValues(t, 7, q.MessageCountTotal)

	// Unchanged estimates are not rewritten; drifted ones are corrected.
	n, err = UpdateActionCosts(ctx, f.db)
	require.NoError(t, err)
	assert.Zero(t, n)
	require.NoError(t, f.db.Exec(`UPDATE agent_quotas SET avg_action_cost = 0 WHERE id = 'busy'`).Error)
	n, err = UpdateActionCosts(ctx, f.db)
	require.NoError(t, err)
	assert.Equal(t, 1, n)
	requireDec(t, "3.5001", f.quota(t, busy).AvgActionCost, "avg after correction")
}

func fixed(ds ...decimal.Decimal) []string {
	out := make([]string, len(ds))
	for i, d := range ds {
		out[i] = d.StringFixed(4)
	}
	return out
}

// perAgentActionCosts uses independent queries for one agent to check the
// batch result. It rounds the average, min, max and three cost bands to
// even.
func (f *fixture) perAgentActionCosts(t *testing.T, agent string) []string {
	t.Helper()
	const actionSums = `SELECT start_message_id, SUM(total_amount) AS action_cost%s
		FROM credit_events
		WHERE agent_id = @agent AND created_at >= @since AND upstream_type = 'executor'
			AND event_type IN ('message', 'tool_call') AND start_message_id IS NOT NULL
		GROUP BY start_message_id`
	args := []any{sql.Named("agent", agent), sql.Named("since", time.Now().Add(-72*time.Hour))}
	var basic, pct [3]decimal.Decimal
	require.NoError(t, f.db.Raw(`WITH action_sums AS (`+fmt.Sprintf(actionSums, "")+`)
		SELECT AVG(action_cost), MIN(action_cost), MAX(action_cost) FROM action_sums`, args...).
		Row().Scan(&basic[0], &basic[1], &basic[2]))
	require.NoError(t, f.db.Raw(`WITH action_sums AS (`+
		fmt.Sprintf(actionSums, ", NTILE(5) OVER (ORDER BY SUM(total_amount)) AS quintile")+`)
		SELECT
			(SELECT AVG(action_cost) FROM action_sums WHERE quintile = 1),
			(SELECT AVG(action_cost) FROM action_sums WHERE quintile IN (2, 3, 4)),
			(SELECT AVG(action_cost) FROM action_sums WHERE quintile = 5)
		FROM action_sums LIMIT 1`, args...).Row().Scan(&pct[0], &pct[1], &pct[2]))
	var out []decimal.Decimal
	for _, v := range append(basic[:], pct[:]...) {
		out = append(out, v.RoundBank(4))
	}
	return fixed(out...)
}

func TestHalfEven4(t *testing.T) {
	db := testdb.New(t)
	for in, want := range map[string]string{
		"1.00005": "1.0000", "1.00015": "1.0002", "-1.00005": "-1.0000", "-1.00015": "-1.0002",
		"1.000051": "1.0001", "2.5": "2.5000", "1.23444": "1.2344", "1.23446": "1.2345",
	} {
		var got decimal.Decimal
		require.NoError(t, db.Raw(`SELECT `+halfEven4("x")+` FROM (SELECT ?::numeric AS x) v`, in).Row().Scan(&got))
		requireDec(t, want, got, in)
	}
}

func (f *fixture) agentRow(t *testing.T, id string) *models.Agent {
	t.Helper()
	a, err := models.GetAgent(context.Background(), f.db, id)
	require.NoError(t, err)
	require.True(t, a.UpdatedAt.Equal(f.created), "updated_at of %s changed to %s", id, a.UpdatedAt)
	return a
}

func TestUpdateStatistics(t *testing.T) {
	f := newFixture(t, "active", "idle")
	ctx := context.Background()
	active, other := "active", "other"
	f.event(t, models.CreditEvent{AgentID: &active, TotalAmount: decimal.NewFromInt(10),
		PermanentAmount: dp("4")})
	f.event(t, models.CreditEvent{AgentID: &active, EventType: models.EventToolCall, TotalAmount: decimal.RequireFromString("2.34"),
		PermanentAmount: dp("0"), CreatedAt: time.Now().Add(-30 * time.Hour)})
	f.event(t, models.CreditEvent{AgentID: &other, TotalAmount: decimal.NewFromInt(50)})
	f.storeQuota(t, active, 0, "1.2345", "0", "3", "0.5", "1", "2.5")

	n, err := UpdateStatistics(ctx, f.db)
	require.NoError(t, err)
	assert.Equal(t, 2, n)

	assert.Equal(t, map[string]any{
		"agent_id":        "active",
		"total_spend":     "12.3400",
		"permanent_spend": "4.0000",
		"last_24h_spend":  "10.0000", "last_24h_permanent_spend": "4.0000",
		"avg_action_cost": "1.2345", "min_action_cost": "0.0000", "max_action_cost": "3.0000",
		"low_action_cost": "0.5000", "medium_action_cost": "1.0000", "high_action_cost": "2.5000",
	}, f.agentRow(t, active).Statistics.Data)

	assert.Equal(t, map[string]any{
		"agent_id":    "idle",
		"total_spend": "0", "permanent_spend": "0",
		"last_24h_spend": "0", "last_24h_permanent_spend": "0",
		"avg_action_cost": "0", "min_action_cost": "0", "max_action_cost": "0",
		"low_action_cost": "0", "medium_action_cost": "0", "high_action_cost": "0",
	}, f.agentRow(t, "idle").Statistics.Data)

	n, err = UpdateStatistics(ctx, f.db)
	require.NoError(t, err)
	assert.Zero(t, n, "unchanged statistics are not rewritten")
}
