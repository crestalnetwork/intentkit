// Package credit is the credit ledger: team, agent, user and platform
// accounts with double-entry events, the billing of agent runs and the
// account operations (recharge, reward, refill, ...).
//
// Every operation is one database transaction of two statements. The
// first locks the one account whose balance the operation reads or spends
// (the payer of a charge, the owner of a recharge, ...) with SELECT ...
// FOR UPDATE, so its free → reward → permanent split stays consistent
// under concurrent charges. The second writes everything: the event, its
// transactions and the balance changes of all accounts, locking the
// credited accounts in id order. The shared platform accounts every charge
// credits are therefore locked only for that statement and the commit,
// and lock waits always follow one order: subject first, then credited
// accounts by id.
//
// Accounts are created lazily in a separate short transaction, serialized
// per owner with an advisory lock (credit_accounts has no unique owner
// constraint), and the operation retried.
package credit

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"time"

	"github.com/shopspring/decimal"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"gorm.io/gorm/schema"

	"github.com/crestalnetwork/intentkit/server/models"
)

var (
	// ErrDuplicate rejects an event whose upstream transaction id was
	// already recorded (the idempotency key of every operation).
	ErrDuplicate = errors.New("credit: duplicate upstream transaction")
	// ErrInvalid rejects invalid arguments (wrapped with the reason).
	ErrInvalid = errors.New("credit: invalid argument")
)

// errMissingAccounts aborts a posting whose accounts do not all exist yet.
var errMissingAccounts = errors.New("credit: missing accounts")

func invalid(msg string) error { return fmt.Errorf("%w: %s", ErrInvalid, msg) }

// Ledger posts credit events. It is safe for concurrent use.
type Ledger struct {
	db             *gorm.DB
	settings       *models.Settings
	paymentEnabled bool
	// platforms remembers the platform accounts known to exist.
	platforms sync.Map
}

// NewLedger returns a ledger over db. With payment disabled an expense
// posted to the ledger is recorded fully discounted (zero total), as in the
// Python service; Billing skips the ledger altogether in that case.
func NewLedger(db *gorm.DB, settings *models.Settings, paymentEnabled bool) *Ledger {
	if settings == nil {
		settings = models.NewSettings(db)
	}
	return &Ledger{db: db, settings: settings, paymentEnabled: paymentEnabled}
}

// q4 rounds to 4 decimal places, half away from zero (Python ROUND_HALF_UP).
func q4(d decimal.Decimal) decimal.Decimal { return d.Round(4) }

// percent returns d*p/100 rounded to 4 places.
func percent(d, p decimal.Decimal) decimal.Decimal { return q4(d.Mul(p).Shift(-2)) }

// share returns a*b/c rounded to 4 places from the exact quotient. Python
// rounds a 28-digit quotient instead; the two differ only when digits 5 to
// 28 sit on a rounding tie, which 4-place amounts do not produce.
func share(a, b, c decimal.Decimal) decimal.Decimal { return a.Mul(b).DivRound(c, 4) }

