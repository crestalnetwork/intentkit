package accountcheck

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"
	"gorm.io/gorm"

	"github.com/crestalnetwork/intentkit/server/alert"
	"github.com/crestalnetwork/intentkit/server/config"
	"github.com/crestalnetwork/intentkit/server/credit"
	"github.com/crestalnetwork/intentkit/server/internal/testdb"
	"github.com/crestalnetwork/intentkit/server/models"
)

// posted is an alert posted to Slack.
type posted struct {
	Text        string             `json:"text"`
	Attachments []alert.Attachment `json:"attachments"`
}

// fakeSlack records the alerts posted to Slack.
type fakeSlack struct {
	reply string
	sent  []posted
}

func (f *fakeSlack) RoundTrip(r *http.Request) (*http.Response, error) {
	var body posted
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		return nil, err
	}
	f.sent = append(f.sent, body)
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{},
		Body: io.NopCloser(strings.NewReader(f.reply))}, nil
}

func (f *fakeSlack) last(t *testing.T) posted {
	t.Helper()
	require.NotEmpty(t, f.sent)
	return f.sent[len(f.sent)-1]
}

type fixture struct {
	db     *gorm.DB
	ledger *credit.Ledger
	slack  *fakeSlack
	alerts *alert.Sender
}

// newFixture opens a ledger where team "payer" (free plan: 50 free
// credits) recharged 100 credits and paid for a message from agent "agent1".
func newFixture(t *testing.T) *fixture {
	t.Helper()
	ctx := context.Background()
	db := testdb.New(t)
	require.NoError(t, db.Exec(`INSERT INTO app_settings (key, value) VALUES ('payment', ?::jsonb)`,
		`{"credit_per_usdc": 1000, "fee_platform_percentage": 12.5}`).Error)
	f := &fixture{db: db, ledger: credit.NewLedger(db, models.NewSettings(db), true), slack: &fakeSlack{reply: `{"ok":true}`}}
	f.alerts = alert.New(config.Alert{SlackToken: "xoxb", SlackChannel: "C1"}, &http.Client{Transport: f.slack}, zaptest.NewLogger(t))

	require.NoError(t, db.Create(&models.Team{ID: "payer", Name: "payer", Plan: models.PlanFree}).Error)
	_, err := f.ledger.Recharge(ctx, "payer", decimal.NewFromInt(100), "recharge-1", "")
	require.NoError(t, err)
	maker := "maker"
	agent := &models.Agent{ID: "agent1", Model: "test-model", TeamID: &maker,
		CreatedAt: time.Now(), UpdatedAt: time.Now()}
	require.NoError(t, db.Create(agent).Error)
	_, err = f.ledger.Expense(ctx, credit.Expense{Kind: credit.ExpenseMessage, TeamID: "payer", Agent: agent,
		UserID: "u1", UpstreamType: models.UpstreamExecutor, UpstreamTxID: "message-1", Amount: decimal.NewFromInt(80)})
	require.NoError(t, err)
	return f
}

func issues(results []Result) map[string]int {
	out := make(map[string]int, len(results))
	for _, r := range results {
		out[r.Name] = r.Issues
	}
	return out
}

func TestChecksPassOnConsistentLedger(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()

	results, err := QuickChecks(ctx, f.db, f.alerts)
	require.NoError(t, err)
	assert.Equal(t, map[string]int{"transaction_balance": 0, "orphaned_transactions": 0, "orphaned_events": 0,
		"total_credit_balance": 0, "transaction_total_balance": 0}, issues(results))
	msg := f.slack.last(t)
	assert.Equal(t, "Quick Account Checking Results", msg.Text)
	require.Len(t, msg.Attachments, 1)
	head := msg.Attachments[0]
	assert.Equal(t, alert.ColorGood, head.Color)
	assert.Equal(t, "All 5 quick account checks passed successfully.", head.Text)
	assert.Equal(t, alert.Field{Title: "Orphaned Transactions", Value: "✅ Passed", Short: true}, head.Fields[1])

	// Every account the postings touched (team, platform, agent)
	// reconciles with its transactions.
	results, err = SlowChecks(ctx, f.db, f.alerts)
	require.NoError(t, err)
	assert.Equal(t, map[string]int{"account_balance": 0}, issues(results))
	assert.Equal(t, "Slow Account Checking Results", f.slack.last(t).Text)
}

func (f *fixture) event(t *testing.T, id string, amount int64) {
	t.Helper()
	require.NoError(t, f.db.Create(&models.CreditEvent{ID: id, AccountID: "ghost", EventType: models.EventMessage,
		UpstreamType: models.UpstreamExecutor, UpstreamTxID: id, Direction: models.DirectionExpense,
		TotalAmount: decimal.NewFromInt(amount), CreditType: models.CreditFree, CreatedAt: time.Now()}).Error)
}

