// Package accountcheck verifies the invariants of the credit ledger and
// reports the results to the operators' alert channel.
//
// The quick checks run every 8 hours: every recent event balances, no
// transaction lacks its event, no charged event lacks transactions, and
// all accounts and all transactions sum to zero. The slow check, twice a
// day, reconciles every recently changed account with its transactions.
// The checks are set-based: the ledger-wide ones share one pass over the
// events and transactions.
package accountcheck

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/shopspring/decimal"
	"gorm.io/gorm"

	"github.com/crestalnetwork/intentkit/server/alert"
)

const (
	// recentEvents is how far back the event balance check looks.
	recentEvents = 4 * time.Hour
	// recentAccounts is how far back an account must have changed to be
	// reconciled.
	recentAccounts = 24 * time.Hour
	// maxListed caps the failures listed in an alert.
	maxListed = 5
)

// Tolerances of the system-wide sums and of an account reconciliation.
var (
	creditTolerance      = decimal.RequireFromString("0.01")
	transactionTolerance = decimal.RequireFromString("0.001")
	accountTolerance     = decimal.RequireFromString("0.01")
)

// Result is the outcome of one check.
type Result struct {
	// Name identifies the check, e.g. "transaction_balance".
	Name string
	// Issues counts the failures: one per event or account for the
	// per-item checks, one for a failed system-wide check. Zero is a pass.
	Issues int
	// Details describes the failures for the alert; empty on a pass.
	Details string
}

// Check runs both checks without sending an alert.
func Check(ctx context.Context, db *gorm.DB) ([]Result, error) {
	results, err := quickChecks(ctx, db)
	if err != nil {
		return nil, err
	}
	slow, err := accountBalance(ctx, db)
	if err != nil {
		return nil, err
	}
	return append(results, slow), nil
}

// QuickChecks runs the quick checks and sends their summary to alerts.
func QuickChecks(ctx context.Context, db *gorm.DB, alerts *alert.Sender) ([]Result, error) {
	results, err := quickChecks(ctx, db)
	if err != nil {
		return nil, err
	}
	return results, send(ctx, alerts, "Quick", results)
}

// SlowChecks runs the account reconciliation and sends its summary to
// alerts.
func SlowChecks(ctx context.Context, db *gorm.DB, alerts *alert.Sender) ([]Result, error) {
	r, err := accountBalance(ctx, db)
	if err != nil {
		return nil, err
	}
	results := []Result{r}
	return results, send(ctx, alerts, "Slow", results)
}

// send sends the summary, passed or not (the operators read a pass as a
// heartbeat); failures mention the whole channel.
func send(ctx context.Context, alerts *alert.Sender, kind string, results []Result) error {
	message, attachments := summary(kind, results)
	if err := alerts.Send(ctx, message, attachments...); err != nil {
		return fmt.Errorf("send account check results: %w", err)
	}
	return nil
}

// summary renders the results in the Python service's alert layout.
func summary(kind string, results []Result) (string, []alert.Attachment) {
	issues := 0
	fields := make([]alert.Field, len(results))
	for i, r := range results {
		issues += r.Issues
		status := "✅ Passed"
		if r.Issues > 0 {
			status = "❌ Failed (" + count(r.Issues, "issue") + ")"
		}
		fields[i] = alert.Field{Title: title(r.Name), Value: status, Short: true}
	}
	message := kind + " Account Checking Results"
	head := alert.Attachment{Color: alert.ColorGood, Fields: fields,
		Title: "✅ " + kind + " Account Checking Completed Successfully",
		Text:  fmt.Sprintf("All %d %s account checks passed successfully.", len(results), strings.ToLower(kind))}
	if issues > 0 {
		message = alert.ChannelMention + " " + message
		head.Color = alert.ColorDanger
		head.Title = "❌ " + kind + " Account Checking Found Issues"
		head.Text = fmt.Sprintf("%s account checking found %s out of %d checks.", kind, count(issues, "issue"), len(results))
	}
	attachments := []alert.Attachment{head}
	for _, r := range results {
		if r.Issues > 0 {
			attachments = append(attachments, alert.Attachment{Color: alert.ColorWarning,
				Title: title(r.Name) + " Details", Text: r.Details})
		}
	}
	return message, attachments
}

