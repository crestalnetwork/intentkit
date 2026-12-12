package channels

import (
	"context"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"
	"go.uber.org/zap"

	"github.com/crestalnetwork/intentkit/server/models"
	"github.com/crestalnetwork/intentkit/server/rlock"
)

// Pollers run long polls (a bot's update loop), one per key across
// instances: a platform delivers each update to whoever polls, so two
// pollers would fight over the cursor and answer twice. With Redis a
// running poller holds an expiring lease, taken for all new pollers in one
// round trip and renewed for all of them in another by one ticker; a
// crashed owner's lease lapses after the TTL and another instance takes
// over. Without Redis this instance runs every poller.
type Pollers struct {
	rdb   *redis.Client
	name  string // namespaces the leases
	owner string
	ttl   time.Duration
	log   *zap.Logger
	run   func(ctx context.Context, key string)

	base   context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup
	once   sync.Once

	mu      sync.Mutex
	running map[string]*poller
	closed  bool
}

type poller struct{ cancel context.CancelFunc }

// NewPollers returns pollers (named for their leases) that call run for
// each key they hold, until its context ends.
func NewPollers(rdb *redis.Client, name string, ttl time.Duration, log *zap.Logger, run func(ctx context.Context, key string)) *Pollers {
	base, cancel := context.WithCancel(context.Background())
	return &Pollers{rdb: rdb, name: name, owner: models.NewID(), ttl: ttl, log: log, run: run,
		base: base, cancel: cancel, running: map[string]*poller{}}
}

func (p *Pollers) lease(key string) string { return "intentkit:lease:" + p.name + ":" + key }

// Start starts the pollers of keys not running here whose lease is free.
func (p *Pollers) Start(ctx context.Context, keys []string) {
	p.mu.Lock()
	var todo []string
	for _, k := range keys {
		if p.running[k] == nil {
			todo = append(todo, k)
		}
	}
	p.mu.Unlock()
	if len(todo) == 0 {
		return
	}
	if p.rdb != nil {
		var err error
		if todo, err = p.claim(ctx, todo); err != nil {
			p.log.Warn("take poll leases", zap.Error(err))
			return
		}
		p.once.Do(func() { go p.renew() })
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, k := range todo {
		if p.closed {
			return // the leases lapse
		}
		pctx, cancel := context.WithCancel(p.base)
		pl := &poller{cancel: cancel}
		p.running[k] = pl
		p.wg.Go(func() {
			defer p.finish(k, pl)
			p.run(pctx, k)
		})
	}
}

// claim takes the free leases among keys, returning the ones taken.
func (p *Pollers) claim(ctx context.Context, keys []string) ([]string, error) {
	pipe := p.rdb.Pipeline()
	cmds := make([]*redis.BoolCmd, len(keys))
	for i, k := range keys {
		cmds[i] = pipe.SetNX(ctx, p.lease(k), p.owner, p.ttl)
	}
	if _, err := pipe.Exec(ctx); err != nil {
		return nil, err
	}
	var got []string
	for i, c := range cmds {
		if c.Val() {
			got = append(got, keys[i])
		}
	}
	return got, nil
}

// renew extends every held lease each third of the TTL; a lease found lost
// (expired during a Redis outage, taken by another instance) stops its
// poller. A failed round trip is retried: the leases outlive it.
func (p *Pollers) renew() {
	t := time.NewTicker(p.ttl / 3)
	defer t.Stop()
	renewed := time.Now()
	for {
		select {
		case <-p.base.Done():
			return
		case <-t.C:
		}
		p.mu.Lock()
		keys := make([]string, 0, len(p.running))
		for k := range p.running {
			keys = append(keys, k)
		}
		p.mu.Unlock()
		if len(keys) == 0 {
			continue
		}
		pipe := p.rdb.Pipeline()
		cmds := make([]*redis.Cmd, len(keys))
		for i, k := range keys {
			cmds[i] = rlock.Renew(p.base, pipe, p.lease(k), p.owner, p.ttl)
		}
		if _, err := pipe.Exec(p.base); err != nil && p.base.Err() == nil {
			p.log.Warn("renew poll leases", zap.Error(err))
			if time.Since(renewed) > p.ttl {
				// The leases have lapsed and another instance may poll
				// now: stop until a claim succeeds again.
				p.log.Error("poll leases lapsed; stopping pollers", zap.Error(err))
				p.Stop(keys...)
			}
			continue
		}
		renewed = time.Now()
		for i, c := range cmds {
			if n, err := c.Int(); err == nil && n == 0 {
				p.log.Warn("poll lease lost", zap.String("key", keys[i]))
				p.Stop(keys[i])
			}
		}
	}
}

// finish releases a returned poller's lease, so the next owner starts
// right away, and then forgets the poller.
func (p *Pollers) finish(key string, pl *poller) {
	pl.cancel()
	if p.rdb != nil {
		_ = rlock.Release(context.Background(), p.rdb, p.lease(key), p.owner)
	}
	p.mu.Lock()
	if p.running[key] == pl {
		delete(p.running, key)
	}
	p.mu.Unlock()
}

// Stop stops the pollers of keys (no longer wanted); they finish in the
// background.
func (p *Pollers) Stop(keys ...string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, k := range keys {
		if pl := p.running[k]; pl != nil {
			pl.cancel()
		}
	}
}

// Running reports whether key's poller runs here.
func (p *Pollers) Running(key string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.running[key] != nil
}

// Close stops every poller and waits for them to finish.
func (p *Pollers) Close() {
	p.mu.Lock()
	p.closed = true
	p.mu.Unlock()
	p.cancel()
	p.wg.Wait()
}

// Retry paces a poller after failed polls: waits double from a second up
// to four minutes, and the fifth failure in a row logs at Error, one loud
// line per outage.
type Retry struct {
	Log *zap.Logger
	// What names the failing call in logs.
	What string

	failures int
	wait     time.Duration
}

// Failed records a failure and waits before the next attempt (at least
// after, when the platform asked for it); false when ctx ended meanwhile.
func (r *Retry) Failed(ctx context.Context, err error, after time.Duration, fields ...zap.Field) bool {
	r.failures++
	r.wait = max(min(r.wait*2, 4*time.Minute), time.Second, after)
	log := r.Log.Warn
	if r.failures == 5 {
		log = r.Log.Error
	}
	log(r.What+" failed", append(fields, zap.Int("failures", r.failures), zap.Error(err))...)
	select {
	case <-ctx.Done():
		return false
	case <-time.After(r.wait):
		return true
	}
}

// Succeeded resets the pacing after a successful poll.
func (r *Retry) Succeeded(fields ...zap.Field) {
	if r.failures >= 5 {
		r.Log.Info(r.What+" recovered", fields...)
	}
	r.failures, r.wait = 0, 0
}
