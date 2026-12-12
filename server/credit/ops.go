package credit

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/shopspring/decimal"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/crestalnetwork/intentkit/server/models"
)

// Account returns the owner's account, creating it on first use (team and
// user accounts start with their daily free quota).
func (l *Ledger) Account(ctx context.Context, ownerType models.OwnerType, ownerID string) (*models.CreditAccount, error) {
	a, err := l.FindAccount(ctx, ownerType, ownerID)
	if !errors.Is(err, models.ErrNotFound) {
		return a, err
	}
	if err := l.ensureAccount(ctx, owner{ownerType, ownerID}); err != nil {
		return nil, err
	}
	return l.FindAccount(ctx, ownerType, ownerID)
}

// FindAccount returns the owner's account or models.ErrNotFound.
func (l *Ledger) FindAccount(ctx context.Context, ownerType models.OwnerType, ownerID string) (*models.CreditAccount, error) {
	return models.GetCreditAccount(ctx, l.db, ownerType, ownerID)
}

// transfer moves an amount of one credit type between an owner's account
// and a platform account: one event, two transactions.
type transfer struct {
	owner      owner
	platform   string
	creditType models.CreditType
	amount     decimal.Decimal
	// income credits the owner (and debits the platform account);
	// otherwise the owner is debited.
	income       bool
	eventType    models.EventType
	txType       models.TransactionType
	upstreamType models.UpstreamType
	upstreamTxID string
	note         string
}

func (l *Ledger) transfer(ctx context.Context, db *gorm.DB, t transfer) (*models.CreditAccount, error) {
	if t.upstreamTxID == "" {
		return nil, invalid("an upstream transaction id is required")
	}
	var out *models.CreditAccount
	_, err := l.post(ctx, db, t.owner, []owner{platform(t.platform)}, func(p *posting, accts accounts) error {
		acct := accts[t.owner]
		recordTransfer(p, acct, accts[platform(t.platform)], t)
		out = acct
		return nil
	})
	return out, err
}

// recordTransfer records t on the locked accounts: base and total equal
// the amount, all of one credit type.
func recordTransfer(p *posting, acct, plat *models.CreditAccount, t transfer) {
	s := only(t.creditType, t.amount)
	dir, ownerSide, platformSide := models.DirectionExpense, models.EntryDebit, models.EntryCredit
	if t.income {
		dir, ownerSide, platformSide = models.DirectionIncome, models.EntryCredit, models.EntryDebit
		p.income(acct, s)
		p.expense(plat, t.creditType, t.amount)
	} else {
		p.expense(acct, t.creditType, t.amount)
		p.income(plat, s)
	}
	e := p.newEvent(acct, t.eventType, t.upstreamType, t.upstreamTxID, dir)
	setOwnerOnEvent(e, t.owner)
	e.Note = sp(t.note)
	e.TotalAmount = t.amount
	e.CreditType = t.creditType
	e.CreditTypes = models.StringArray{string(t.creditType)}
	e.BalanceAfter = new(acct.Balance())
	e.BaseAmount = t.amount
	e.BaseOriginalAmount = new(t.amount)
	e.BaseFreeAmount, e.BaseRewardAmount, e.BasePermanentAmount = new(s.Free), new(s.Reward), new(s.Permanent)
	e.FreeAmount, e.RewardAmount, e.PermanentAmount = new(s.Free), new(s.Reward), new(s.Permanent)
	p.addTx(acct.ID, t.txType, ownerSide, t.amount, t.creditType, s)
	p.addTx(plat.ID, t.txType, platformSide, t.amount, t.creditType, s)
}

// positive rounds amount and rejects it unless positive.
func positive(amount decimal.Decimal, what string) (decimal.Decimal, error) {
	amount = q4(amount)
	if !amount.IsPositive() {
		return amount, invalid(what + " amount must be positive")
	}
	return amount, nil
}

