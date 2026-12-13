package engine

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"charm.land/fantasy"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/crestalnetwork/intentkit/server/internal/testdb"
	"github.com/crestalnetwork/intentkit/server/models"
)

func TestAgentCacheSharesOneRead(t *testing.T) {
	db := testdb.New(t)
	require.NoError(t, db.Create(&models.Agent{ID: "shared", Model: "fake"}).Error)
	var reads atomic.Int64
	require.NoError(t, db.Callback().Query().After("gorm:query").Register("test:count_loads", func(tx *gorm.DB) {
		if tx.Statement.Table == "agents" {
			reads.Add(1)
		}
	}))
	cache := newAgentCache(db, time.Minute)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for range 100 {
		wg.Go(func() {
			<-start
			a, err := cache.get(t.Context(), "shared")
			if assert.NoError(t, err) && assert.NotNil(t, a) {
				assert.Equal(t, "shared", a.ID)
			}
		})
	}
	close(start)
	wg.Wait()
	assert.EqualValues(t, 1, reads.Load())
	assert.Empty(t, cache.loading)
}

func TestAgentCacheConcurrentInvalidation(t *testing.T) {
	db := testdb.New(t)
	ctx := t.Context()
	require.NoError(t, db.Create(&models.Agent{ID: "update", Model: "old"}).Error)
	started, finish := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(finish) })
	defer unblock()
	var reads atomic.Int64
	require.NoError(t, db.Callback().Query().After("gorm:query").Register("test:race_update", func(tx *gorm.DB) {
		if tx.Statement.Table == "agents" && reads.Add(1) == 1 {
			close(started)
			<-finish
		}
	}))
	cache := newAgentCache(db, time.Minute)
	result := make(chan *models.Agent, 1)
	go func() {
		a, err := cache.get(ctx, "update")
		assert.NoError(t, err)
		result <- a
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("first read did not start")
	}
	waiter, cancel := context.WithTimeout(ctx, 30*time.Millisecond)
	defer cancel()
	_, err := cache.get(waiter, "update")
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.EqualValues(t, 1, reads.Load())
	require.NoError(t, db.Model(&models.Agent{}).Where("id=?", "update").Update("model", "new").Error)
	cache.invalidate("update")
	fresh, err := cache.get(ctx, "update")
	require.NoError(t, err)
	require.Equal(t, "new", fresh.Model)
	unblock()
	select {
	case got := <-result:
		assert.Same(t, fresh, got)
	case <-time.After(5 * time.Second):
		t.Fatal("in-flight read never finished")
	}
	got, err := cache.get(ctx, "update")
	require.NoError(t, err)
	assert.Same(t, fresh, got)
	assert.EqualValues(t, 2, reads.Load())
}

func TestAgentCacheCancelledOwner(t *testing.T) {
	db := testdb.New(t)
	require.NoError(t, db.Create(&models.Agent{ID: "retry", Model: "fake"}).Error)
	cache := newAgentCache(db, time.Minute)
	owner, cancel := context.WithCancel(t.Context())
	defer cancel()
	started := make(chan struct{})
	var reads atomic.Int64
	require.NoError(t, db.Callback().Query().Before("gorm:query").Register("test:cancel_read", func(tx *gorm.DB) {
		if reads.Add(1) == 1 {
			close(started)
			<-tx.Statement.Context.Done()
			_ = tx.AddError(tx.Statement.Context.Err())
		}
	}))
	done := make(chan error, 1)
	go func() { _, err := cache.get(owner, "retry"); done <- err }()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("owner never started")
	}
	// A different caller can retry when the original reader disconnects.
	waitCtx, stop := context.WithTimeout(t.Context(), 5*time.Second)
	defer stop()
	waiting := make(chan error, 1)
	go func() { _, err := cache.get(waitCtx, "retry"); waiting <- err }()
	cancel()
	require.ErrorIs(t, <-done, context.Canceled)
	require.NoError(t, <-waiting)
	assert.EqualValues(t, 2, reads.Load())
	assert.Empty(t, cache.loading)
}

