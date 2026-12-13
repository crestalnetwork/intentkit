package systools

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"charm.land/fantasy"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/crestalnetwork/intentkit/server/config"
	"github.com/crestalnetwork/intentkit/server/internal/testdb"
	"github.com/crestalnetwork/intentkit/server/llm"
	"github.com/crestalnetwork/intentkit/server/models"
	"github.com/crestalnetwork/intentkit/server/tool"
	"github.com/crestalnetwork/intentkit/server/tool/tooltest"
	"github.com/crestalnetwork/intentkit/server/tracing"
)

// synthModel is a scripted summarize model; only Generate is used (the
// embedded nil model panics on anything else).
type synthModel struct {
	fantasy.LanguageModel
	mu    sync.Mutex
	calls []fantasy.Call
	reply func(n int, call fantasy.Call) (string, error)
}

func (f *synthModel) Generate(_ context.Context, call fantasy.Call) (*fantasy.Response, error) {
	f.mu.Lock()
	n := len(f.calls)
	f.calls = append(f.calls, call)
	f.mu.Unlock()
	text, err := f.reply(n, call)
	if err != nil {
		return nil, err
	}
	return &fantasy.Response{
		Content: fantasy.ResponseContent{fantasy.TextContent{Text: text}},
		Usage:   fantasy.Usage{InputTokens: 100, OutputTokens: 20, CacheReadTokens: 10},
	}, nil
}

func (f *synthModel) Provider() string { return "fake" }
func (f *synthModel) Model() string    { return "fake" }

func (f *synthModel) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

func (f *synthModel) prompt(i int) (system, user string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p := f.calls[i].Prompt
	return p[0].Content[0].(fantasy.TextPart).Text, p[1].Content[0].(fantasy.TextPart).Text
}

func replyWith(text string) func(int, fantasy.Call) (string, error) {
	return func(int, fantasy.Call) (string, error) { return text, nil }
}

func memoryEnv(t *testing.T, fm *synthModel) *tool.Env {
	t.Helper()
	db := testdb.New(t)
	info := &llm.ModelInfo{ID: "fake-summarize", Name: "Fake", Provider: llm.ProviderOpenRouter,
		ContextLength: 100_000, OutputLength: 1000, Enabled: true}
	reg, err := llm.NewRegistry(&config.LLM{}, llm.NewCatalog([]*llm.ModelInfo{info}), http.DefaultClient)
	require.NoError(t, err)
	reg.Override(info, fm)
	env := tooltest.Env(t)
	env.DB = db
	env.LLM = reg
	return env
}

// memoryRun returns a web-chat scope with team and user memory, recording
// internal LLM charges into charges.
// The agent id is unique per test: the block cache is process-wide.
func memoryRun(env *tool.Env, agentID string, charges *[]tool.InternalUsage) (context.Context, *tool.Scope) {
	ctx := tooltest.Context(env) // team1 / user1 / chat1 web chat
	s := tool.ScopeFrom(ctx)
	s.Agent.ID = agentID
	s.MemoryScopes = []tool.MemoryScope{{Scope: "team", Key: s.TeamID}, {Scope: "user", Key: s.UserID}}
	var mu sync.Mutex
	s.ChargeInternalLLM = func(_ context.Context, _ *llm.ModelInfo, u tool.InternalUsage) {
		mu.Lock()
		defer mu.Unlock()
		*charges = append(*charges, u)
	}
	return ctx, s
}

func record(t *testing.T, ctx context.Context, args map[string]any) (string, bool) {
	t.Helper()
	text, isErr, err := tooltest.Call(ctx, recordMemory, args)
	require.NoError(t, err)
	return text, isErr
}

func countEntries(t *testing.T, db *gorm.DB, agentID string) int64 {
	t.Helper()
	var n int64
	require.NoError(t, db.Model(&models.MemoryEntry{}).Where("agent_id = ?", agentID).Count(&n).Error)
	return n
}