// Recharge adds purchased (permanent) credits to a team. upstreamTxID is
// the payment's idempotency key (ErrDuplicate on replay).
func (l *Ledger) Recharge(ctx context.Context, teamID string, amount decimal.Decimal, upstreamTxID, note string) (*models.CreditAccount, error) {
	amount, err := positive(amount, "recharge")
	if err != nil {
		return nil, err
	}
	return l.transfer(ctx, l.db, transfer{
		owner: owner{models.OwnerTeam, teamID}, platform: models.PlatformAccountRecharge,
		creditType: models.CreditPermanent, amount: amount, income: true,
		eventType: models.EventRecharge, txType: models.TxRecharge,
		upstreamType: models.UpstreamAPI, upstreamTxID: upstreamTxID, note: note,
	})
}

// Reward adds reward credits to a team. rewardType is EventReward (the
// default when empty), EventEventReward or EventRechargeBonus.
func (l *Ledger) Reward(ctx context.Context, teamID string, amount decimal.Decimal, upstreamTxID, note string, rewardType models.EventType) (*models.CreditAccount, error) {
	amount, err := positive(amount, "reward")
	if err != nil {
		return nil, err
	}
	if rewardType == "" {
		rewardType = models.EventReward
	}
	if !rewardType.IsReward() {
		return nil, invalid("unknown reward type " + string(rewardType))
	}
	return l.transfer(ctx, l.db, transfer{
		owner: owner{models.OwnerTeam, teamID}, platform: models.PlatformAccountReward,
		creditType: models.CreditReward, amount: amount, income: true,
		eventType: rewardType, txType: models.TransactionType(rewardType),
		upstreamType: models.UpstreamAPI, upstreamTxID: upstreamTxID, note: note,
	})
}

// Adjust corrects a team's credits of one type: a positive amount adds, a
// negative one removes (the balance may go negative). The note is required.
func (l *Ledger) Adjust(ctx context.Context, teamID string, creditType models.CreditType, amount decimal.Decimal, upstreamTxID, note string) (*models.CreditAccount, error) {
	amount = q4(amount)
	if amount.IsZero() {
		return nil, invalid("adjustment amount cannot be zero")
	}
	if note == "" {
		return nil, invalid("adjustment requires a note explaining the reason")
	}
	switch creditType {
	case models.CreditFree, models.CreditReward, models.CreditPermanent:
	default:
		return nil, invalid("unknown credit type " + string(creditType))
	}
	return l.transfer(ctx, l.db, transfer{
		owner: owner{models.OwnerTeam, teamID}, platform: models.PlatformAccountAdjustment,
		creditType: creditType, amount: amount.Abs(), income: amount.IsPositive(),
		eventType: models.EventAdjustment, txType: models.TxAdjustment,
		upstreamType: models.UpstreamAPI, upstreamTxID: upstreamTxID, note: note,
	})
}

// Refill tops up an account's free credits by its daily refill amount,
// capped at its free quota, and returns the amount added (zero when the
// account needs none).
func (l *Ledger) Refill(ctx context.Context, ownerType models.OwnerType, ownerID string) (decimal.Decimal, error) {
	o := owner{ownerType, ownerID}
	added := decimal.Zero
	_, err := l.post(ctx, l.db, o, []owner{platform(models.PlatformAccountRefill)}, func(p *posting, accts accounts) error {
		acct := accts[o]
		amount := q4(decimal.Min(acct.RefillAmount, acct.FreeQuota.Sub(acct.FreeCredits)))
		if !amount.IsPositive() {
			return nil
		}
		recordTransfer(p, acct, accts[platform(models.PlatformAccountRefill)], transfer{
			owner: o, creditType: models.CreditFree, amount: amount, income: true,
			eventType: models.EventRefill, txType: models.TxRefill,
			upstreamType: models.UpstreamScheduler, upstreamTxID: models.NewID(),
			note: "Daily free credits refill of " + amount.StringFixed(4),
		})
		added = amount
		return nil
	})
	if err != nil {
		return decimal.Zero, err
	}
	return added, nil
}