// sp returns s as a nullable column value ("" is NULL).
func sp(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// creditTypes lists the credit types in spending order.
var creditTypes = [...]models.CreditType{models.CreditFree, models.CreditReward, models.CreditPermanent}

// split is an amount broken down by credit type.
type split struct {
	Free, Reward, Permanent decimal.Decimal
}

// at returns the part of s of credit type t.
func (s *split) at(t models.CreditType) *decimal.Decimal {
	switch t {
	case models.CreditFree:
		return &s.Free
	case models.CreditReward:
		return &s.Reward
	}
	return &s.Permanent
}

// only puts amount on one credit type.
func only(t models.CreditType, amount decimal.Decimal) split {
	var s split
	*s.at(t) = amount
	return s
}

func (s split) sub(o split) split {
	return split{s.Free.Sub(o.Free), s.Reward.Sub(o.Reward), s.Permanent.Sub(o.Permanent)}
}

// types returns the credit types with a positive part, in spending order.
func (s split) types() []models.CreditType {
	out := []models.CreditType{}
	for _, t := range creditTypes {
		if s.at(t).IsPositive() {
			out = append(out, t)
		}
	}
	return out
}

// buckets returns the balance, total income and total expense columns of
// credit type t on a.
func buckets(a *models.CreditAccount, t models.CreditType) (balance, income, expense *decimal.Decimal) {
	switch t {
	case models.CreditFree:
		return &a.FreeCredits, &a.TotalFreeIncome, &a.TotalFreeExpense
	case models.CreditReward:
		return &a.RewardCredits, &a.TotalRewardIncome, &a.TotalRewardExpense
	}
	return &a.Credits, &a.TotalPermanentIncome, &a.TotalPermanentExpense
}

// owner identifies an account by its owner.
type owner struct {
	typ models.OwnerType
	id  string
}

func platform(id string) owner { return owner{models.OwnerPlatform, id} }

// change is one account's movement within a posting.
type change struct {
	acct            *models.CreditAccount
	in, out         split
	income, expense bool
}

// posting collects what one operation writes: account changes, the event
// and its transactions. Its methods also apply the changes to the locked
// in-memory accounts, so balances read afterwards equal the stored ones.
type posting struct {
	now     time.Time
	eventID string
	changes []*change
	event   *models.CreditEvent
	txs     []models.CreditTransaction
}

func newPosting() *posting {
	return &posting{now: time.Now().UTC(), eventID: models.NewID()}
}

func (p *posting) changeOf(a *models.CreditAccount) *change {
	for _, c := range p.changes {
		if c.acct == a {
			return c
		}
	}
	c := &change{acct: a}
	p.changes = append(p.changes, c)
	return c
}

func (p *posting) touch(a *models.CreditAccount) {
	a.LastEventID = &p.eventID
	a.UpdatedAt = p.now
}

// income credits the positive amounts of s to a. Like Python's
// income_in_session, non-positive amounts (rounding residue) are skipped
// and income_at is set regardless.
func (p *posting) income(a *models.CreditAccount, s split) {
	c := p.changeOf(a)
	c.income = true
	for _, t := range creditTypes {
		v := *s.at(t)
		if !v.IsPositive() {
			continue
		}
		v = q4(v)
		balance, income, _ := buckets(a, t)
		*balance = balance.Add(v)
		*income = income.Add(v)
		*c.in.at(t) = c.in.at(t).Add(v)
		a.TotalIncome = a.TotalIncome.Add(v)
	}
	a.IncomeAt = &p.now
	p.touch(a)
}

// expense debits amount of credit type t from a without a balance check
// (Python's deduction_in_session).
func (p *posting) expense(a *models.CreditAccount, t models.CreditType, amount decimal.Decimal) {
	c := p.changeOf(a)
	c.expense = true
	v := q4(amount)
	balance, _, expense := buckets(a, t)
	*balance = balance.Sub(v)
	*expense = expense.Add(v)
	*c.out.at(t) = c.out.at(t).Add(v)
	a.TotalExpense = a.TotalExpense.Add(v)
	a.ExpenseAt = &p.now
	p.touch(a)
}

// spend debits a positive amount from a in credit type order free →
// reward → permanent (Python's expense_in_session) and returns the amount
// taken per type. Permanent credits absorb any shortfall and may go
// negative: a run in progress is never interrupted.
func (p *posting) spend(a *models.CreditAccount, amount decimal.Decimal) split {
	var s split
	left := amount
	for _, t := range creditTypes[:2] {
		balance, _, _ := buckets(a, t)
		if left.LessThanOrEqual(*balance) {
			*s.at(t), left = left, decimal.Zero
			break
		}
		if balance.IsPositive() {
			*s.at(t), left = *balance, q4(left.Sub(*balance))
		}
	}
	s.Permanent = left
	for _, t := range s.types() {
		p.expense(a, t, *s.at(t))
	}
	return s
}

// newEvent starts the posting's event with the column defaults of the
// Python model: numeric columns declared default=0 start at zero, the
// others are NULL.
func (p *posting) newEvent(acct *models.CreditAccount, t models.EventType, up models.UpstreamType, upstreamTxID string, dir models.Direction) *models.CreditEvent {
	p.event = &models.CreditEvent{
		ID:                  p.eventID,
		AccountID:           acct.ID,
		EventType:           t,
		UpstreamType:        up,
		UpstreamTxID:        upstreamTxID,
		Direction:           dir,
		CreditTypes:         models.StringArray{},
		BaseDiscountAmount:  new(decimal.Zero),
		BaseOriginalAmount:  new(decimal.Zero),
		BaseLLMAmount:       new(decimal.Zero),
		BaseToolAmount:      new(decimal.Zero),
		BaseFreeAmount:      new(decimal.Zero),
		BaseRewardAmount:    new(decimal.Zero),
		BasePermanentAmount: new(decimal.Zero),
		FeePlatformAmount:   new(decimal.Zero),
		FeeDevAmount:        new(decimal.Zero),
		FreeAmount:          new(decimal.Zero),
		RewardAmount:        new(decimal.Zero),
		PermanentAmount:     new(decimal.Zero),
		CreatedAt:           p.now,
	}
	return p.event
}

// setOwnerOnEvent records the user or team owning the event's account.
func setOwnerOnEvent(e *models.CreditEvent, o owner) {
	switch o.typ {
	case models.OwnerUser:
		e.UserID = &o.id
	case models.OwnerTeam:
		e.TeamID = &o.id
	}
}

// addTx records one leg of the event.
func (p *posting) addTx(accountID string, typ models.TransactionType, side models.CreditDebit, amount decimal.Decimal, t models.CreditType, s split) {
	p.txs = append(p.txs, models.CreditTransaction{
		ID:              models.NewID(),
		AccountID:       accountID,
		EventID:         p.eventID,
		TxType:          typ,
		CreditDebit:     side,
		ChangeAmount:    amount,
		FreeAmount:      s.Free,
		RewardAmount:    s.Reward,
		PermanentAmount: s.Permanent,
		CreditType:      t,
		CreatedAt:       p.now,
	})
}

// write records the posting with one statement: the event, its
// transactions and the balance changes. The changed rows are locked in id
// order first (the lock CTE), so concurrent postings that credit the same
// accounts wait on each other in one order and cannot deadlock; those
// locks are held only for this statement and the commit. A duplicate
// upstream id fails the whole statement.
func (p *posting) write(tx *gorm.DB) error {
	var ctes []string
	var args []any
	if p.event != nil {
		sql, a := insertSQL(tx, p.event)
		ctes, args = append(ctes, "e AS ("+sql+")"), append(args, a...)
	}
	if len(p.txs) > 0 {
		sql, a := insertSQL(tx, &p.txs)
		ctes, args = append(ctes, "t AS ("+sql+")"), append(args, a...)
	}
	main := "SELECT 1"
	if len(p.changes) > 0 {
		ids := make([]string, len(p.changes))
		for i, c := range p.changes {
			ids[i] = c.acct.ID
		}
		ctes = append(ctes, "l AS MATERIALIZED (SELECT id FROM credit_accounts WHERE id IN ? ORDER BY id FOR UPDATE)")
		args = append(args, ids)
		var a []any
		main, a = p.updateSQL()
		args = append(args, a...)
	} else if len(ctes) == 0 {
		return nil
	}
	res := tx.Exec("WITH "+strings.Join(ctes, ", ")+" "+main, args...)
	if errors.Is(res.Error, gorm.ErrDuplicatedKey) {
		return ErrDuplicate
	}
	if res.Error != nil {
		return fmt.Errorf("write credit posting: %w", res.Error)
	}
	if len(p.changes) > 0 && res.RowsAffected != int64(len(p.changes)) {
		return fmt.Errorf("update credit accounts: %d of %d rows updated", res.RowsAffected, len(p.changes))
	}
	return nil
}

// updateSQL renders the balance update of the changed accounts, joined to
// the lock CTE. Deltas are relative, like Python's updates.
func (p *posting) updateSQL() (string, []any) {
	var values strings.Builder
	args := []any{p.eventID, p.now}
	for i, c := range p.changes {
		if i > 0 {
			values.WriteString(", ")
		}
		values.WriteString("(?::varchar, ?::numeric, ?::numeric, ?::numeric, ?::numeric, ?::numeric, ?::numeric, ?::timestamptz, ?::timestamptz)")
		var incomeAt, expenseAt any
		if c.income {
			incomeAt = p.now
		}
		if c.expense {
			expenseAt = p.now
		}
		args = append(args, c.acct.ID, c.in.Free, c.in.Reward, c.in.Permanent,
			c.out.Free, c.out.Reward, c.out.Permanent, incomeAt, expenseAt)
	}
	return `UPDATE credit_accounts AS a SET
	free_credits = a.free_credits + v.in_free - v.out_free,
	reward_credits = a.reward_credits + v.in_reward - v.out_reward,
	credits = a.credits + v.in_perm - v.out_perm,
	total_income = a.total_income + v.in_free + v.in_reward + v.in_perm,
	total_free_income = a.total_free_income + v.in_free,
	total_reward_income = a.total_reward_income + v.in_reward,
	total_permanent_income = a.total_permanent_income + v.in_perm,
	total_expense = a.total_expense + v.out_free + v.out_reward + v.out_perm,
	total_free_expense = a.total_free_expense + v.out_free,
	total_reward_expense = a.total_reward_expense + v.out_reward,
	total_permanent_expense = a.total_permanent_expense + v.out_perm,
	income_at = COALESCE(v.income_at, a.income_at),
	expense_at = COALESCE(v.expense_at, a.expense_at),
	last_event_id = ?,
	updated_at = ?
FROM l JOIN (VALUES ` + values.String() + `) AS v(id, in_free, in_reward, in_perm, out_free, out_reward, out_perm, income_at, expense_at) ON v.id = l.id
WHERE a.id = l.id`, args
}

// schemaCache caches the parsed GORM schemas of insertSQL.
var schemaCache sync.Map

// insertSQL renders an INSERT of every column of rows (a pointer to a
// model or to a slice of models) for use in a WITH clause.
func insertSQL(db *gorm.DB, rows any) (string, []any) {
	rv := reflect.Indirect(reflect.ValueOf(rows))
	typ := rv.Type()
	if rv.Kind() == reflect.Slice {
		typ = typ.Elem()
	} else {
		rv = reflect.Append(reflect.MakeSlice(reflect.SliceOf(typ), 0, 1), rv)
	}
	s, err := schema.Parse(reflect.New(typ).Interface(), &schemaCache, db.NamingStrategy)
	if err != nil {
		// The credit models are static; a parse failure is a programming error.
		panic(fmt.Sprintf("credit: parse %s: %v", typ, err))
	}
	var cols []*schema.Field
	for _, f := range s.Fields {
		if f.DBName != "" {
			cols = append(cols, f)
		}
	}
	names := make([]string, len(cols))
	for i, f := range cols {
		names[i] = f.DBName
	}
	row := "(" + strings.TrimSuffix(strings.Repeat("?, ", len(cols)), ", ") + ")"
	rowSQL := make([]string, rv.Len())
	args := make([]any, 0, rv.Len()*len(cols))
	for i := range rv.Len() {
		rowSQL[i] = row
		for _, f := range cols {
			v, _ := f.ValueOf(context.Background(), rv.Index(i))
			args = append(args, v)
		}
	}
	return "INSERT INTO " + s.Table + " (" + strings.Join(names, ", ") + ") VALUES " + strings.Join(rowSQL, ", "), args
}

// accounts maps the accounts of a posting by owner.
type accounts map[owner]*models.CreditAccount

// loadAccounts locks the subject's account (the one whose balance the
// posting reads or spends) and loads the other user, team and agent
// accounts without a lock; platform accounts are referenced by their fixed
// ids. It reports the owners that have no account.
func loadAccounts(tx *gorm.DB, subject owner, others []owner) (accounts, []owner, error) {
	sql := `WITH s AS (SELECT * FROM credit_accounts WHERE owner_type = ? AND owner_id = ?
	ORDER BY created_at, id LIMIT 1 FOR UPDATE) SELECT * FROM s`
	args := []any{subject.typ, subject.id}
	accts := accounts{}
	var pairs [][]any
	for _, o := range others {
		if o.typ == models.OwnerPlatform {
			accts[o] = &models.CreditAccount{ID: o.id, OwnerType: o.typ, OwnerID: o.id}
		} else {
			pairs = append(pairs, []any{o.typ, o.id})
		}
	}
	if len(pairs) > 0 {
		sql += ` UNION ALL SELECT * FROM credit_accounts WHERE (owner_type, owner_id) IN ?`
		args = append(args, pairs)
	}
	var rows []models.CreditAccount
	if err := tx.Raw(sql, args...).Scan(&rows).Error; err != nil {
		return nil, nil, fmt.Errorf("load credit accounts: %w", err)
	}
	for i := range rows {
		r := &rows[i]
		k := owner{r.OwnerType, r.OwnerID}
		// Legacy rows may hold duplicate accounts per owner (the Python
		// get-or-create is racy); the oldest one is the owner's account.
		if cur, ok := accts[k]; !ok || r.CreatedAt.Before(cur.CreatedAt) {
			accts[k] = r
		}
	}
	var missing []owner
	for _, o := range append([]owner{subject}, others...) {
		if _, ok := accts[o]; !ok {
			missing = append(missing, o)
		}
	}
	return accts, missing, nil
}

// post runs build in a transaction on db (a savepoint when db is already a
// transaction) with the subject's account locked and the other accounts
// loaded, then writes what build recorded. Missing accounts are created
// first and the posting retried once; the caller's transaction, if any,
// must not hold credit account locks.
func (l *Ledger) post(ctx context.Context, db *gorm.DB, subject owner, others []owner, build func(p *posting, accts accounts) error) (*posting, error) {
	if err := l.ensurePlatformAccounts(ctx, others); err != nil {
		return nil, err
	}
	for retried := false; ; retried = true {
		var p *posting
		var missing []owner
		err := db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			accts, miss, err := loadAccounts(tx, subject, others)
			if err != nil {
				return err
			}
			if len(miss) > 0 {
				missing = miss
				return errMissingAccounts
			}
			p = newPosting()
			if err := build(p, accts); err != nil {
				return err
			}
			return p.write(tx)
		})
		if errors.Is(err, errMissingAccounts) {
			if retried {
				return nil, fmt.Errorf("%w: %v", err, missing)
			}
			for _, o := range missing {
				if err := l.ensureAccount(ctx, o); err != nil {
					return nil, err
				}
			}
			continue
		}
		if err != nil {
			return nil, err
		}
		return p, nil
	}
}

