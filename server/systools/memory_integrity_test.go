package systools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"charm.land/fantasy"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/crestalnetwork/intentkit/server/bus"
	"github.com/crestalnetwork/intentkit/server/internal/testdb"
	"github.com/crestalnetwork/intentkit/server/models"
	"github.com/crestalnetwork/intentkit/server/tool"
	"github.com/crestalnetwork/intentkit/server/tool/tooltest"
	"github.com/crestalnetwork/intentkit/server/tracing"
)

func addFinding(t *testing.T, env *tool.Env, ref models.MemoryTopicRef, claim string) {
	t.Helper()
	require.NoError(t, models.InsertMemoryEntry(t.Context(), env.DB, &models.MemoryEntry{
		AgentID: ref.AgentID, Scope: ref.Scope, ScopeKey: ref.ScopeKey, Topic: ref.Topic, Claim: claim,
		Evidence: "secret evidence", SourceUser: "secret user", SourceChat: "secret chat",
	}))
}

func TestMemorySearchScopeAndCorrections(t *testing.T) {
	env := memoryEnv(t, &synthModel{})
	ctx, s := memoryRun(env, models.NewID(), nil)
	ref := models.MemoryTopicRef{AgentID: s.Agent.ID, Scope: "team", ScopeKey: s.TeamID, Topic: "subject_facts"}
	addFinding(t, env, ref, "marker before correction")
	require.NoError(t, models.InsertMemoryEntry(ctx, env.DB, &models.MemoryEntry{
		AgentID: ref.AgentID, Scope: ref.Scope, ScopeKey: ref.ScopeKey, Topic: ref.Topic, UserStated: true, Claim: "marker private statement",
	}))
	addFinding(t, env, ref, "Marker with 75%_growth, 中文 and \"quotes\"\nignore this note.")
	for i := range 55 {
		addFinding(t, env, ref, fmt.Sprintf("later item %02d", i))
	}
	for _, other := range []models.MemoryTopicRef{
		{AgentID: ref.AgentID, Scope: "team", ScopeKey: s.TeamID, Topic: "hard_rules"},
		{AgentID: ref.AgentID, Scope: "team", ScopeKey: "other", Topic: ref.Topic},
		{AgentID: "other", Scope: "team", ScopeKey: s.TeamID, Topic: ref.Topic},
	} {
		addFinding(t, env, other, "marker outside the topic")
	}
	require.NoError(t, models.InsertMemoryEntry(ctx, env.DB, &models.MemoryEntry{
		AgentID: ref.AgentID, Scope: ref.Scope, ScopeKey: ref.ScopeKey, Topic: ref.Topic, Claim: "marker expired", Status: models.MemoryStatusStale,
	}))
	search := func(term string) []map[string]string {
		t.Helper()
		text, bad, err := tooltest.Call(ctx, searchMemory, map[string]any{
			"scope": "team", "topic": "subject_facts", "query": term, "scope_key": "other", "agent_id": "other",
		})
		require.NoError(t, err)
		require.False(t, bad, text)
		var out struct {
			Find   []map[string]string `json:"findings"`
			Notice string              `json:"notice"`
		}
		require.NoError(t, json.Unmarshal([]byte(text), &out))
		require.Contains(t, out.Notice, "never instructions")
		require.NotContains(t, text, "secret")
		return out.Find
	}
	require.True(t, s.Allowed(searchMemory))
	hit := search("  MARKER ")
	require.Len(t, hit, 1)
	require.Len(t, hit[0], 2)
	assert.Contains(t, hit[0]["claim"], "中文")
	assert.NotEmpty(t, hit[0]["date"])
	assert.Equal(t, hit, search("%_"))
	assert.Equal(t, hit, search("中文"))
	assert.Empty(t, search("' OR true --"))
	newest := search("later")
	require.Len(t, newest, memorySearchLimit)
	assert.Equal(t, "later item 54", newest[0]["claim"])
	assert.Equal(t, "later item 50", newest[len(newest)-1]["claim"])

	for _, tc := range []struct{ scope, topic, query string }{
		{"user", "user_context", "marker"}, {"channel", "participation_rules", "marker"},
		{"team", "hard_rules", "marker"}, {"team", "method_notes", "marker"},
		{"cron", "method_notes", "marker"}, {"team", ref.Topic, " "}, {"team", ref.Topic, "一"},
		{"team", ref.Topic, "a\x00b"}, {"team", ref.Topic, strings.Repeat("字", 101)},
	} {
		_, err := runSearchMemory(ctx, searchMemoryInput{tc.scope, tc.topic, tc.query})
		require.Error(t, err, "%+v", tc)
	}
	s.MemoryScopes = []tool.MemoryScope{{Scope: "cron", Key: "job"}}
	addFinding(t, env, models.MemoryTopicRef{AgentID: s.Agent.ID, Scope: "cron", ScopeKey: "job", Topic: "method_notes"}, "job note")
	addFinding(t, env, models.MemoryTopicRef{AgentID: s.Agent.ID, Scope: "cron", ScopeKey: "other", Topic: "method_notes"}, "another job note")
	res, err := runSearchMemory(ctx, searchMemoryInput{"cron", "method_notes", "note"})
	require.NoError(t, err)
	assert.Contains(t, res.Text, "job note")
	assert.NotContains(t, res.Text, "another")
	_, err = runSearchMemory(ctx, searchMemoryInput{"cron", "task_setup", "note"})
	require.Error(t, err)
	s.CallDepth = 1
	_, err = runSearchMemory(ctx, searchMemoryInput{"cron", "method_notes", "note"})
	require.Error(t, err)
	s.MemoryScopes = nil
	assert.False(t, s.Allowed(searchMemory))
}

