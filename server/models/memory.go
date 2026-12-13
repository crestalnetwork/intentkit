package models

import (
	"context"
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"

	"gorm.io/gorm"
)

// Long-term memory is two tables keyed by (agent, scope, scope_key, topic):
// append-only entries, and one synthesized summary per topic. Scopes and
// topics, the synthesis and the rendering live in package systools.

// Memory scopes: whose memory a row belongs to.
const (
	MemoryScopeTeam    = "team"    // keyed by the consuming team's id
	MemoryScopeUser    = "user"    // keyed by the user id
	MemoryScopeChannel = "channel" // keyed by the channel chat id
	MemoryScopeCron    = "cron"    // keyed by the autonomous task id
)

// Memory entry statuses. The daily sweep flipping an aged finding to stale
// is the only mutation an entry ever sees.
const (
	MemoryStatusActive = "active"
	MemoryStatusStale  = "stale"
)

// MemoryEntry maps memory_entries: one durable claim, append-only. A
// correction is a newer entry, so the table is also the history.
//
// Timestamps come from the database clock (the column defaults): the sweep
// compares an entry's updated_at against a summary's synthesized_at, and an
// app-side clock in either would let host skew hide or invent a lag.
type MemoryEntry struct {
	ID       string `gorm:"primaryKey"`
	AgentID  string
	Scope    string
	ScopeKey string
	Topic    string
	Claim    string
	Evidence string
	// UserStated: a person said it. It outranks findings and never expires.
	UserStated bool
	Status     string
	// Provenance for operators; never read back into a prompt.
	SourceUser string
	SourceChat string
	CreatedAt  time.Time `gorm:"autoCreateTime:false;default:now()"`
	UpdatedAt  time.Time `gorm:"autoUpdateTime:false;default:now()"`
}

// TableName implements gorm's Tabler.
func (MemoryEntry) TableName() string { return "memory_entries" }

// MemorySummary maps memory_summaries: one topic's synthesized state.
// It is a cache of the topic's active entries
// with the conflicts already resolved.
type MemorySummary struct {
	ID            string            `gorm:"primaryKey" json:"id"`
	AgentID       string            `json:"agent_id"`
	Scope         string            `json:"scope"`
	ScopeKey      string            `json:"scope_key"`
	Topic         string            `json:"topic"`
	Constraints   MemoryConstraints `json:"constraints"`
	Summary       string            `json:"summary"`
	OpenQuestions MemoryQuestions   `json:"open_questions"`
	SynthesizedAt time.Time         `gorm:"autoCreateTime:false;default:now()" json:"synthesized_at"`
	CreatedAt     time.Time         `gorm:"autoCreateTime:false;default:now()" json:"created_at"`
	UpdatedAt     time.Time         `gorm:"autoUpdateTime:false;default:now()" json:"updated_at"`
}

// TableName implements gorm's Tabler.
func (MemorySummary) TableName() string { return "memory_summaries" }

// MemoryConstraint is one thing a person told the agent, carried out of
// the synthesis close enough to their words to still be theirs.
type MemoryConstraint struct {
	Date string `json:"date"` // YYYY-MM-DD or ""
	Text string `json:"text"`
}