// ensurePlatformAccounts creates the platform accounts among owners once
// per ledger, so postings can update them by id without a lookup.
func (l *Ledger) ensurePlatformAccounts(ctx context.Context, owners []owner) error {
	for _, o := range owners {
		if o.typ != models.OwnerPlatform {
			continue
		}
		if _, ok := l.platforms.Load(o.id); ok {
			continue
		}
		if err := createPlatformAccount(l.db.WithContext(ctx), o.id, time.Now().UTC()); err != nil {
			return err
		}
		l.platforms.Store(o.id, true)
	}
	return nil
}

// ensureAccount creates the owner's account if it has none, in its own
// transaction. Team and user accounts start with their daily free quota,
// recorded as an initial refill from the platform refill account.
func (l *Ledger) ensureAccount(ctx context.Context, o owner) error {
	return l.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		p := newPosting()
		if o.typ == models.OwnerPlatform {
			// Platform accounts have fixed ids: the primary key dedupes.
			return createPlatformAccount(tx, o.id, p.now)
		}
		// No unique constraint on the owner: serialize creators per owner.
		if err := tx.Exec("SELECT pg_advisory_xact_lock(hashtextextended(?, 0))",
			"credit_account:"+string(o.typ)+":"+o.id).Error; err != nil {
			return fmt.Errorf("lock credit account owner: %w", err)
		}
		var n int64
		if err := tx.Model(&models.CreditAccount{}).
			Where("owner_type = ? AND owner_id = ?", o.typ, o.id).Count(&n).Error; err != nil {
			return err
		}
		if n > 0 {
			return nil
		}
		quota, refill, err := l.initialQuota(ctx, tx, o)
		if err != nil {
			return err
		}
		acct := newAccount(o, quota, refill, p.now)
		if err := tx.Create(acct).Error; err != nil {
			return err
		}
		if !quota.IsPositive() {
			return nil
		}
		// The first refill fills the quota from the platform refill account.
		if err := createPlatformAccount(tx, models.PlatformAccountRefill, p.now); err != nil {
			return err
		}
		recordTransfer(p, acct, &models.CreditAccount{ID: models.PlatformAccountRefill}, transfer{
			owner: o, creditType: models.CreditFree, amount: quota, income: true,
			eventType: models.EventRefill, txType: models.TxRefill,
			upstreamType: models.UpstreamInitializer, upstreamTxID: acct.ID,
			note: "Initial refill",
		})
		return p.write(tx)
	})
}