func TestRecordMemoryBuildsSummary(t *testing.T) {
	fm := &synthModel{reply: func(n int, _ fantasy.Call) (string, error) {
		if n == 0 {
			return "Here it is:\n```json\n" + `{"constraints": [{"date": "2026-10-11", "text": "Reports go out in English."}], ` +
				`"summary": "", "open_questions": []}` + "\n```", nil
		}
		return `{"constraints": [{"date": "2026-10-11", "text": "Reports go out in English."}], ` +
			`"summary": "The weekly report goes to #reports [2026-10-11].", "open_questions": ["English or Chinese?"]}`, nil
	}}
	env := memoryEnv(t, fm)
	agentID := models.NewID()
	var charges []tool.InternalUsage
	ctx, s := memoryRun(env, agentID, &charges)

	// Before any write: the guide and whitelist, no data caveat.
	section, err := memorySection(ctx, s)
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(section, "## Memory\n\nMemory is how anything survives"))
	assert.Contains(t, section, "- `team` (shared by everyone on the team you are working for):\n  - `team_profile` — ")
	assert.Contains(t, section, "- `user` (this person, across every conversation they have with you):")
	assert.NotContains(t, section, "`cron`")
	assert.NotContains(t, section, memoryDataCaveat)

	text, isErr := record(t, ctx, map[string]any{"scope": "team", "topic": "output_conventions",
		"claim": "  Reports go out in English.  ", "user_stated": true, "evidence": "Alice: <always> English",
		"display_message": "Remembering"})
	require.False(t, isErr, text)
	assert.Equal(t, "Recorded to team memory under `output_conventions` as stated by them; it reads back next turn.", text)

	var entry models.MemoryEntry
	require.NoError(t, env.DB.Take(&entry, "agent_id = ?", agentID).Error)
	assert.Equal(t, "Reports go out in English.", entry.Claim)
	assert.Equal(t, "team1", entry.ScopeKey)
	assert.Equal(t, "user1", entry.SourceUser)
	assert.Equal(t, "chat1", entry.SourceChat)
	assert.Equal(t, models.MemoryStatusActive, entry.Status)
	assert.WithinDuration(t, time.Now(), entry.CreatedAt, time.Minute, "the database stamps created_at")

	require.Equal(t, 1, fm.count())
	system, user := fm.prompt(0)
	assert.Equal(t, memorySynthesisInstructions, system)
	date := entry.CreatedAt.UTC().Format(time.DateOnly)
	assert.Equal(t, "TOPIC: Output conventions (output_conventions)\n"+
		"WHAT BELONGS HERE: "+scopeTopics["team"][4].Guidance+"\n"+
		"BUDGET: at most 1200 characters of summary, at most 12 constraints.\n\n"+
		"ENTRIES (newest first):\n"+
		`- {"date": "`+date+`", "kind": "STATED", "claim": "Reports go out in English.", "evidence": "Alice: <always> English"}`, user)
	require.Len(t, charges, 1, "the rebuild is billed to the run")
	assert.Equal(t, tool.InternalUsage{InputTokens: 110, OutputTokens: 20, CachedInputTokens: 10}, charges[0])

	sums, err := models.LoadMemorySummaries(ctx, env.DB, agentID, []models.MemoryScopeKey{{Scope: "team", Key: "team1"}})
	require.NoError(t, err)
	require.Len(t, sums, 1)
	assert.Equal(t, models.MemoryConstraints{{Date: "2026-10-11", Text: "Reports go out in English."}}, sums[0].Constraints)

	section, err = memorySection(ctx, s)
	require.NoError(t, err)
	assert.Contains(t, section, memoryDataCaveat+"\n\n### Team Memory\n\n"+labelConstraints+
		"\n- [2026-10-11] Reports go out in English. (output_conventions)\n\n")
	assert.NotContains(t, section, "### User Memory", "an empty scope renders no heading")

	// A second write is visible on the next read: the write invalidates the
	// cached block.
	text, isErr = record(t, ctx, map[string]any{"scope": "team", "topic": "output_conventions",
		"claim": "The weekly report goes to #reports.", "user_stated": false})
	require.False(t, isErr, text)
	assert.Contains(t, text, "as your own finding")
	_, user = fm.prompt(1)
	assert.Contains(t, user, `"kind": "FOUND", "claim": "The weekly report goes to #reports."}`+"\n"+`- {"date": "`,
		"entries newest first")
	section, err = memorySection(ctx, s)
	require.NoError(t, err)
	assert.Contains(t, section, labelLearnings+"\noutput_conventions: The weekly report goes to #reports [2026-10-11].")
	assert.Contains(t, section, labelQuestions+"\n- English or Chinese?")

	// The account page lists it with its label.
	mems, err := ListAccountMemories(ctx, env.DB, "team1", "user1")
	require.NoError(t, err)
	require.Len(t, mems, 1)
	assert.Equal(t, "Output conventions", mems[0].TopicLabel)
	assert.Equal(t, agentID, mems[0].AgentID)
}

