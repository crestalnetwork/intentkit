package systools

import (
	"context"
	"crypto/sha256"
	"fmt"
	"math/rand/v2"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"
)

// Only claim a slot when the request can actually start. Waiting callers
// recheck the TTL, so cancellations leave no reservations and a 429 can
// extend the wait across all replicas without relying on synchronized clocks.
const cfMinInterval = 10 * time.Second

var renderSlot = redis.NewScript(`
local left = redis.call('PTTL', KEYS[1])
local delay = tonumber(ARGV[1])
if ARGV[2] == 'hold' then
    if left < delay then redis.call('PSETEX', KEYS[1], delay, 1) end
    return 0
end
if left >= 0 then return math.max(left, 1) end
redis.call('PSETEX', KEYS[1], delay, 1)
return 0`)

type renderPacer struct {
	key  string
	mu   sync.Mutex
	next time.Time
}

// Accounts come from process configuration, never from a tool argument.
var renderAccounts sync.Map

func accountPacer(account string) *renderPacer {
	hash := sha256.Sum256([]byte(account))
	key := fmt.Sprintf("intentkit:browser:%x", hash[:16])
	p, _ := renderAccounts.LoadOrStore(key, &renderPacer{key: key})
	return p.(*renderPacer)
}

func (p *renderPacer) shared(ctx context.Context, rdb *redis.Client, delay time.Duration, action string) (time.Duration, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	ms, err := renderSlot.Run(ctx, rdb, []string{p.key}, delay.Milliseconds(), action).Int64()
	return time.Duration(ms) * time.Millisecond, err
}

func (p *renderPacer) extend(delay time.Duration) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if until := time.Now().Add(delay); until.After(p.next) {
		p.next = until
	}
}

func (p *renderPacer) hold(ctx context.Context, rdb *redis.Client, delay time.Duration) {
	p.extend(delay)
	if rdb != nil {
		_, _ = p.shared(ctx, rdb, delay, "hold")
	}
}

func (p *renderPacer) claim(ctx context.Context, rdb *redis.Client) time.Duration {
	p.mu.Lock()
	remaining := time.Until(p.next)
	p.mu.Unlock()
	if remaining > 0 {
		return remaining
	}
	if rdb != nil {
		if wait, err := p.shared(ctx, rdb, cfMinInterval, "claim"); err == nil {
			if wait == 0 {
				p.extend(cfMinInterval)
			} else {
				p.extend(wait)
			}
			return wait
		}
	}
	// Preserve process-local pacing while Redis is disabled or unavailable.
	p.mu.Lock()
	defer p.mu.Unlock()
	if wait := time.Until(p.next); wait > 0 {
		return wait
	}
	if ctx.Err() == nil {
		p.next = time.Now().Add(cfMinInterval)
	}
	return 0
}

func (p *renderPacer) wait(ctx context.Context, rdb *redis.Client) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		delay := p.claim(ctx, rdb)
		if delay <= 0 {
			return ctx.Err()
		}
		delay += rand.N(250 * time.Millisecond)
		if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) <= delay {
			return pageError{"render_busy", "Browser rendering is busy. Try again later."}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(delay):
		}
	}
}