func createPlatformAccount(tx *gorm.DB, id string, now time.Time) error {
	acct := newAccount(platform(id), decimal.Zero, decimal.Zero, now)
	if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(acct).Error; err != nil {
		return fmt.Errorf("create platform account %s: %w", id, err)
	}
	return nil
}

// newAccount returns an empty account; platform accounts use their owner
// id as account id.
func newAccount(o owner, quota, refill decimal.Decimal, now time.Time) *models.CreditAccount {
	id := models.NewID()
	if o.typ == models.OwnerPlatform {
		id = o.id
	}
	return &models.CreditAccount{
		ID:           id,
		OwnerType:    o.typ,
		OwnerID:      o.id,
		FreeQuota:    quota,
		RefillAmount: refill,
		IncomeAt:     &now,
		CreatedAt:    now,
		UpdatedAt:    now,
	}
}

// initialQuota is the daily free quota and refill of a new account: from
// the team's plan for teams, the payment settings for users, none for
// agents and platform accounts.
func (l *Ledger) initialQuota(ctx context.Context, tx *gorm.DB, o owner) (quota, refill decimal.Decimal, err error) {
	switch o.typ {
	case models.OwnerTeam:
		var plans []string
		if err := tx.Model(&models.Team{}).Where("id = ?", o.id).Limit(1).Pluck("plan", &plans).Error; err != nil {
			return quota, refill, err
		}
		plan := models.PlanNone
		if len(plans) > 0 {
			plan = plans[0]
		}
		cfg := models.PlanConfigFor(plan)
		return cfg.FreeQuota, cfg.RefillAmount, nil
	case models.OwnerUser:
		pay := l.settings.Payment(ctx)
		return q4(pay.FreeQuota), q4(pay.RefillAmount), nil
	}
	return decimal.Zero, decimal.Zero, nil
}