func count(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return fmt.Sprintf("%d %ss", n, noun)
}

// title turns a check name into a title: "orphaned_events" → "Orphaned Events".
func title(name string) string {
	words := strings.Split(name, "_")
	for i, w := range words {
		if w != "" {
			words[i] = strings.ToUpper(w[:1]) + w[1:]
		}
	}
	return strings.Join(words, " ")
}

// listing renders the first failures of total as numbered lines.
func listing(total int, what string, lines []string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "First %d of %d %s:", len(lines), total, what)
	for i, l := range lines {
		fmt.Fprintf(&b, "\n%d. %s", i+1, l)
	}
	return b.String()
}

// quickChecks runs the quick checks. The ledger-wide sums and orphan counts
// come from one pass over the events and transactions; orphans are listed
// only when there are some.
func quickChecks(ctx context.Context, db *gorm.DB) ([]Result, error) {
	balance, err := transactionBalance(ctx, db)
	if err != nil {
		return nil, err
	}
	var s struct {
		OrphanTxs, OrphanEvents                  int
		Credits, Debits, Free, Reward, Permanent decimal.Decimal
	}
	// A transaction matches at most one event (its primary key), so each
	// transaction and each event without transactions counts once.
	err = db.WithContext(ctx).Raw(`SELECT l.*, a.* FROM (
		SELECT count(*) FILTER (WHERE e.id IS NULL) AS orphan_txs,
			count(*) FILTER (WHERE t.id IS NULL AND e.total_amount <> 0) AS orphan_events,
			coalesce(sum(t.change_amount) FILTER (WHERE t.credit_debit = 'credit'), 0) AS credits,
			coalesce(sum(t.change_amount) FILTER (WHERE t.credit_debit = 'debit'), 0) AS debits
		FROM credit_transactions t
		FULL JOIN credit_events e ON e.id = t.event_id
	) l, (
		SELECT coalesce(sum(free_credits), 0) AS free, coalesce(sum(reward_credits), 0) AS reward,
			coalesce(sum(credits), 0) AS permanent
		FROM credit_accounts
	) a`).Scan(&s).Error
	if err != nil {
		return nil, fmt.Errorf("account check ledger totals: %w", err)
	}
	orphanTxs, err := orphanedTransactions(ctx, db, s.OrphanTxs)
	if err != nil {
		return nil, err
	}
	orphanEvents, err := orphanedEvents(ctx, db, s.OrphanEvents)
	if err != nil {
		return nil, err
	}
	return []Result{balance, orphanTxs, orphanEvents,
		totalCreditBalance(s.Free, s.Reward, s.Permanent), transactionTotalBalance(s.Credits, s.Debits)}, nil
}

// transactionBalance checks that the credit and debit legs of every recent
// event sum to the same amount.
func transactionBalance(ctx context.Context, db *gorm.DB) (Result, error) {
	var rows []struct {
		ID, EventType       string
		CreditSum, DebitSum decimal.Decimal
		Total               int
	}
	err := db.WithContext(ctx).Raw(`SELECT id, event_type, credit_sum, debit_sum, count(*) OVER () AS total
	FROM (
		SELECT e.id, e.event_type,
			coalesce(sum(t.change_amount) FILTER (WHERE t.credit_debit = 'credit'), 0) AS credit_sum,
			coalesce(sum(t.change_amount) FILTER (WHERE t.credit_debit = 'debit'), 0) AS debit_sum
		FROM credit_events e
		LEFT JOIN credit_transactions t ON t.event_id = e.id
		WHERE e.created_at >= ?
		GROUP BY e.id
	) sums
	WHERE credit_sum <> debit_sum
	ORDER BY id LIMIT ?`, time.Now().Add(-recentEvents), maxListed).Scan(&rows).Error
	r := Result{Name: "transaction_balance"}
	if err != nil {
		return r, fmt.Errorf("account check %s: %w", r.Name, err)
	}
	if len(rows) == 0 {
		return r, nil
	}
	r.Issues = rows[0].Total
	lines := make([]string, len(rows))
	for i, e := range rows {
		lines[i] = fmt.Sprintf("Event %s (%s): credit=%s, debit=%s, diff=%s",
			e.ID, e.EventType, e.CreditSum, e.DebitSum, e.CreditSum.Sub(e.DebitSum))
	}
	r.Details = listing(r.Issues, "imbalanced events", lines)
	return r, nil
}