func TestRecordMemoryAdvertisesStorageLimits(t *testing.T) {
	info := recordMemory.Info()
	guide := renderMemorySection(map[string]string{"team": ""})
	for field, limit := range map[string]int{"claim": claimCharCap, "evidence": evidenceCharCap} {
		desc, ok := info.Parameters[field].(map[string]any)
		require.True(t, ok, field)
		want := fmt.Sprintf("%d characters", limit)
		assert.Contains(t, desc["description"], want, field)
		assert.Contains(t, guide, want, field)
	}
}

func TestMemoryRefusalCodes(t *testing.T) {
	for _, tc := range []struct{ topic, claim, want string }{
		{"private-topic", "fact", "invalid_topic"},
		{"hard_rules", " ", "empty_claim"},
		{"hard_rules", strings.Repeat("私", claimCharCap+claimOverrunGrace+1), "claim_too_long"},
	} {
		_, err := checkEntry("team", tc.topic, tc.claim)
		typed, ok := errors.AsType[memoryInputError](err)
		require.True(t, ok)
		assert.Equal(t, tc.want, typed.ToolErrorCode())
	}
}

func TestRecordMemoryRefusals(t *testing.T) {
	fm := &synthModel{reply: replyWith(`{"constraints": [], "summary": "x", "open_questions": []}`)}
	env := memoryEnv(t, fm)
	agentID := models.NewID()
	var charges []tool.InternalUsage
	ctx, s := memoryRun(env, agentID, &charges)

	cases := []struct {
		name string
		args map[string]any
		want string
	}{
		{"topic not in whitelist", map[string]any{"scope": "team", "topic": "favorite_color", "claim": "Blue.", "user_stated": true},
			"tool error: `favorite_color` is not a `team` topic. Valid ones: `team_profile`, `subject_facts`, " +
				"`people_and_roles`, `working_agreements`, `output_conventions`, `team_resources`, `domain_terms`, " +
				"`hard_rules`. If the fact fits none of them, it is not worth recording — leave it."},
		{"topic of another scope", map[string]any{"scope": "user", "topic": "hard_rules", "claim": "x", "user_stated": true},
			"tool error: `hard_rules` is not a `user` topic."},
		{"scope not active", map[string]any{"scope": "cron", "topic": "task_setup", "claim": "x", "user_stated": true},
			"tool error: No `cron` memory in this conversation — available here: `team`, `user`."},
		{"unknown scope", map[string]any{"scope": "global", "topic": "x", "claim": "x", "user_stated": true},
			"tool error: No `global` memory in this conversation — available here: `team`, `user`."},
		{"missing user_stated", map[string]any{"scope": "team", "topic": "hard_rules", "claim": "x"},
			"validation error: user_stated is required"},
		{"empty claim", map[string]any{"scope": "team", "topic": "hard_rules", "claim": "   ", "user_stated": true},
			"tool error: `claim` is empty — state the conclusion in one sentence."},
		{"claim too long", map[string]any{"scope": "team", "topic": "hard_rules", "claim": strings.Repeat("长", 401), "user_stated": true},
			"tool error: `claim` has 401 characters. Shorten it to one sentence of at most 300 characters and move supporting detail into `evidence`."},
	}
	for _, c := range cases {
		text, isErr := record(t, ctx, c.args)
		assert.True(t, isErr, c.name)
		assert.True(t, strings.HasPrefix(text, c.want), "%s: %s", c.name, text)
	}
	assert.Zero(t, countEntries(t, env.DB, agentID))
	assert.Zero(t, fm.count())

	// A failed block read still renders the guide: the tool stays bound.
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	section, err := memorySection(cancelled, s)
	require.NoError(t, err)
	assert.Equal(t, renderMemorySection(map[string]string{"team": "", "user": ""}), section)

	// Sub-agents never record.
	s.CallDepth = 1
	text, isErr := record(t, ctx, map[string]any{"scope": "team", "topic": "hard_rules", "claim": "x", "user_stated": true})
	assert.True(t, isErr)
	assert.Equal(t, "tool error: Memory is not available in sub-agent runs: the entry agent owns the conversation's memory.", text)
	s.CallDepth = 0

	// Inside the grace a claim is trimmed to the cap, counted in characters.
	text, isErr = record(t, ctx, map[string]any{"scope": "team", "topic": "hard_rules",
		"claim": strings.Repeat("长", 350), "user_stated": true, "evidence": strings.Repeat("证", 2000)})
	require.False(t, isErr, text)
	assert.Contains(t, text, "Only the first 300 characters of `claim`")
	assert.Contains(t, text, "Only the first 1500 characters of `evidence`")
	var entry models.MemoryEntry
	require.NoError(t, env.DB.Take(&entry, "agent_id = ?", agentID).Error)
	assert.Equal(t, 300, utf8.RuneCountInString(entry.Claim))
	assert.Equal(t, 1500, utf8.RuneCountInString(entry.Evidence))
	_, user := fm.prompt(0)
	assert.Contains(t, user, `"evidence": "`+strings.Repeat("证", 400)+`"}`, "evidence is shortened for the synthesis")

	// Count stored characters, ignoring surrounding whitespace and the shorter synthesis view.
	text, isErr = record(t, ctx, map[string]any{"scope": "team", "topic": "hard_rules",
		"claim": " " + strings.Repeat("🌍", claimCharCap) + " ", "user_stated": true,
		"evidence": strings.Repeat("证", evidenceCharCap) + "\n"})
	require.False(t, isErr, text)
	assert.NotContains(t, text, "Only the first")
}