// ExpenseKind is the billed item of an expense.
type ExpenseKind int

// Expense kinds. Each bills its base amount to its own platform account.
const (
	// ExpenseMessage is a model call of an agent run.
	ExpenseMessage ExpenseKind = iota
	// ExpenseTool is a tool call (flat price, metered cost or an LLM call
	// the tool made).
	ExpenseTool
	// ExpenseMemory is a summarization of the conversation.
	ExpenseMemory
	// ExpenseMedia is a direct API media generation (no agent).
	ExpenseMedia
)

// baseColumn names the event column that records an expense's base amount.
type baseColumn int

const (
	baseNone baseColumn = iota
	baseLLM
	baseTool
)

// expenseSpec is what distinguishes the expense kinds. The flags replicate
// what the Python service stores per kind.
type expenseSpec struct {
	event   models.EventType
	account string                 // platform account receiving the base
	receive models.TransactionType // its transaction type
	base    baseColumn
	// zeroDevFees stores zero developer fee parts (NULL otherwise).
	zeroDevFees bool
	// listCreditType lists the credit type of a zero charge in
	// credit_types (empty otherwise).
	listCreditType bool
}

var expenseSpecs = map[ExpenseKind]expenseSpec{
	ExpenseMessage: {event: models.EventMessage, account: models.PlatformAccountMessage, receive: models.TxReceiveBaseLLM, base: baseLLM},
	ExpenseTool:    {event: models.EventToolCall, account: models.PlatformAccountTool, receive: models.TxReceiveBaseTool, base: baseTool, zeroDevFees: true},
	ExpenseMemory:  {event: models.EventMemory, account: models.PlatformAccountMemory, receive: models.TxReceiveBaseMemory, base: baseLLM},
	ExpenseMedia:   {event: models.EventMedia, account: models.PlatformAccountMedia, receive: models.TxReceiveBaseMedia, zeroDevFees: true, listCreditType: true},
}