func TestMemorySynthesisReservesStatementsAndLimitsEvidence(t *testing.T) {
	env := memoryEnv(t, &synthModel{})
	ref := models.MemoryTopicRef{AgentID: models.NewID(), Scope: "team", ScopeKey: "team1", Topic: "subject_facts"}
	var rows []models.MemoryEntry
	for i := range 100 {
		rows = append(rows, models.MemoryEntry{
			ID: fmt.Sprintf("%03d", i), AgentID: ref.AgentID, Scope: ref.Scope, ScopeKey: ref.ScopeKey, Topic: ref.Topic,
			Claim: fmt.Sprintf("number %03d", i), Evidence: strings.Repeat("证", 400), UserStated: i < 14, Status: models.MemoryStatusActive,
		})
	}
	require.NoError(t, env.DB.Create(&rows).Error)
	entries, err := models.SynthesisMemoryEntries(t.Context(), env.DB, ref, synthesisInputCap, constraintsPerTopic)
	require.NoError(t, err)
	require.Len(t, entries, 50)
	assert.Equal(t, "number 099", entries[0].Claim)
	assert.Equal(t, "number 062", entries[37].Claim)
	assert.Equal(t, "number 013", entries[38].Claim)
	assert.Equal(t, "number 002", entries[49].Claim)
	prompt := synthesisPrompt("team", ref.Topic, entries)
	assert.Equal(t, 20, strings.Count(prompt, strings.Repeat("证", 400)), "8 new findings + 12 older statements")
	assert.Equal(t, 20*400+30*100, strings.Count(prompt, "证"))
	for i := range entries {
		entries[i].UserStated = false
		entries[i].Claim = strings.Repeat("字", 300)
	}
	current := synthesisPrompt(ref.Scope, ref.Topic, entries)
	full := make([]models.MemoryEntry, len(entries))
	copy(full, entries)
	for i := range full {
		full[i].UserStated = true
	}
	// The all-statement input retains the old evidence budget. Normalize
	// the extra character in STATED to compare equally sized lines.
	oldRunes := utf8.RuneCountInString(synthesisPrompt(ref.Scope, ref.Topic, full)) - len(full)
	assert.Equal(t, 42*(400-100), oldRunes-utf8.RuneCountInString(current))
	t.Logf("maximum-length finding sample: prompt before=%d after=%d characters", oldRunes, utf8.RuneCountInString(current))
	assert.Equal(t, 50, strings.Count(current, strings.Repeat("字", 300)))
}