// orphanedTransactions reports the transactions without their event
// (total of them).
func orphanedTransactions(ctx context.Context, db *gorm.DB, total int) (Result, error) {
	r := Result{Name: "orphaned_transactions"}
	if total == 0 {
		return r, nil
	}
	var rows []struct {
		ID, EventID, TxType, CreditDebit string
		ChangeAmount                     decimal.Decimal
	}
	err := db.WithContext(ctx).Raw(`SELECT t.id, t.event_id, t.tx_type, t.credit_debit, t.change_amount
	FROM credit_transactions t
	WHERE NOT EXISTS (SELECT 1 FROM credit_events e WHERE e.id = t.event_id)
	ORDER BY t.id LIMIT ?`, maxListed).Scan(&rows).Error
	if err != nil {
		return r, fmt.Errorf("account check %s: %w", r.Name, err)
	}
	r.Issues = 1
	lines := make([]string, len(rows))
	for i, tx := range rows {
		lines[i] = fmt.Sprintf("TX %s (event=%s, type=%s, %s, amount=%s)",
			tx.ID, tx.EventID, tx.TxType, tx.CreditDebit, tx.ChangeAmount)
	}
	r.Details = listing(total, "orphaned transactions", lines)
	return r, nil
}

// orphanedEvents reports the events with an amount but no transactions
// (total of them).
func orphanedEvents(ctx context.Context, db *gorm.DB, total int) (Result, error) {
	r := Result{Name: "orphaned_events"}
	if total == 0 {
		return r, nil
	}
	var rows []struct {
		ID, EventType, AccountID, CreditType string
		TotalAmount                          decimal.Decimal
		CreatedAt                            time.Time
	}
	err := db.WithContext(ctx).Raw(`SELECT e.id, e.event_type, e.account_id, e.credit_type, e.total_amount, e.created_at
	FROM credit_events e
	WHERE e.total_amount <> 0
		AND NOT EXISTS (SELECT 1 FROM credit_transactions t WHERE t.event_id = e.id)
	ORDER BY e.id LIMIT ?`, maxListed).Scan(&rows).Error
	if err != nil {
		return r, fmt.Errorf("account check %s: %w", r.Name, err)
	}
	r.Issues = 1
	lines := make([]string, len(rows))
	for i, e := range rows {
		lines[i] = fmt.Sprintf("Event %s (%s): account=%s, amount=%s, type=%s, at=%s",
			e.ID, e.EventType, e.AccountID, e.TotalAmount, e.CreditType, e.CreatedAt.UTC().Format(time.RFC3339))
	}
	r.Details = listing(total, "orphaned events", lines)
	return r, nil
}

// totalCreditBalance checks that the balances of all accounts, platform
// accounts included, sum to zero (double entry).
func totalCreditBalance(free, reward, permanent decimal.Decimal) Result {
	r := Result{Name: "total_credit_balance"}
	if total := free.Add(reward).Add(permanent); total.Abs().GreaterThanOrEqual(creditTolerance) {
		r.Issues = 1
		r.Details = fmt.Sprintf("Grand total: %s (free=%s, reward=%s, permanent=%s)", total, free, reward, permanent)
	}
	return r
}