func (f *fixture) tx(t *testing.T, id, eventID string, side models.CreditDebit, amount int64) {
	t.Helper()
	require.NoError(t, f.db.Create(&models.CreditTransaction{ID: id, AccountID: "ghost", EventID: eventID,
		TxType: models.TxPay, CreditDebit: side, ChangeAmount: decimal.NewFromInt(amount),
		CreditType: models.CreditFree, CreatedAt: time.Now()}).Error)
}

func TestChecksReportCorruption(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	payer, err := f.ledger.FindAccount(ctx, models.OwnerTeam, "payer")
	require.NoError(t, err)

	f.event(t, "ev_bad", 10) // legs of 10 and 9
	f.tx(t, "tx_c", "ev_bad", models.EntryCredit, 10)
	f.tx(t, "tx_d", "ev_bad", models.EntryDebit, 9)
	f.tx(t, "tx_orphan", "no_such_event", models.EntryDebit, 5)
	f.event(t, "ev_lonely", 3) // charged, without legs
	f.event(t, "ev_free", 0)   // nothing charged: no legs needed
	// The payer's balance drifts from its transactions.
	require.NoError(t, f.db.Exec(`UPDATE credit_accounts SET credits = credits + 5 WHERE id = ?`, payer.ID).Error)
	// A drifted account untouched for two days is not reconciled.
	old := time.Now().Add(-48 * time.Hour)
	require.NoError(t, f.db.Create(&models.CreditAccount{ID: "old", OwnerType: models.OwnerUser, OwnerID: "u-old",
		Credits: decimal.NewFromInt(7), CreatedAt: old, UpdatedAt: old}).Error)

	results, err := QuickChecks(ctx, f.db, f.alerts)
	require.NoError(t, err)
	assert.Equal(t, map[string]int{"transaction_balance": 1, "orphaned_transactions": 1, "orphaned_events": 1,
		"total_credit_balance": 1, "transaction_total_balance": 1}, issues(results))
	details := map[string]string{}
	for _, r := range results {
		details[r.Name] = r.Details
	}
	assert.Equal(t, "First 1 of 1 imbalanced events:\n1. Event ev_bad (message): credit=10, debit=9, diff=1", details["transaction_balance"])
	assert.Equal(t, "First 1 of 1 orphaned transactions:\n1. TX tx_orphan (event=no_such_event, type=pay, debit, amount=5)", details["orphaned_transactions"])
	assert.Contains(t, details["orphaned_events"], "First 1 of 1 orphaned events:\n1. Event ev_lonely (message): account=ghost, amount=3, type=free_credits, at=")
	assert.Equal(t, "Grand total: 12 (free=0, reward=0, permanent=12)", details["total_credit_balance"])
	assert.Contains(t, details["transaction_total_balance"], "Difference: -4")

	msg := f.slack.last(t)
	assert.Equal(t, "<!channel> Quick Account Checking Results", msg.Text)
	require.Len(t, msg.Attachments, 6, "the summary and one details attachment per failed check")
	head := msg.Attachments[0]
	assert.Equal(t, alert.ColorDanger, head.Color)
	assert.Equal(t, "❌ Quick Account Checking Found Issues", head.Title)
	assert.Equal(t, "Quick account checking found 5 issues out of 5 checks.", head.Text)
	assert.Equal(t, "❌ Failed (1 issue)", head.Fields[0].Value)
	assert.Equal(t, alert.Attachment{Color: alert.ColorWarning, Title: "Transaction Balance Details",
		Text: details["transaction_balance"]}, msg.Attachments[1])

	results, err = SlowChecks(ctx, f.db, f.alerts)
	require.NoError(t, err)
	require.Len(t, results, 1)
	assert.Equal(t, 1, results[0].Issues)
	assert.True(t, strings.HasPrefix(results[0].Details,
		fmt.Sprintf("First 1 of 1 inconsistent accounts:\n1. Account %s (team:payer):\n   • Total: ", payer.ID)), results[0].Details)
	assert.Contains(t, results[0].Details, "   • Free: 0.0000 vs 0.0000 (diff: 0.0000)")
	assert.Contains(t, results[0].Details, "(diff: 5.0000)\n   • Free:")
	assert.Equal(t, "<!channel> Slow Account Checking Results", f.slack.last(t).Text)

	// A failed delivery fails the run after the checks.
	f.slack.reply = `{"ok":false,"error":"invalid_auth"}`
	results, err = SlowChecks(ctx, f.db, f.alerts)
	require.ErrorContains(t, err, "invalid_auth")
	assert.Len(t, results, 1)
}