func TestFailedSynthesisFallsBackToRawEntries(t *testing.T) {
	fm := &synthModel{reply: func(int, fantasy.Call) (string, error) { return "", errors.New("provider down") }}
	env := memoryEnv(t, fm)
	agentID := models.NewID()
	var charges []tool.InternalUsage
	ctx, s := memoryRun(env, agentID, &charges)

	for _, args := range []map[string]any{
		{"scope": "team", "topic": "subject_facts", "claim": "Rival A launched X.", "user_stated": false},
		{"scope": "team", "topic": "subject_facts", "claim": "We never price above B.", "user_stated": true},
		{"scope": "user", "topic": "user_preferences", "claim": "Answers in Chinese.", "user_stated": true},
	} {
		text, isErr := record(t, ctx, args)
		require.False(t, isErr, "the entry stands when its rebuild fails: %s", text)
	}
	assert.Empty(t, charges, "a failed call is not billed")
	var n int64
	require.NoError(t, env.DB.Model(&models.MemorySummary{}).Where("agent_id = ?", agentID).Count(&n).Error)
	assert.Zero(t, n)

	section, err := memorySection(ctx, s)
	require.NoError(t, err)
	date := time.Now().UTC().Format(time.DateOnly)
	assert.Contains(t, section, "### Team Memory\n\n"+labelConstraints+"\n- ["+date+"] We never price above B. (subject_facts)\n\n"+
		labelLearnings+"\nsubject_facts (not yet synthesized):\n- ["+date+"] Rival A launched X.\n\n### User Memory\n\n"+
		labelConstraints+"\n- ["+date+"] Answers in Chinese. (user_preferences)\n\n")
}

