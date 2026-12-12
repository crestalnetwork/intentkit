package bus_test

import (
	"context"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/crestalnetwork/intentkit/server/bus"
	"github.com/crestalnetwork/intentkit/server/internal/testdb"
)

// recorder collects the keys a handler was called with.
type recorder struct {
	mu   sync.Mutex
	keys []string
}

func (r *recorder) drop(key string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.keys = append(r.keys, key)
}

func (r *recorder) got() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.keys...)
}

func TestPublishReachesOtherInstances(t *testing.T) {
	rdb := testdb.Redis(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// b gets its own named connections, so the test can drop just them.
	opt, err := redis.ParseURL(os.Getenv(testdb.RedisEnvVar))
	require.NoError(t, err)
	opt.ClientName = "bus-test-b"
	rdbB := redis.NewClient(opt)
	defer func() { _ = rdbB.Close() }()
	a, b := bus.New(rdb, zap.NewNop()), bus.New(rdbB, zap.NewNop())
	var onA, onB, otherTopic recorder
	a.On("lead", onA.drop)
	b.On("lead", onB.drop)
	b.On("skills", otherTopic.drop)
	go a.Run(ctx)
	go b.Run(ctx)

	// Republished until b's subscription is up.
	require.Eventually(t, func() bool { a.Publish(ctx, "lead", "t1"); return slices.Contains(onB.got(), "t1") },
		5*time.Second, 20*time.Millisecond)
	// The subscription dropped everything first: a late one may have
	// missed messages.
	assert.Equal(t, "", onB.got()[0])
	assert.NotContains(t, onA.got(), "t1", "the publisher dropped its own entry already")
	assert.Equal(t, []string{""}, otherTopic.got())

	// A dropped connection may have lost messages: everything goes.
	list, err := rdb.ClientList(ctx).Result()
	require.NoError(t, err)
	killed := 0
	for line := range strings.SplitSeq(list, "\n") {
		if strings.Contains(line, " name=bus-test-b ") && strings.Contains(line, " sub=1 ") {
			id, _, _ := strings.Cut(strings.TrimPrefix(line, "id="), " ")
			require.NoError(t, rdb.Do(ctx, "CLIENT", "KILL", "ID", id).Err())
			killed++
		}
	}
	require.Equal(t, 1, killed)
	require.Eventually(t, func() bool { return len(otherTopic.got()) == 2 }, 10*time.Second, 20*time.Millisecond)
	assert.Equal(t, []string{"", ""}, otherTopic.got())

	var nilBus *bus.Bus
	nilBus.On("lead", onA.drop)
	nilBus.Publish(ctx, "lead", "t1")
	nilBus.Run(ctx)
	bus.New(nil, zap.NewNop()).Publish(ctx, "lead", "t1")
}