// RefillAll refills every account below its free quota, each in its own
// transaction, and returns how many were refilled. Failures do not stop
// the run; they are returned joined.
func (l *Ledger) RefillAll(ctx context.Context) (int, error) {
	var due []models.CreditAccount
	err := l.db.WithContext(ctx).Distinct("owner_type", "owner_id").
		Where("refill_amount > 0 AND free_credits < free_quota").Find(&due).Error
	if err != nil {
		return 0, err
	}
	n := 0
	var errs []error
	for _, a := range due {
		added, err := l.Refill(ctx, a.OwnerType, a.OwnerID)
		if err != nil {
			errs = append(errs, fmt.Errorf("refill %s %s: %w", a.OwnerType, a.OwnerID, err))
			continue
		}
		if added.IsPositive() {
			n++
		}
	}
	return n, errors.Join(errs...)
}

// IssuePlanCredits grants a team permanent credits from the plan credit
// account.
func (l *Ledger) IssuePlanCredits(ctx context.Context, teamID string, amount decimal.Decimal) (*models.CreditAccount, error) {
	return l.issuePlanCredits(ctx, l.db, teamID, amount)
}

func (l *Ledger) issuePlanCredits(ctx context.Context, db *gorm.DB, teamID string, amount decimal.Decimal) (*models.CreditAccount, error) {
	amount, err := positive(amount, "plan credit")
	if err != nil {
		return nil, err
	}
	return l.transfer(ctx, db, transfer{
		owner: owner{models.OwnerTeam, teamID}, platform: models.PlatformAccountPlanCredit,
		creditType: models.CreditPermanent, amount: amount, income: true,
		eventType: models.EventPlanCredit, txType: models.TxPlanCredit,
		upstreamType: models.UpstreamScheduler, upstreamTxID: models.NewID(),
		note: "Monthly plan credit issue",
	})
}

// IssueDuePlanCredits grants the monthly credits of every paid team whose
// next issue is due within two hours and whose plan has not expired, then
// moves its next issue one month past the scheduled time. Each team is
// processed in its own transaction holding the team row (SKIP LOCKED, so
// concurrent schedulers never pay twice). Failed teams are skipped for
// this run and their errors returned joined.
func (l *Ledger) IssueDuePlanCredits(ctx context.Context) (int, error) {
	now := time.Now().UTC()
	cutoff := now.Add(2 * time.Hour)
	issued := 0
	var failed []string
	var errs []error
	for {
		var team models.Team
		granted := false
		err := l.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			q := tx.Clauses(clause.Locking{Strength: "UPDATE", Options: "SKIP LOCKED"}).
				Where("plan IN ? AND next_credit_issue_at <= ? AND (plan_expires_at IS NULL OR plan_expires_at > ?)",
					[]string{models.PlanPro, models.PlanMax}, cutoff, now)
			if len(failed) > 0 {
				q = q.Where("id NOT IN ?", failed)
			}
			if err := q.Limit(1).Find(&team).Error; err != nil || team.ID == "" {
				return err
			}
			if amount := models.PlanConfigFor(team.Plan).MonthlyPermanentCredits; amount.IsPositive() {
				if _, err := l.issuePlanCredits(ctx, tx, team.ID, amount); err != nil {
					return err
				}
				granted = true
			}
			// The next issue follows the scheduled time, not this run.
			return tx.Model(&models.Team{}).Where("id = ?", team.ID).
				Update("next_credit_issue_at", addMonth(*team.NextCreditIssueAt)).Error
		})
		switch {
		case err != nil && team.ID == "":
			return issued, errors.Join(append(errs, err)...)
		case err != nil:
			// Python retried the same team forever; skip it for this run.
			failed = append(failed, team.ID)
			errs = append(errs, fmt.Errorf("issue plan credits to team %s: %w", team.ID, err))
		case team.ID == "":
			return issued, errors.Join(errs...)
		case granted:
			issued++
		}
	}
}