func TestRebuildSkipsWhenEntriesChange(t *testing.T) {
	var env *tool.Env
	agentID := models.NewID()
	ref := models.MemoryTopicRef{AgentID: agentID, Scope: "team", ScopeKey: "team1", Topic: "domain_terms"}
	fm := &synthModel{reply: func(n int, _ fantasy.Call) (string, error) {
		if n == 0 {
			// a concurrent write lands while the first rebuild is in flight
			err := models.InsertMemoryEntry(context.Background(), env.DB, &models.MemoryEntry{AgentID: agentID,
				Scope: "team", ScopeKey: "team1", Topic: "domain_terms", Claim: "ARR means annual recurring revenue."})
			return `{"summary": "stale view"}`, err
		}
		return `{"summary": "fresh view"}`, nil
	}}
	env = memoryEnv(t, fm)
	ctx := context.Background()
	first := &models.MemoryEntry{AgentID: agentID, Scope: "team", ScopeKey: "team1", Topic: "domain_terms",
		Claim: "GMV is gross merchandise value."}
	require.NoError(t, models.InsertMemoryEntry(ctx, env.DB, first))
	assert.False(t, first.CreatedAt.IsZero(), "the database stamps are returned")
	syn, err := newSynthesizer(ctx, env, nil)
	require.NoError(t, err)

	var firstStats tracing.MemoryStats
	require.NoError(t, rebuildTopic(ctx, env, ref, syn, &firstStats))
	assert.Equal(t, "superseded", firstStats.Outcome)
	sums, err := models.LoadMemorySummaries(ctx, env.DB, agentID, []models.MemoryScopeKey{{Scope: "team", Key: "team1"}})
	require.NoError(t, err)
	assert.Empty(t, sums, "an overtaken rebuild writes nothing")

	var second tracing.MemoryStats
	require.NoError(t, rebuildTopic(ctx, env, ref, syn, &second))
	assert.Equal(t, "saved", second.Outcome)
	sums, err = models.LoadMemorySummaries(ctx, env.DB, agentID, []models.MemoryScopeKey{{Scope: "team", Key: "team1"}})
	require.NoError(t, err)
	require.Len(t, sums, 1)
	assert.Equal(t, "fresh view", sums[0].Summary)
	_, user := fm.prompt(1)
	assert.Contains(t, user, "ARR means annual recurring revenue.")
	assert.Contains(t, user, "GMV is gross merchandise value.")
}

func TestSweepMarksStaleAndHeals(t *testing.T) {
	fm := &synthModel{reply: replyWith(`{"constraints": [], "summary": "rebuilt", "open_questions": []}`)}
	env := memoryEnv(t, fm)
	ctx := context.Background()
	agentID := models.NewID()
	insert := func(scope, key, topic, claim string, stated bool, age time.Duration) string {
		e := &models.MemoryEntry{AgentID: agentID, Scope: scope, ScopeKey: key, Topic: topic, Claim: claim, UserStated: stated}
		require.NoError(t, models.InsertMemoryEntry(ctx, env.DB, e))
		require.NoError(t, env.DB.Exec("UPDATE memory_entries SET created_at = now() - make_interval(secs => ?), updated_at = now() - make_interval(secs => ?) WHERE id = ?",
			age.Seconds(), age.Seconds(), e.ID).Error)
		return e.ID
	}
	day := 24 * time.Hour
	expiredFinding := insert("team", "team1", "hard_rules", "Never post prices.", false, 100*day) // ttl 90
	oldStatement := insert("team", "team1", "hard_rules", "Never name clients.", true, 400*day)   // stated: never expires
	youngFinding := insert("team", "team1", "team_profile", "We sell tea.", false, 100*day)       // ttl 365
	retired := insert("team", "team1", "old_topic", "Something retired.", false, 200*day)         // retired ttl 180
	unknownScope := insert("legacy", "k", "x", "Unknown scope.", false, 1000*day)
	_ = insert("user", "user1", "user_context", "Owns the mobile app.", false, time.Hour)

	// hard_rules and old_topic already had summaries before this sweep.
	for _, topic := range []string{"hard_rules", "old_topic"} {
		ref := models.MemoryTopicRef{AgentID: agentID, Scope: "team", ScopeKey: "team1", Topic: topic}
		wm, err := models.GetMemoryWatermark(ctx, env.DB, ref)
		require.NoError(t, err)
		written, err := models.SaveMemorySummary(ctx, env.DB, ref, wm, models.MemorySynthesis{Summary: "before"})
		require.NoError(t, err)
		require.True(t, written)
	}

	require.NoError(t, RunMemorySweep(ctx, env))

	status := func(id string) string {
		var e models.MemoryEntry
		require.NoError(t, env.DB.Take(&e, "id = ?", id).Error)
		return e.Status
	}
	assert.Equal(t, models.MemoryStatusStale, status(expiredFinding))
	assert.Equal(t, models.MemoryStatusActive, status(oldStatement))
	assert.Equal(t, models.MemoryStatusActive, status(youngFinding))
	assert.Equal(t, models.MemoryStatusStale, status(retired))
	assert.Equal(t, models.MemoryStatusActive, status(unknownScope), "rows of unknown scopes are left alone")

	summaries := map[string]models.MemorySummary{}
	var rows []models.MemorySummary
	require.NoError(t, env.DB.Where("agent_id = ?", agentID).Find(&rows).Error)
	for _, r := range rows {
		summaries[r.Topic] = r
	}
	assert.Equal(t, "rebuilt", summaries["hard_rules"].Summary, "expired topic rebuilt")
	assert.Empty(t, summaries["old_topic"].Summary, "a topic with nothing active is cleared")
	assert.Equal(t, "rebuilt", summaries["team_profile"].Summary, "a topic with no summary is healed")
	assert.Equal(t, "rebuilt", summaries["user_context"].Summary, "healed in every scope")
	assert.Equal(t, 3, fm.count(), "the cleared topic costs no call")
	var hardRules string
	for i := range fm.count() {
		if _, user := fm.prompt(i); strings.HasPrefix(user, "TOPIC: Hard rules (hard_rules)") {
			hardRules = user
		}
	}
	assert.Contains(t, hardRules, "Never name clients.")
	assert.NotContains(t, hardRules, "Never post prices.", "stale entries leave the synthesis")

	// The cleared row holds no memory and stays off the account page.
	mems, err := ListAccountMemories(ctx, env.DB, "team1", "user1")
	require.NoError(t, err)
	var topics []string
	for _, m := range mems {
		topics = append(topics, m.Scope+"/"+m.Topic)
	}
	assert.Equal(t, []string{"team/team_profile", "team/hard_rules", "user/user_context"}, topics)

	// Nothing is left lagging: a second sweep calls nothing.
	require.NoError(t, RunMemorySweep(ctx, env))
	assert.Equal(t, 3, fm.count())
}