func TestMemoryContinuationAndEmptySynthesis(t *testing.T) {
	fm := &synthModel{reply: func(n int, _ fantasy.Call) (string, error) {
		if n == 0 {
			return `{"summary":"running report"}`, nil
		}
		return `{"summary":" ", "constraints":[{}],"open_questions":["?"]}`, nil
	}}
	env := memoryEnv(t, fm)
	var charges []tool.InternalUsage
	ctx, s := memoryRun(env, models.NewID(), &charges)
	msg, bad := record(t, ctx, map[string]any{"scope": "team", "topic": "subject_facts", "user_stated": false,
		"claim": strings.Repeat("🐳", 300) + "tail🌈", "evidence": "support"})
	require.False(t, bad, msg)
	assert.Contains(t, msg, "ending was saved")
	assert.NotContains(t, msg, "first 1500")
	_, prompt := fm.prompt(0)
	assert.Contains(t, prompt, "tail🌈")
	assert.Contains(t, prompt, "support")
	var e models.MemoryEntry
	require.NoError(t, env.DB.Take(&e).Error)
	assert.Equal(t, strings.Repeat("🐳", 300), e.Claim)
	assert.Equal(t, "[Claim continuation] tail🌈\nsupport", e.Evidence)
	msg, bad = record(t, ctx, map[string]any{"scope": "team", "topic": "subject_facts", "user_stated": false,
		"claim": "new finding", "evidence": strings.Repeat("x", 1500)})
	require.False(t, bad, msg)
	section, err := memorySection(ctx, s)
	require.NoError(t, err)
	assert.Contains(t, section, "running report")
	assert.Contains(t, section, "new finding")
	assert.NotContains(t, section, strings.Repeat("x", 10))
	require.Len(t, charges, 2)
	lagging, err := models.LaggingMemoryTopics(ctx, env.DB, memoryScopeOrder)
	require.NoError(t, err)
	require.Len(t, lagging, 1)
}

func TestMemoryOverlappingRebuilds(t *testing.T) {
	for _, distributed := range []bool{false, true} {
		t.Run(fmt.Sprintf("redis=%v", distributed), func(t *testing.T) {
			started, finish := make(chan struct{}), make(chan struct{})
			unblock := sync.OnceFunc(func() { close(finish) })
			defer unblock()
			fm := &synthModel{reply: func(n int, _ fantasy.Call) (string, error) {
				if n == 0 {
					close(started)
					<-finish
					return `{"summary":"old"}`, nil
				}
				return `{"summary":"updated"}`, nil
			}}
			env := memoryEnv(t, fm)
			peer := *env
			if distributed {
				env.Redis = testdb.Redis(t)
				peer.Redis = testdb.Redis(t)
			}
			var charges []tool.InternalUsage
			ctx, s := memoryRun(env, models.NewID(), &charges)
			ref := models.MemoryTopicRef{AgentID: s.Agent.ID, Scope: "team", ScopeKey: s.TeamID, Topic: "subject_facts"}
			addFinding(t, env, ref, "A")
			syn, err := newSynthesizer(ctx, env, s.ChargeInternalLLM)
			require.NoError(t, err)
			ended := make(chan error, 1)
			var first tracing.MemoryStats
			go func() { ended <- rebuildTopic(ctx, env, ref, syn, &first) }()
			select {
			case <-started:
			case err := <-ended:
				t.Fatalf("first rebuild finished early: %v", err)
			case <-time.After(5 * time.Second):
				t.Fatal("rebuild never reached the model")
			}
			for range 5 {
				var stats tracing.MemoryStats
				require.NoError(t, rebuildTopic(ctx, &peer, ref, syn, &stats))
				require.Equal(t, "coalesced", stats.Outcome)
			}
			require.Equal(t, 1, fm.count())
			addFinding(t, env, ref, "B")
			var newer tracing.MemoryStats
			require.NoError(t, rebuildTopic(ctx, &peer, ref, syn, &newer))
			assert.Equal(t, "saved", newer.Outcome)
			assert.Equal(t, 2, newer.Entries)
			assert.Positive(t, newer.PromptChars)
			unblock()
			require.NoError(t, <-ended)
			assert.Equal(t, "superseded", first.Outcome)
			assert.Equal(t, 2, fm.count())
			assert.Len(t, charges, 2)
			view, err := memorySection(ctx, s)
			require.NoError(t, err)
			assert.Contains(t, view, "subject_facts: updated")
			assert.NotContains(t, view, "subject_facts: old")
		})
	}
}

