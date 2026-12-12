package jobs

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/crestalnetwork/intentkit/server/internal/testdb"
)

func TestSlotRunsOnceAcrossInstances(t *testing.T) {
	db := testdb.New(t)
	var runs atomic.Int32
	job := Job{Name: "count", Spec: "* * * * *", Run: func(context.Context) error { runs.Add(1); return nil }}
	slot := time.Date(2026, 10, 11, 3, 30, 0, 0, time.UTC)
	var wg sync.WaitGroup
	for range 8 {
		r, err := New(db, zap.NewNop(), job)
		require.NoError(t, err)
		wg.Go(func() {
			r.fire(context.Background(), r.jobs[0], slot)
			r.wg.Wait()
		})
	}
	wg.Wait()
	assert.EqualValues(t, 1, runs.Load())

	// The next slot runs again; an older one does not.
	r, err := New(db, zap.NewNop(), job)
	require.NoError(t, err)
	r.fire(context.Background(), r.jobs[0], slot.Add(time.Minute))
	r.fire(context.Background(), r.jobs[0], slot)
	r.wg.Wait()
	assert.EqualValues(t, 2, runs.Load())
}

func TestInvalidSpec(t *testing.T) {
	_, err := New(nil, zap.NewNop(), Job{Name: "bad", Spec: "nope"})
	assert.Error(t, err)
}

func TestLatestSlotWithinGrace(t *testing.T) {
	s, err := parser.Parse("30 3 * * *")
	require.NoError(t, err)
	now := time.Date(2026, 10, 11, 3, 40, 0, 0, time.UTC)
	slot, ok := latestSlot(s, now)
	assert.True(t, ok)
	assert.Equal(t, time.Date(2026, 10, 11, 3, 30, 0, 0, time.UTC), slot)
	_, ok = latestSlot(s, now.Add(time.Hour))
	assert.False(t, ok, "slots older than the grace are skipped")
}