var isoDatePrefix = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}`)

// MemoryConstraints is a summary's constraints (a jsonb list).
//
// Decoding is lenient, from the synthesis answer and from the column
// alike: a shape the model or an older writer got wrong must not fail a
// rebuild or take the prompt down. Items without text are dropped, and a
// date in any other shape is blanked, since dates sort constraints.
type MemoryConstraints []MemoryConstraint

// UnmarshalJSON implements json.Unmarshaler; it never fails.
func (c *MemoryConstraints) UnmarshalJSON(b []byte) error {
	var items []any
	_ = json.Unmarshal(b, &items) // not a list: nothing to keep
	out := make(MemoryConstraints, 0, len(items))
	for _, item := range items {
		m, _ := item.(map[string]any)
		text, _ := m["text"].(string)
		if strings.TrimSpace(text) == "" {
			continue
		}
		date, _ := m["date"].(string)
		out = append(out, MemoryConstraint{Date: isoDatePrefix.FindString(strings.TrimSpace(date)), Text: text})
	}
	*c = out
	return nil
}

// MarshalJSON renders nil as an empty list.
func (c MemoryConstraints) MarshalJSON() ([]byte, error) { return jsonList([]MemoryConstraint(c)) }

// Scan implements sql.Scanner.
func (c *MemoryConstraints) Scan(src any) error { return scanJSONList(src, c) }

// Value implements driver.Valuer.
func (c MemoryConstraints) Value() (driver.Value, error) { return listValue([]MemoryConstraint(c)) }

// GormDataType tells GORM the column type.
func (MemoryConstraints) GormDataType() string { return "jsonb" }

// MemoryQuestions is a summary's open questions (a jsonb list of strings),
// decoded leniently like MemoryConstraints: anything but a non-blank
// string is dropped.
type MemoryQuestions []string

// UnmarshalJSON implements json.Unmarshaler; it never fails.
func (q *MemoryQuestions) UnmarshalJSON(b []byte) error {
	var items []any
	_ = json.Unmarshal(b, &items) // not a list: nothing to keep
	out := make(MemoryQuestions, 0, len(items))
	for _, item := range items {
		if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
			out = append(out, s)
		}
	}
	*q = out
	return nil
}

// MarshalJSON renders nil as an empty list.
func (q MemoryQuestions) MarshalJSON() ([]byte, error) { return jsonList([]string(q)) }

// Scan implements sql.Scanner.
func (q *MemoryQuestions) Scan(src any) error { return scanJSONList(src, q) }

// Value implements driver.Valuer.
func (q MemoryQuestions) Value() (driver.Value, error) { return listValue([]string(q)) }

// GormDataType tells GORM the column type.
func (MemoryQuestions) GormDataType() string { return "jsonb" }

// jsonList renders a jsonb list column, nil as an empty list (the columns
// are NOT NULL).
func jsonList[T any](items []T) ([]byte, error) {
	if items == nil {
		return []byte("[]"), nil
	}
	return json.Marshal(items)
}

func listValue[T any](items []T) (driver.Value, error) {
	b, err := jsonList(items)
	return string(b), err
}

func scanJSONList(src any, into json.Unmarshaler) error {
	switch v := src.(type) {
	case nil:
		return into.UnmarshalJSON(nil)
	case []byte:
		return into.UnmarshalJSON(v)
	case string:
		return into.UnmarshalJSON([]byte(v))
	}
	return fmt.Errorf("jsonb list: unsupported source %T", src)
}

// MemoryScopeKey is one (scope, scope_key) pair.
type MemoryScopeKey struct {
	Scope string
	Key   string
}

// MemoryTopicRef identifies one topic of one scope of an agent's memory.
type MemoryTopicRef struct {
	AgentID  string
	Scope    string
	ScopeKey string
	Topic    string
}

// scopePairs renders keys for a "(scope, scope_key) IN ?" condition.
func scopePairs(keys []MemoryScopeKey) [][]any {
	pairs := make([][]any, len(keys))
	for i, k := range keys {
		pairs[i] = []any{k.Scope, k.Key}
	}
	return pairs
}

const topicWhere = "agent_id = ? AND scope = ? AND scope_key = ? AND topic = ? AND status = ?"

func topicArgs(ref MemoryTopicRef) []any {
	return []any{ref.AgentID, ref.Scope, ref.ScopeKey, ref.Topic, MemoryStatusActive}
}

// InsertMemoryEntry appends an entry; the database stamps its times.
func InsertMemoryEntry(ctx context.Context, db *gorm.DB, e *MemoryEntry) error {
	if e.ID == "" {
		e.ID = NewID()
	}
	if e.Status == "" {
		e.Status = MemoryStatusActive
	}
	return db.WithContext(ctx).Create(e).Error
}

// SynthesisMemoryEntries reserves space for the most recent statements so
// a burst of findings cannot displace them. Fill the rest by recency, then
// restore chronological priority for the model. Only fetch prompt fields.
func SynthesisMemoryEntries(ctx context.Context, db *gorm.DB, ref MemoryTopicRef, limit, reserve int) ([]MemoryEntry, error) {
	var rows []MemoryEntry
	args := append(topicArgs(ref), reserve, limit)
	err := db.WithContext(ctx).Raw(`SELECT claim, evidence, user_stated, created_at FROM (
			SELECT * FROM (
				SELECT id, claim, evidence, user_stated, created_at,
					row_number() OVER (PARTITION BY user_stated ORDER BY created_at DESC, id DESC) AS rn
				FROM memory_entries WHERE `+topicWhere+`
			) ranked ORDER BY (user_stated AND rn <= ?) DESC, created_at DESC, id DESC LIMIT ?
		) chosen ORDER BY created_at DESC, id DESC`, args...).Scan(&rows).Error
	return rows, err
}

// MemoryFinding exposes only the dated claim. Evidence and provenance are
// private to the store.
type MemoryFinding struct {
	Claim     string
	CreatedAt time.Time
}

// SearchMemoryFindings treats the search term literally. A statement can
// correct or withdraw any previous finding on this topic, so never return
// anything at or before the newest statement, even if it matches.
func SearchMemoryFindings(ctx context.Context, db *gorm.DB, ref MemoryTopicRef, term string, limit int) ([]MemoryFinding, error) {
	var rows []MemoryFinding
	args := append(topicArgs(ref), topicArgs(ref)...)
	args = append(args, term, limit)
	err := db.WithContext(ctx).Raw(`SELECT claim, created_at FROM memory_entries
		WHERE `+topicWhere+` AND NOT user_stated
			AND created_at > COALESCE((SELECT max(created_at) FROM memory_entries
				WHERE `+topicWhere+` AND user_stated), '-infinity'::timestamptz)
			AND strpos(lower(claim), lower(?)) > 0
		ORDER BY created_at DESC, id DESC LIMIT ?`, args...).Scan(&rows).Error
	return rows, err
}

// MemoryWatermark fingerprints a topic's active set: any insert or stale
// flip moves it.
type MemoryWatermark struct {
	Count      int64
	MaxCreated *time.Time
	MaxUpdated *time.Time
}

// GetMemoryWatermark returns the watermark of a topic's active set.
func GetMemoryWatermark(ctx context.Context, db *gorm.DB, ref MemoryTopicRef) (MemoryWatermark, error) {
	var w MemoryWatermark
	err := db.WithContext(ctx).Raw(`SELECT count(*) AS count, max(created_at) AS max_created,
		max(updated_at) AS max_updated FROM memory_entries WHERE `+topicWhere, topicArgs(ref)...).Scan(&w).Error
	return w, err
}

// MemorySynthesis is a topic's synthesized state, as written.
type MemorySynthesis struct {
	Constraints   MemoryConstraints
	Summary       string
	OpenQuestions MemoryQuestions
}

// SaveMemorySummary upserts a topic's summary, stamping synthesized_at with
// the database clock, but only while the topic's active set still matches
// watermark; one statement, so the check and the write share a snapshot.
// written is false when the entries changed since the watermark was taken:
// whoever changed them is rebuilding over the newer state.
func SaveMemorySummary(ctx context.Context, db *gorm.DB, ref MemoryTopicRef, watermark MemoryWatermark, s MemorySynthesis) (written bool, err error) {
	args := append(topicArgs(ref), NewID(), ref.AgentID, ref.Scope, ref.ScopeKey, ref.Topic,
		s.Constraints, s.Summary, s.OpenQuestions, watermark.Count, watermark.MaxCreated, watermark.MaxUpdated)
	// One value list for both halves: a field added to the insert but not
	// to the update would write on a topic's first rebuild only.
	res := db.WithContext(ctx).Exec(`WITH wm AS (
			SELECT count(*) AS n, max(created_at) AS max_created, max(updated_at) AS max_updated
			FROM memory_entries WHERE `+topicWhere+`)
		INSERT INTO memory_summaries (id, agent_id, scope, scope_key, topic,
			constraints, summary, open_questions, synthesized_at, created_at, updated_at)
		SELECT ?, ?, ?, ?, ?, ?::jsonb, ?, ?::jsonb, now(), now(), now() FROM wm
		WHERE wm.n = ? AND wm.max_created IS NOT DISTINCT FROM ?::timestamptz
			AND wm.max_updated IS NOT DISTINCT FROM ?::timestamptz
		ON CONFLICT (agent_id, scope, scope_key, topic) DO UPDATE SET
			constraints = EXCLUDED.constraints, summary = EXCLUDED.summary,
			open_questions = EXCLUDED.open_questions, synthesized_at = now(), updated_at = now()`, args...)
	return res.RowsAffected > 0, res.Error
}

// LoadMemorySummaries returns an agent's summaries in the given scopes.
func LoadMemorySummaries(ctx context.Context, db *gorm.DB, agentID string, keys []MemoryScopeKey) ([]MemorySummary, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	var rows []MemorySummary
	err := db.WithContext(ctx).Where("agent_id = ? AND (scope, scope_key) IN ?", agentID, scopePairs(keys)).
		Find(&rows).Error
	return rows, err
}

// PendingMemoryEntry is an active entry no summary covers yet.
type PendingMemoryEntry struct {
	Scope      string
	ScopeKey   string
	Topic      string
	Claim      string
	UserStated bool
	CreatedAt  time.Time
}

// PendingMemoryEntries returns an agent's active entries in the given
// scopes that no summary covers yet, at most perTopic per topic, newest
// first.
//
// An entry is covered once its topic has a summary at least as new as it,
// so a topic with no summary and a topic whose latest rebuild died both
// return their entries. The anti-join makes this return nothing in the
// steady state, where every topic is synthesized.
func PendingMemoryEntries(ctx context.Context, db *gorm.DB, agentID string, keys []MemoryScopeKey, perTopic int) ([]PendingMemoryEntry, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	var rows []PendingMemoryEntry
	err := db.WithContext(ctx).Raw(`SELECT scope, scope_key, topic, claim, user_stated, created_at FROM (
			SELECT e.id, e.scope, e.scope_key, e.topic, e.claim, e.user_stated, e.created_at,
				row_number() OVER (PARTITION BY e.scope, e.scope_key, e.topic
					ORDER BY e.created_at DESC, e.id DESC) AS rn
			FROM memory_entries e
			WHERE e.agent_id = ? AND e.status = ? AND (e.scope, e.scope_key) IN ?
				AND NOT EXISTS (SELECT 1 FROM memory_summaries s
					WHERE s.agent_id = e.agent_id AND s.scope = e.scope AND s.scope_key = e.scope_key
						AND s.topic = e.topic AND s.synthesized_at >= e.updated_at)
		) ranked WHERE rn <= ? ORDER BY created_at DESC, id DESC`,
		agentID, MemoryStatusActive, scopePairs(keys), perTopic).Scan(&rows).Error
	return rows, err
}

// ListHeldMemorySummaries returns the summaries of the given scope keys
// across every agent. Rows a rebuild cleared (every entry of the topic
// expired) hold no memory and are left out.
func ListHeldMemorySummaries(ctx context.Context, db *gorm.DB, keys []MemoryScopeKey) ([]MemorySummary, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	var rows []MemorySummary
	err := db.WithContext(ctx).Where("(scope, scope_key) IN ?", scopePairs(keys)).
		Where("(summary <> '' OR jsonb_array_length(constraints) > 0 OR jsonb_array_length(open_questions) > 0)").
		Find(&rows).Error
	return rows, err
}

// MemoryTopicTTL is how many days one topic's findings stay believable.
type MemoryTopicTTL struct {
	Scope string
	Topic string
	Days  int
}

// MarkStaleMemoryEntries flips active findings older than their topic's
// TTL to stale, for entries in the given scopes. Topics not in ttls (no
// longer registered) age out after otherDays. What a person stated is
// never touched. It returns the topics that changed and how many entries
// went stale.
//
// The TTL is read from the caller's live registry rather than a stored
// column, so retuning a topic reaches the rows already written.
func MarkStaleMemoryEntries(ctx context.Context, db *gorm.DB, now time.Time, ttls []MemoryTopicTTL, otherDays int, scopes []string) ([]MemoryTopicRef, int64, error) {
	var ttl strings.Builder
	args := []any{MemoryStatusStale, MemoryStatusActive, scopes}
	ttl.WriteString("CASE")
	for _, t := range ttls {
		ttl.WriteString(" WHEN scope = ? AND topic = ? THEN ?::int")
		args = append(args, t.Scope, t.Topic, t.Days)
	}
	ttl.WriteString(" ELSE ?::int END")
	args = append(args, otherDays, now)
	var rows []struct {
		MemoryTopicRef
		N int64
	}
	err := db.WithContext(ctx).Raw(`WITH stale AS (
			UPDATE memory_entries SET status = ?, updated_at = now()
			WHERE status = ? AND scope IN ? AND NOT user_stated
				AND created_at + make_interval(days => `+ttl.String()+`) < ?
			RETURNING agent_id, scope, scope_key, topic)
		SELECT agent_id, scope, scope_key, topic, count(*) AS n FROM stale
		GROUP BY agent_id, scope, scope_key, topic`, args...).Scan(&rows).Error
	if err != nil {
		return nil, 0, err
	}
	refs := make([]MemoryTopicRef, len(rows))
	var n int64
	for i, r := range rows {
		refs[i] = r.MemoryTopicRef
		n += r.N
	}
	return refs, n, nil
}

// LaggingMemoryTopics returns the topics in the given scopes whose rebuild
// died: active entries with no summary row, or a summary older than its
// topic's newest entry change.
//
// Two shapes because each misses the other's case: a failed first rebuild
// leaves entries and no summary, while a failed post-expiry rebuild can
// leave a summary whose topic has no active entries left, where only the
// stale flip's updated_at betrays it (hence every status in the second).
func LaggingMemoryTopics(ctx context.Context, db *gorm.DB, scopes []string) ([]MemoryTopicRef, error) {
	var rows []MemoryTopicRef
	err := db.WithContext(ctx).Raw(`SELECT DISTINCT e.agent_id, e.scope, e.scope_key, e.topic
			FROM memory_entries e
			LEFT JOIN memory_summaries s ON s.agent_id = e.agent_id AND s.scope = e.scope
				AND s.scope_key = e.scope_key AND s.topic = e.topic
			WHERE e.status = ? AND e.scope IN ? AND s.id IS NULL
		UNION
		SELECT s.agent_id, s.scope, s.scope_key, s.topic FROM memory_summaries s
			WHERE s.scope IN ? AND EXISTS (SELECT 1 FROM memory_entries e
				WHERE e.agent_id = s.agent_id AND e.scope = s.scope AND e.scope_key = s.scope_key
					AND e.topic = s.topic AND e.updated_at > s.synthesized_at)`,
		MemoryStatusActive, scopes, scopes).Scan(&rows).Error
	return rows, err
}