// Expense is one billed item, paid by a team.
type Expense struct {
	Kind   ExpenseKind
	TeamID string
	// Agent identifies the run on the usage event; media may omit it.
	Agent  *models.Agent
	UserID string
	// UpstreamType and UpstreamTxID identify the item; a second expense
	// with the same pair fails with ErrDuplicate.
	UpstreamType   models.UpstreamType
	UpstreamTxID   string
	MessageID      string
	StartMessageID string
	ToolCallID     string
	ToolName       string
	Model          string
	// Amount is the base price in credits, before discount and fees.
	Amount decimal.Decimal
}

// fees is the price breakdown of an expense.
type fees struct {
	original, discount, base, platform, total decimal.Decimal
}

// computeFees applies the platform fee to the discounted base price.
func computeFees(baseOriginal decimal.Decimal, paymentEnabled bool, platformPct decimal.Decimal) fees {
	f := fees{original: baseOriginal}
	if !paymentEnabled {
		// Payment off: the whole amount is discounted.
		f.discount = baseOriginal
	}
	f.base = f.original.Sub(f.discount)
	f.platform = percent(f.base, platformPct)
	f.total = q4(f.base.Add(f.platform))
	return f
}

// allocate splits fee across credit types in proportion to what was paid
// from each; permanent takes the remainder so the parts sum to fee.
func allocate(fee, total decimal.Decimal, paid split) split {
	var s split
	if !fee.IsPositive() || !total.IsPositive() {
		return s
	}
	s.Free = share(paid.Free, fee, total)
	s.Reward = share(paid.Reward, fee, total)
	s.Permanent = q4(fee.Sub(s.Free).Sub(s.Reward))
	return s
}

