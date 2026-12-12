package mcp

import (
	"context"
	"sync"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// pool keeps one session per endpoint. Concurrent calls share it (JSON-RPC
// multiplexes them); idle sessions are closed by a sweep timer that only
// runs while the pool is not empty.
type pool struct {
	c        *Client
	mu       sync.Mutex
	sessions map[string]*session
	sweeping bool
}

type session struct {
	key   string
	ready chan struct{} // closed when the handshake ended
	cs    *mcpsdk.ClientSession
	err   error // handshake error
	stop  context.CancelFunc
	once  sync.Once

	// Guarded by pool.mu.
	refs     int
	lastUsed time.Time
	gone     bool // out of the pool: closed once refs drops to zero
}

// close closes the session once its handshake ended.
func (s *session) close() {
	<-s.ready
	s.once.Do(func() {
		if s.cs != nil {
			_ = s.cs.Close()
		}
		if s.stop != nil {
			s.stop()
		}
	})
}

// acquire returns a ready session of ep, reporting whether it was opened
// for this call. The caller must release it.
func (p *pool) acquire(ctx context.Context, ep Endpoint) (*session, bool, error) {
	key := ep.key()
	p.mu.Lock()
	s, ok := p.sessions[key]
	fresh := !ok
	if fresh {
		s = &session{key: key, ready: make(chan struct{}), lastUsed: time.Now()}
		if p.makeRoom() {
			p.sessions[key] = s
			p.scheduleSweep()
		} else {
			s.gone = true // pool full of busy sessions: one-off
		}
		// The handshake is shared by every caller that arrives meanwhile,
		// so it must not depend on the caller that started it.
		go p.open(s, ep)
	}
	s.refs++
	p.mu.Unlock()

	select {
	case <-s.ready:
	case <-ctx.Done():
		p.release(s, false)
		return nil, false, ctx.Err()
	}
	if s.err != nil {
		p.release(s, true)
		return nil, false, s.err
	}
	return s, fresh, nil
}

// open runs the handshake of a new session.
func (p *pool) open(s *session, ep Endpoint) {
	s.cs, s.stop, s.err = p.c.connect(ep)
	close(s.ready)
	if s.err != nil {
		// Leave the error to the waiting callers only.
		p.mu.Lock()
		p.remove(s)
		p.mu.Unlock()
		return
	}
	// Drop the session as soon as its connection ends (an SSE stream cut
	// by a proxy), so no call is sent on a dead session.
	go func() {
		_ = s.cs.Wait()
		p.mu.Lock()
		p.remove(s)
		idle := s.refs == 0
		p.mu.Unlock()
		if idle {
			s.close()
		}
	}()
}

// release returns a session after use; broken drops it from the pool.
func (p *pool) release(s *session, broken bool) {
	p.mu.Lock()
	s.refs--
	s.lastUsed = time.Now()
	if broken {
		p.remove(s)
	}
	done := s.gone && s.refs == 0
	p.mu.Unlock()
	if done {
		// Closing may send a DELETE; keep it off the caller's path.
		go s.close()
	}
}

// remove takes s out of the pool. Called with mu held.
func (p *pool) remove(s *session) {
	if p.sessions[s.key] == s {
		delete(p.sessions, s.key)
	}
	s.gone = true
}

// makeRoom evicts the least recently used idle session when the pool is
// full; false when every pooled session is busy. Called with mu held.
func (p *pool) makeRoom() bool {
	if len(p.sessions) < p.c.opts.MaxSessions {
		return true
	}
	var lru *session
	for _, s := range p.sessions {
		if s.refs == 0 && (lru == nil || s.lastUsed.Before(lru.lastUsed)) {
			lru = s
		}
	}
	if lru == nil {
		return false
	}
	p.remove(lru)
	go lru.close()
	return true
}

// scheduleSweep arms the idle sweep. Called with mu held.
func (p *pool) scheduleSweep() {
	if p.sweeping {
		return
	}
	p.sweeping = true
	time.AfterFunc(p.c.opts.IdleTimeout/2, p.sweep)
}

// sweep closes sessions idle for IdleTimeout and re-arms while any remain.
func (p *pool) sweep() {
	now := time.Now()
	var idle []*session
	p.mu.Lock()
	for _, s := range p.sessions {
		if s.refs == 0 && now.Sub(s.lastUsed) >= p.c.opts.IdleTimeout {
			p.remove(s)
			idle = append(idle, s)
		}
	}
	p.sweeping = false
	if len(p.sessions) > 0 {
		p.scheduleSweep()
	}
	p.mu.Unlock()
	for _, s := range idle {
		go s.close()
	}
}

// closeAll closes every pooled session; busy ones close when released.
func (p *pool) closeAll() {
	var idle []*session
	p.mu.Lock()
	for _, s := range p.sessions {
		p.remove(s)
		if s.refs == 0 {
			idle = append(idle, s)
		}
	}
	p.mu.Unlock()
	for _, s := range idle {
		s.close()
	}
}
