package wallets

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/common"
	"github.com/hack-fan/x/xerr"
	"github.com/redis/go-redis/v9"

	"github.com/crestalnetwork/intentkit/server/rlock"
)

// Nonce allocation. Keys match the Python service, so both can run against
// one Redis during a migration.
const (
	nonceLockWait = 10 * time.Second
	nonceKeyTTL   = time.Hour
	// localNonceIdle drops process-local counters unused this long.
	localNonceIdle = time.Hour
)

// nonceManager allocates nonces for local-key senders (native wallets, the
// master wallet). Team wallets are shared by many agents and instances, so
// allocation runs under a per-(network, address) lock.
//
// The counter keeps the next nonce to use; an allocation takes the larger
// of it and the chain's pending nonce, so transactions sent elsewhere never
// produce a stale nonce. A failed broadcast drops the counter and the next
// allocation resyncs from the chain.
type nonceManager struct {
	locks *rlock.Locker
	rdb   *redis.Client // nil: counters live in process

	mu    sync.Mutex
	local map[string]localNonce // used without Redis
}

type localNonce struct {
	next uint64
	used time.Time
}

// send allocates the next nonce of from on network and calls broadcast with
// it while holding the address lock. An error from broadcast releases the
// nonce.
func (m *nonceManager) send(ctx context.Context, network string, from common.Address, c ethereum.PendingStateReader,
	broadcast func(nonce uint64) error) error {
	addr := strings.ToLower(from.Hex())
	release, err := lockWallet(ctx, m.locks, "intentkit:wallet:lock:"+network+":"+addr, nonceLockWait)
	if err != nil {
		return err
	}
	defer release()

	key := "intentkit:wallet:nonce:" + network + ":" + addr
	stored, ok, err := m.load(ctx, key)
	if err != nil {
		return err
	}
	chain, err := c.PendingNonceAt(ctx, from)
	if err != nil {
		return err
	}
	next := chain
	if ok && stored > chain {
		next = stored
	}
	// Bookkeeping must survive a cancelled caller.
	bg := context.WithoutCancel(ctx)
	if err := broadcast(next); err != nil {
		m.drop(bg, key)
		return err
	}
	m.store(bg, key, next+1)
	return nil
}

func (m *nonceManager) load(ctx context.Context, key string) (uint64, bool, error) {
	if rdb := m.rdb; rdb != nil {
		v, err := rdb.Get(ctx, key).Uint64()
		if errors.Is(err, redis.Nil) {
			return 0, false, nil
		}
		return v, err == nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	n, ok := m.local[key]
	return n.next, ok, nil
}

func (m *nonceManager) store(ctx context.Context, key string, next uint64) {
	if rdb := m.rdb; rdb != nil {
		_ = rdb.Set(ctx, key, next, nonceKeyTTL).Err()
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.local == nil {
		m.local = map[string]localNonce{}
	}
	now := time.Now()
	for k, n := range m.local {
		if now.Sub(n.used) > localNonceIdle {
			delete(m.local, k)
		}
	}
	m.local[key] = localNonce{next: next, used: now}
}

func (m *nonceManager) drop(ctx context.Context, key string) {
	if rdb := m.rdb; rdb != nil {
		_ = rdb.Del(ctx, key).Err()
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.local, key)
}

// errLockTimeout is returned when a lock stays busy past the wait.
var errLockTimeout = xerr.New(http.StatusServiceUnavailable, "LockTimeout",
	"The wallet is busy with another transaction; please retry shortly.")

// lockWallet takes a wallet lock, waiting up to wait.
func lockWallet(ctx context.Context, l *rlock.Locker, key string, wait time.Duration) (func(), error) {
	release, err := l.Acquire(ctx, key, wait)
	if errors.Is(err, rlock.ErrBusy) {
		return nil, errLockTimeout
	}
	return release, err
}