// addMonth returns the same day and time one month later, in UTC. When the
// day does not exist in the next month (Jan 31), it returns midnight of the
// first day of the month after (Mar 1), like Python's add_month.
func addMonth(t time.Time) time.Time {
	t = t.UTC()
	next := t.AddDate(0, 1, 0)
	if next.Day() != t.Day() {
		// AddDate overflowed into the month after.
		return time.Date(next.Year(), next.Month(), 1, 0, 0, 0, 0, time.UTC)
	}
	return next
}

// ExpenseMedia charges a team for a media generation made through the API
// outside any agent run (avatars); upstreamTxID is the caller's
// idempotency key. Only the platform fee applies on top of amount.
func (l *Ledger) ExpenseMedia(ctx context.Context, teamID, userID, upstreamTxID string, amount decimal.Decimal) (*models.CreditEvent, error) {
	return l.Expense(ctx, Expense{
		Kind: ExpenseMedia, TeamID: teamID, UserID: userID,
		UpstreamType: models.UpstreamAPI, UpstreamTxID: upstreamTxID, Amount: amount,
	})
}

// UpdateDailyQuota changes the free quota and/or the daily refill of an
// account (nil keeps the current value). The refill may not exceed the
// quota and a note is required. No event is recorded.
func (l *Ledger) UpdateDailyQuota(ctx context.Context, ownerType models.OwnerType, ownerID string, freeQuota, refillAmount *decimal.Decimal, note string) (*models.CreditAccount, error) {
	if freeQuota == nil && refillAmount == nil {
		return nil, invalid("at least one of free_quota or refill_amount must be provided")
	}
	if note == "" {
		return nil, invalid("quota update requires a note explaining the reason")
	}
	if _, err := l.Account(ctx, ownerType, ownerID); err != nil {
		return nil, err
	}
	var out *models.CreditAccount
	err := l.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		o := owner{ownerType, ownerID}
		accts, _, err := loadAccounts(tx, o, nil)
		if err != nil {
			return err
		}
		a := accts[o]
		if a == nil {
			return models.ErrNotFound
		}
		quota, refill := a.FreeQuota, a.RefillAmount
		if freeQuota != nil {
			if !freeQuota.IsPositive() {
				return invalid("daily quota must be positive")
			}
			quota = q4(*freeQuota)
		}
		if refillAmount != nil {
			if refillAmount.IsNegative() {
				return invalid("refill amount cannot be negative")
			}
			refill = q4(*refillAmount)
		}
		if refill.GreaterThan(quota) {
			return invalid("refill amount cannot exceed daily quota")
		}
		a.FreeQuota, a.RefillAmount, a.UpdatedAt = quota, refill, time.Now().UTC()
		out = a
		return tx.Model(a).Updates(map[string]any{"free_quota": quota, "refill_amount": refill, "updated_at": a.UpdatedAt}).Error
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// Event returns a credit event by id or models.ErrNotFound.
func (l *Ledger) Event(ctx context.Context, id string) (*models.CreditEvent, error) {
	return models.GetCreditEvent(ctx, l.db, id)
}

// EventByUpstream returns the event of an upstream transaction id;
// upstreamType "" matches any type.
func (l *Ledger) EventByUpstream(ctx context.Context, upstreamType models.UpstreamType, upstreamTxID string) (*models.CreditEvent, error) {
	return models.GetCreditEventByUpstream(ctx, l.db, upstreamType, upstreamTxID)
}

// UpdateEventNote sets (or clears, with "") the note of an event.
func (l *Ledger) UpdateEventNote(ctx context.Context, id, note string) (*models.CreditEvent, error) {
	var e models.CreditEvent
	res := l.db.WithContext(ctx).Model(&e).Clauses(clause.Returning{}).
		Where("id = ?", id).Update("note", sp(note))
	if res.Error != nil {
		return nil, res.Error
	}
	if res.RowsAffected == 0 {
		return nil, models.ErrNotFound
	}
	return &e, nil
}

// EventFilter narrows an event listing; zero fields match everything.
type EventFilter struct {
	Direction models.Direction
	EventType models.EventType
	// Since and Until bound created_at as [Since, Until) (ListEvents only).
	Since, Until *time.Time
}

func (f EventFilter) apply(q *gorm.DB) *gorm.DB {
	if f.Direction != "" {
		q = q.Where("direction = ?", f.Direction)
	}
	if f.EventType != "" {
		q = q.Where("event_type = ?", f.EventType)
	}
	return q
}

// Page is one page of a cursor listing. NextCursor is the id to pass as
// cursor for the next page.
type Page[T any] struct {
	Items      []T     `json:"items"`
	NextCursor *string `json:"next_cursor"`
	HasMore    bool    `json:"has_more"`
}

const defaultPageSize = 20

// page fetches limit+1 rows of q to tell whether more follow. alwaysCursor
// sets the cursor even on the last page (ascending feeds that are polled).
func page[T any](ctx context.Context, q *gorm.DB, limit int, alwaysCursor bool, id func(*T) string) (Page[T], error) {
	if limit <= 0 {
		limit = defaultPageSize
	}
	rows := []T{}
	if err := q.WithContext(ctx).Limit(limit + 1).Find(&rows).Error; err != nil {
		return Page[T]{}, err
	}
	p := Page[T]{Items: rows, HasMore: len(rows) > limit}
	if p.HasMore {
		p.Items = rows[:limit]
	}
	if n := len(p.Items); n > 0 && (p.HasMore || alwaysCursor) {
		p.NextCursor = sp(id(&p.Items[n-1]))
	}
	return p, nil
}

func eventID(e *models.CreditEvent) string    { return e.ID }
func txID(t *models.CreditTransaction) string { return t.ID }

// newest orders q by id descending, after the cursor.
func newest(q *gorm.DB, cursor string) *gorm.DB {
	if cursor != "" {
		q = q.Where("id < ?", cursor)
	}
	return q.Order("id DESC")
}

// ListTeamEvents lists a team account's events, newest first. It returns
// models.ErrNotFound when the team has no account.
func (l *Ledger) ListTeamEvents(ctx context.Context, teamID string, f EventFilter, cursor string, limit int) (Page[models.CreditEvent], error) {
	acct, err := l.FindAccount(ctx, models.OwnerTeam, teamID)
	if err != nil {
		return Page[models.CreditEvent]{}, err
	}
	q := f.apply(l.db.Model(&models.CreditEvent{}).Where("account_id = ?", acct.ID))
	return page(ctx, newest(q, cursor), limit, false, eventID)
}

// ListEvents lists all events, oldest first (an export feed). The cursor is
// set whenever the page is not empty, so a poller can resume.
func (l *Ledger) ListEvents(ctx context.Context, f EventFilter, cursor string, limit int) (Page[models.CreditEvent], error) {
	q := f.apply(l.db.Model(&models.CreditEvent{}))
	if f.Since != nil {
		q = q.Where("created_at >= ?", *f.Since)
	}
	if f.Until != nil {
		q = q.Where("created_at < ?", *f.Until)
	}
	if cursor != "" {
		q = q.Where("id > ?", cursor)
	}
	return page(ctx, q.Order("id"), limit, true, eventID)
}

// ListTransactions lists an account's transactions, newest first.
func (l *Ledger) ListTransactions(ctx context.Context, accountID, cursor string, limit int) (Page[models.CreditTransaction], error) {
	q := l.db.Model(&models.CreditTransaction{}).Where("account_id = ?", accountID)
	return page(ctx, newest(q, cursor), limit, false, txID)
}

// EventTransactions returns the transactions (legs) of an event.
func (l *Ledger) EventTransactions(ctx context.Context, eventID string) ([]models.CreditTransaction, error) {
	var txs []models.CreditTransaction
	err := l.db.WithContext(ctx).Where("event_id = ?", eventID).Order("id").Find(&txs).Error
	return txs, err
}