func TestComposeBlockShedding(t *testing.T) {
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	summaries := []models.MemorySummary{
		{Topic: "subject_facts", Summary: "Rivals are A and B.", SynthesizedAt: t0,
			Constraints:   models.MemoryConstraints{{Date: "2026-03-01", Text: "Track only A."}},
			OpenQuestions: models.MemoryQuestions{"Is B still a rival?"}},
		{Topic: "team_profile", Summary: "A tea company.", SynthesizedAt: t0.Add(time.Hour),
			Constraints: models.MemoryConstraints{{Date: "2026-02-01", Text: "Call it a tea house."}, {Text: "Undated rule."}}},
		{Topic: "retired_topic", Summary: "Old stuff.", SynthesizedAt: t0.Add(2 * time.Hour)},
	}
	pending := []models.PendingMemoryEntry{
		{Topic: "hard_rules", Claim: "Never post prices.", CreatedAt: t0},
		{Topic: "hard_rules", Claim: "No politics.", UserStated: true, CreatedAt: t0.Add(24 * time.Hour)},
	}
	full := composeBlock("team", summaries, pending, 0)
	assert.Equal(t, labelConstraints+"\n"+
		"- Undated rule. (team_profile)\n"+
		"- [2026-01-02] No politics. (hard_rules)\n"+
		"- [2026-02-01] Call it a tea house. (team_profile)\n"+
		"- [2026-03-01] Track only A. (subject_facts)\n\n"+
		labelLearnings+"\n"+
		"team_profile: A tea company.\n"+
		"subject_facts: Rivals are A and B.\n"+
		"retired_topic: Old stuff.\n"+
		"hard_rules (not yet synthesized):\n- [2026-01-01] Never post prices.\n\n"+
		labelQuestions+"\n- Is B still a rival?", full, "registry order, retired topics last, constraints by date")
	assert.Equal(t, full, composeBlock("team", summaries, pending, utf8.RuneCountInString(full)))

	shrink := func(block string) string {
		return composeBlock("team", summaries, pending, utf8.RuneCountInString(block)-1)
	}
	b1 := shrink(full)
	assert.NotContains(t, b1, "not yet synthesized", "unsynthesized topics shed first")
	assert.Contains(t, b1, "retired_topic: ")
	b2 := shrink(b1)
	assert.NotContains(t, b2, "subject_facts: ", "then the least recently synthesized")
	assert.Contains(t, b2, "team_profile: A tea company.\nretired_topic: Old stuff.", "survivors keep their order")
	b3 := shrink(shrink(b2))
	assert.NotContains(t, b3, labelLearnings)
	assert.Contains(t, b3, labelQuestions)
	b4 := shrink(b3)
	assert.Equal(t, labelConstraints+"\n- Undated rule. (team_profile)\n- [2026-01-02] No politics. (hard_rules)\n"+
		"- [2026-02-01] Call it a tea house. (team_profile)\n- [2026-03-01] Track only A. (subject_facts)", b4)
	b5 := shrink(b4)
	assert.Equal(t, labelConstraints+"\n- [2026-01-02] No politics. (hard_rules)\n"+
		"- [2026-02-01] Call it a tea house. (team_profile)\n- [2026-03-01] Track only A. (subject_facts)", b5,
		"then the oldest constraint, one whole line")

	// A single line over budget is cut, on a character boundary.
	long := []models.MemorySummary{{Topic: "hard_rules", Constraints: models.MemoryConstraints{{Text: strings.Repeat("规", 100)}}}}
	cut := composeBlock("team", long, nil, 60)
	assert.Equal(t, 60, utf8.RuneCountInString(cut))
	assert.True(t, utf8.ValidString(cut))

	assert.Empty(t, composeBlock("team", nil, nil, 8000))
}