// Expense charges a team for one item: it debits the team (free → reward →
// permanent), credits the base to the kind's platform account, the
// platform fee to the fee account, and
// records the event with one transaction per leg. A zero total still
// records the event.
//
// The Python service keeps one copy of this flow per kind on purpose; here
// the kinds differ only by data (expenseSpecs).
func (l *Ledger) Expense(ctx context.Context, x Expense) (*models.CreditEvent, error) {
	spec, ok := expenseSpecs[x.Kind]
	if !ok {
		return nil, invalid("unknown expense kind")
	}
	if x.TeamID == "" || x.UpstreamTxID == "" {
		return nil, invalid("expense needs a paying team and an upstream id")
	}
	original := q4(x.Amount)
	if original.IsNegative() {
		return nil, invalid("expense amount must be non-negative")
	}
	f := computeFees(original, l.paymentEnabled, q4(l.settings.Payment(ctx).FeePlatformPercentage))

	payer := owner{models.OwnerTeam, x.TeamID}
	var credited []owner
	if f.total.IsPositive() {
		credited = []owner{platform(spec.account), platform(models.PlatformAccountFee)}
	}

	p, err := l.post(ctx, l.db, payer, credited, func(p *posting, accts accounts) error {
		team := accts[payer]
		var paid split
		if f.total.IsPositive() {
			paid = p.spend(team, f.total)
		}
		used := paid.types()
		// The event's credit type is the most durable type it spent.
		creditType := models.CreditFree
		if len(used) > 0 {
			creditType = used[len(used)-1]
		}
		feePlatform := allocate(f.platform, f.total, paid)
		base := paid.sub(feePlatform)

		if f.total.IsPositive() {
			p.income(accts[platform(spec.account)], base)
			p.income(accts[platform(models.PlatformAccountFee)], feePlatform)
			p.addTx(team.ID, models.TxPay, models.EntryDebit, f.total, creditType, paid)
			p.addTx(spec.account, spec.receive, models.EntryCredit, f.base, creditType, base)
			p.addTx(models.PlatformAccountFee, models.TxReceiveFeePlatform, models.EntryCredit, f.platform, creditType, feePlatform)
		}

		e := p.newEvent(team, spec.event, x.UpstreamType, x.UpstreamTxID, models.DirectionExpense)
		e.TeamID, e.UserID = &x.TeamID, sp(x.UserID)
		if x.Agent != nil {
			e.AgentID = &x.Agent.ID
		}
		e.MessageID, e.StartMessageID, e.Model = sp(x.MessageID), sp(x.StartMessageID), sp(x.Model)
		e.ToolCallID, e.ToolName = sp(x.ToolCallID), sp(x.ToolName)
		e.TotalAmount = f.total
		e.CreditType = creditType
		for _, t := range used {
			e.CreditTypes = append(e.CreditTypes, string(t))
		}
		if spec.listCreditType && len(used) == 0 {
			e.CreditTypes = models.StringArray{string(creditType)}
		}
		e.BalanceAfter = new(team.Balance())
		e.BaseAmount = f.base
		e.BaseOriginalAmount, e.BaseDiscountAmount = new(f.original), new(f.discount)
		switch spec.base {
		case baseLLM:
			e.BaseLLMAmount = new(f.original)
		case baseTool:
			e.BaseToolAmount = new(f.original)
		}
		e.BaseFreeAmount, e.BaseRewardAmount, e.BasePermanentAmount = new(base.Free), new(base.Reward), new(base.Permanent)
		e.FeePlatformAmount = new(f.platform)
		e.FeePlatformFreeAmount, e.FeePlatformRewardAmount, e.FeePlatformPermanentAmount = new(feePlatform.Free), new(feePlatform.Reward), new(feePlatform.Permanent)
		if spec.zeroDevFees {
			e.FeeDevFreeAmount, e.FeeDevRewardAmount, e.FeeDevPermanentAmount = new(decimal.Zero), new(decimal.Zero), new(decimal.Zero)
		}
		e.FreeAmount, e.RewardAmount, e.PermanentAmount = new(paid.Free), new(paid.Reward), new(paid.Permanent)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return p.event, nil
}