// transactionTotalBalance checks that all credit legs sum to all debit legs.
func transactionTotalBalance(credits, debits decimal.Decimal) Result {
	r := Result{Name: "transaction_total_balance"}
	if diff := credits.Sub(debits); diff.Abs().GreaterThanOrEqual(transactionTolerance) {
		r.Issues = 1
		r.Details = fmt.Sprintf("Credits: %s, Debits: %s, Difference: %s", credits, debits, diff)
	}
	return r
}

// accountBalance reconciles every account changed in the last day with its
// transactions: the balance of each credit type must match its credit legs
// minus its debit legs. Balances and transactions are read in one
// statement, so they come from one snapshot of the ledger.
func accountBalance(ctx context.Context, db *gorm.DB) (Result, error) {
	var rows []struct {
		ID, OwnerType, OwnerID                string
		Total, Free, Reward, Permanent        decimal.Decimal
		ExpTotal, ExpFree, ExpReward, ExpPerm decimal.Decimal
		Failed                                int
	}
	err := db.WithContext(ctx).Raw(`WITH accts AS (
		SELECT id, owner_type, owner_id, free_credits, reward_credits, credits
		FROM credit_accounts WHERE updated_at >= @since
	),
	sums AS (
		SELECT account_id,
			sum(CASE WHEN credit_debit = 'credit' THEN change_amount ELSE -change_amount END) AS total,
			sum(CASE WHEN credit_debit = 'credit' THEN free_amount ELSE -free_amount END) AS free,
			sum(CASE WHEN credit_debit = 'credit' THEN reward_amount ELSE -reward_amount END) AS reward,
			sum(CASE WHEN credit_debit = 'credit' THEN permanent_amount ELSE -permanent_amount END) AS permanent
		FROM credit_transactions
		WHERE account_id IN (SELECT id FROM accts)
		GROUP BY account_id
	),
	compared AS (
		SELECT a.id, a.owner_type, a.owner_id,
			a.free_credits + a.reward_credits + a.credits AS total, a.free_credits AS free,
			a.reward_credits AS reward, a.credits AS permanent,
			coalesce(s.total, 0) AS exp_total, coalesce(s.free, 0) AS exp_free,
			coalesce(s.reward, 0) AS exp_reward, coalesce(s.permanent, 0) AS exp_perm
		FROM accts a LEFT JOIN sums s ON s.account_id = a.id
	)
	SELECT *, count(*) OVER () AS failed
	FROM compared
	WHERE abs(total - exp_total) > @tol OR abs(free - exp_free) > @tol
		OR abs(reward - exp_reward) > @tol OR abs(permanent - exp_perm) > @tol
	ORDER BY id LIMIT @limit`,
		map[string]any{"since": time.Now().Add(-recentAccounts), "tol": accountTolerance, "limit": maxListed}).
		Scan(&rows).Error
	r := Result{Name: "account_balance"}
	if err != nil {
		return r, fmt.Errorf("account check %s: %w", r.Name, err)
	}
	if len(rows) == 0 {
		return r, nil
	}
	r.Issues = rows[0].Failed
	lines := make([]string, len(rows))
	for i, a := range rows {
		lines[i] = fmt.Sprintf("Account %s (%s:%s):", a.ID, a.OwnerType, a.OwnerID) +
			compare("Total", a.Total, a.ExpTotal) + compare("Free", a.Free, a.ExpFree) +
			compare("Reward", a.Reward, a.ExpReward) + compare("Permanent", a.Permanent, a.ExpPerm)
	}
	r.Details = listing(r.Issues, "inconsistent accounts", lines)
	return r, nil
}

func compare(what string, got, want decimal.Decimal) string {
	return fmt.Sprintf("\n   • %s: %s vs %s (diff: %s)", what, got.StringFixed(4), want.StringFixed(4), got.Sub(want).StringFixed(4))
}