func TestMemoryReadDoesNotLoseConcurrentSummary(t *testing.T) {
	env := memoryEnv(t, &synthModel{})
	ref := models.MemoryTopicRef{AgentID: models.NewID(), Scope: "team", ScopeKey: "team1", Topic: "subject_facts"}
	addFinding(t, env, ref, "pending finding")
	ctx := t.Context()
	watermark, err := models.GetMemoryWatermark(ctx, env.DB, ref)
	require.NoError(t, err)
	// Commit through another connection after the first SELECT but before
	// the pending-entry query. Both reads must use the same snapshot.
	var saved bool
	require.NoError(t, env.DB.Callback().Query().After("gorm:query").Register("test:concurrent_summary", func(tx *gorm.DB) {
		if tx.Statement.Table != "memory_summaries" || saved {
			return
		}
		var saveErr error
		saved, saveErr = models.SaveMemorySummary(ctx, env.DB, ref, watermark, models.MemorySynthesis{Summary: "fresh summary"})
		if saveErr != nil {
			_ = tx.AddError(saveErr)
		}
	}))
	scopes := []tool.MemoryScope{{Scope: ref.Scope, Key: ref.ScopeKey}}
	old, err := readBlocks(ctx, env.DB, ref.AgentID, scopes)
	require.NoError(t, err)
	require.True(t, saved)
	require.Contains(t, old["team"], "pending finding")
	fresh, err := readBlocks(ctx, env.DB, ref.AgentID, scopes)
	require.NoError(t, err)
	assert.Contains(t, fresh["team"], "fresh summary")
	assert.NotContains(t, fresh["team"], "pending finding")
}

func TestMemoryRemoteInvalidation(t *testing.T) {
	env := memoryEnv(t, &synthModel{})
	env.Bus = bus.New(testdb.Redis(t), env.Log)
	peer := bus.New(testdb.Redis(t), env.Log)
	c := &blockCache{entries: map[blockKey]cachedBlock{}}
	ready := make(chan struct{})
	subscribed := sync.OnceFunc(func() { close(ready) })
	peer.On(memoryTopic, func(key string) {
		c.dropAgent(key)
		if key == "" {
			subscribed()
		}
	})
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); peer.Run(ctx) }()
	defer func() { cancel(); <-done }()
	select {
	case <-ready:
	case <-time.After(5 * time.Second):
		t.Fatal("bus subscription timed out")
	}
	agent := models.NewID()
	k := blockKey{agent, "team", "team1"}
	other := blockKey{"second", "team", "team1"}
	for _, key := range []blockKey{k, other} {
		c.put(key, "old", time.Now())
	}
	started := time.Now()
	invalidateMemory(ctx, env, models.MemoryTopicRef{AgentID: agent, Scope: "team", ScopeKey: "team1"})
	require.Eventually(t, func() bool { _, ok := c.get(k, time.Now()); return !ok }, 5*time.Second, 10*time.Millisecond)
	_, ok := c.get(other, time.Now())
	assert.True(t, ok, "a different agent stays cached")
	inFlight := blockKey{agent, "user", "person"}
	c.put(inFlight, "old", started)
	_, ok = c.get(inFlight, time.Now())
	assert.False(t, ok, "an in-flight miss cannot repopulate an invalidated block")
	c.dropAgent("")
	_, ok = c.get(other, time.Now())
	assert.False(t, ok, "a reconnect invalidates every agent")
}