func TestAgentCachePanicClearsLoad(t *testing.T) {
	db := testdb.New(t)
	require.NoError(t, db.Create(&models.Agent{ID: "panic", Model: "fake"}).Error)
	cache := newAgentCache(db, time.Minute)
	var first sync.Once
	require.NoError(t, db.Callback().Query().Before("gorm:query").Register("test:panic", func(*gorm.DB) {
		first.Do(func() { panic("interrupted read") })
	}))
	assert.Panics(t, func() { _, _ = cache.get(t.Context(), "panic") })
	require.Empty(t, cache.loading)
	got, err := cache.get(t.Context(), "panic")
	require.NoError(t, err)
	assert.Equal(t, "panic", got.ID)
}

func TestExecuteCollectsSavedFramesAndHonorsCancellation(t *testing.T) {
	h := newHarness(t, &fakeModel{script: func(i int, _ fantasy.Call) []fantasy.StreamPart {
		if i == 0 {
			first := toolParts("c1", "echo", `{"message":"one","display_message":"Echoing"}`)
			second := toolParts("c2", "echo", `{"message":"two","display_message":"Echoing"}`)
			return append(first[:1], second...)
		}
		return textParts("reply", 13, 7)
	}}, 100000)
	uid := "user"
	req := Request{Message: models.ChatMessage{AgentID: "a1", ChatID: "one", UserID: &uid, AuthorID: uid,
		AuthorType: models.AuthorWeb, Message: "say hi"}, TeamID: "t1", Deltas: true}
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	req.Inherit = true
	assert.Empty(t, h.e.Execute(cancelled, req))
	req.Inherit = false
	out := h.e.Execute(cancelled, req)
	require.Len(t, out, 3)
	var responses []string
	for _, msg := range out[:2] {
		assert.Equal(t, models.AuthorTool, msg.AuthorType)
		require.Len(t, msg.ToolCalls.Data, 1)
		responses = append(responses, msg.ToolCalls.Data[0].Response)
		assert.False(t, msg.Pending)
	}
	assert.ElementsMatch(t, []string{"echo:one", "echo:two"}, responses)
	assert.Equal(t, "reply", out[2].Message)
	assert.False(t, out[2].Pending)
	assert.Len(t, h.billing.models, 2)
	assert.Len(t, h.billing.tools, 2)
	state, err := models.GetThreadState(t.Context(), h.db, "a1", "one")
	require.NoError(t, err)
	assert.EqualValues(t, 20, state.LastInputTokens)
	h.e.Wait()
}

func TestWaitIncludesSynchronousExecute(t *testing.T) {
	fm := &fakeModel{block: make(chan struct{}), started: make(chan struct{}, 1),
		script: func(int, fantasy.Call) []fantasy.StreamPart { return textParts("ok", 5, 1) }}
	h := newHarness(t, fm, 100000)
	unblock := sync.OnceFunc(func() { close(fm.block) })
	defer unblock()
	uid := "user"
	result := make(chan []models.ChatMessage, 1)
	go func() {
		result <- h.e.Execute(t.Context(), Request{Message: models.ChatMessage{
			AgentID: "a1", ChatID: "wait", UserID: &uid, AuthorID: uid, AuthorType: models.AuthorWeb, Message: "go"}, TeamID: "t1"})
	}()
	select {
	case <-fm.started:
	case <-time.After(5 * time.Second):
		t.Fatal("model never started")
	}
	waited := make(chan struct{})
	go func() { h.e.Wait(); close(waited) }()
	select {
	case <-waited:
		t.Fatal("engine shutdown returned before model")
	case <-time.After(30 * time.Millisecond):
	}
	unblock()
	select {
	case <-waited:
	case <-time.After(5 * time.Second):
		t.Fatal("engine did not finish")
	}
	require.Len(t, <-result, 1)
}
