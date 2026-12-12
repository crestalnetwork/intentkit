package engine

import (
	"context"
	"errors"
	"strings"
	"sync"

	"github.com/redis/go-redis/v9"
	"go.uber.org/zap"
)

// threadKey identifies a conversation thread.
type threadKey struct {
	agentID string
	chatID  string
}

func (k threadKey) String() string { return k.agentID + "|" + k.chatID }

// lockPrefix namespaces the thread locks that serialize runs per thread
// across all instances.
const lockPrefix = "intentkit:thread_lock:"

// cancelChannel carries cancel requests between instances.
const cancelChannel = "intentkit:run_cancel"

// canceller tracks running threads of this process and relays cancel
// requests through Redis so a cancel reaches the instance running the
// thread.
type canceller struct {
	rdb  *redis.Client
	log  *zap.Logger
	mu   sync.Mutex
	runs map[threadKey]context.CancelCauseFunc
}

// errCancelled is the cancel cause of a user cancel.
var errCancelled = errors.New("cancelled by user")

func newCanceller(rdb *redis.Client, log *zap.Logger) *canceller {
	return &canceller{rdb: rdb, log: log, runs: map[threadKey]context.CancelCauseFunc{}}
}

func (c *canceller) register(k threadKey, cancel context.CancelCauseFunc) func() {
	c.mu.Lock()
	c.runs[k] = cancel
	c.mu.Unlock()
	return func() {
		c.mu.Lock()
		delete(c.runs, k)
		c.mu.Unlock()
	}
}

func (c *canceller) cancelLocal(k threadKey) bool {
	c.mu.Lock()
	cancel, ok := c.runs[k]
	c.mu.Unlock()
	if ok {
		cancel(errCancelled)
	}
	return ok
}

// cancel stops the run on k wherever it executes. It reports whether a run
// was found locally or the request was broadcast.
func (c *canceller) cancel(ctx context.Context, k threadKey) bool {
	if c.cancelLocal(k) {
		return true
	}
	if c.rdb == nil {
		return false
	}
	n, err := c.rdb.Publish(ctx, cancelChannel, k.String()).Result()
	if err != nil {
		c.log.Warn("publish cancel", zap.Error(err))
		return false
	}
	return n > 0
}

// listen applies cancel requests from other instances until ctx ends.
func (c *canceller) listen(ctx context.Context) {
	if c.rdb == nil {
		return
	}
	sub := c.rdb.Subscribe(ctx, cancelChannel)
	defer func() { _ = sub.Close() }()
	ch := sub.Channel()
	for {
		select {
		case <-ctx.Done():
			return
		case msg, ok := <-ch:
			if !ok {
				return
			}
			agentID, chatID, found := strings.Cut(msg.Payload, "|")
			if found {
				c.cancelLocal(threadKey{agentID: agentID, chatID: chatID})
			}
		}
	}
}