func TestRenderMemorySection(t *testing.T) {
	assert.Empty(t, renderMemorySection(nil))
	guideOnly := renderMemorySection(map[string]string{"cron": ""})
	assert.Equal(t, "## Memory\n\n"+recordingGuideText+"\n- `cron` (this scheduled task — its only carry-over between runs):\n"+
		"  - `task_setup` — "+scopeTopics["cron"][0].Guidance, strings.SplitN(guideOnly, "\n  - `source_cursors`", 2)[0])
	assert.True(t, strings.HasSuffix(guideOnly, "beyond this task goes to the team scope.\n\n"))
	section := renderMemorySection(map[string]string{"user": "U", "team": " T \n", "channel": ""})
	assert.True(t, strings.HasSuffix(section, memoryDataCaveat+"\n\n### Team Memory\n\nT\n\n### User Memory\n\nU\n\n"))
	assert.Less(t, strings.Index(section, "- `team` ("), strings.Index(section, "- `channel` ("), "scope order")
	assert.Less(t, strings.Index(section, "- `channel` ("), strings.Index(section, "- `user` ("))
}

func TestParseSynthesis(t *testing.T) {
	out, err := parseSynthesis("Sure {not json} — here:\n```json\n" + `{"constraints": [` +
		`{"date": "2026-10-11T08:00:00Z", "text": "A"}, {"date": "Oct 11", "text": "B"}, {"date": 20261011, "text": "C"},` +
		`{"text": "  "}, {"date": "2026-01-01"}, {"text": 5}, "D"], ` +
		`"summary": 42, "open_questions": ["Q?", "", 7, " "]}` + "\n``` trailing {")
	require.NoError(t, err)
	assert.Equal(t, models.MemoryConstraints{{Date: "2026-10-11", Text: "A"}, {Text: "B"}, {Text: "C"}}, out.Constraints)
	assert.Empty(t, out.Summary)
	assert.Equal(t, models.MemoryQuestions{"Q?"}, out.OpenQuestions)

	out, err = parseSynthesis(`{"constraints": {"a": 1}, "summary": "S"}`)
	require.NoError(t, err)
	assert.Empty(t, out.Constraints)
	assert.Equal(t, "S", out.Summary)

	_, err = parseSynthesis("no object here {")
	assert.Error(t, err)
}

func TestBlockCache(t *testing.T) {
	c := &blockCache{entries: map[blockKey]cachedBlock{}}
	k := blockKey{"a", "team", "t"}
	started := time.Now()
	c.drop(k) // a write lands while a read is in flight
	c.put(k, "old", started)
	_, ok := c.get(k, time.Now())
	assert.False(t, ok, "a read that started before a write is not cached")
	c.put(k, "new", time.Now())
	got, ok := c.get(k, time.Now())
	assert.True(t, ok)
	assert.Equal(t, "new", got)
	_, ok = c.get(k, time.Now().Add(blockCacheTTL))
	assert.False(t, ok, "expired")

	var wg sync.WaitGroup
	for g := range 8 {
		wg.Go(func() {
			for i := range blockCacheMax {
				key := blockKey{"a", "user", fmt.Sprint(g, "-", i)}
				c.put(key, "b", time.Now())
				c.get(key, time.Now())
				if i%7 == 0 {
					c.drop(key)
				}
			}
		})
	}
	wg.Wait()
	c.mu.Lock()
	defer c.mu.Unlock()
	assert.LessOrEqual(t, len(c.entries), blockCacheMax)
}
