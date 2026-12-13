package api

import (
	"context"
	"net/http"
	"sync"
	"time"

	"github.com/labstack/echo/v5"
	"go.uber.org/zap"
)

const (
	probeTimeout = 2 * time.Second
	probeTTL     = 2 * time.Second
)

type dependency struct {
	name   string
	check  func(context.Context) bool
	failed bool
}

// Only probe the configured dependencies. Never contact a model provider,
// write an object or return infrastructure details to an unauthenticated caller.
func (s *Server) readiness() echo.HandlerFunc {
	env := s.env
	p := &readinessProbe{log: s.log}
	p.add("postgres", func(ctx context.Context) bool {
		if env.DB == nil {
			return false
		}
		db, err := env.DB.DB()
		return err == nil && db.PingContext(ctx) == nil
	})
	if env.Redis != nil || env.Config != nil && env.Config.Redis.Host != "" {
		p.add("redis", func(ctx context.Context) bool {
			return env.Redis != nil && env.Redis.WithTimeout(time.Second).Ping(ctx).Err() == nil
		})
	}
	store, ok := env.Storage.(interface{ Ping(context.Context) error })
	if ok || env.Config != nil && env.Config.S3.Enabled() {
		p.add("storage", func(ctx context.Context) bool {
			return ok && store.Ping(ctx) == nil
		})
	}
	return p.serve
}

type readinessProbe struct {
	log    *zap.Logger
	deps   []dependency
	mu     sync.Mutex
	latest *probeResult
}

type probeResult struct {
	done    chan struct{}
	expires time.Time
	ready   bool
}

func (p *readinessProbe) add(name string, check func(context.Context) bool) {
	p.deps = append(p.deps, dependency{name: name, check: check})
}

func (p *readinessProbe) serve(c *echo.Context) error {
	c.Response().Header().Set("Cache-Control", "no-store")
	ctx, cancel := context.WithTimeout(c.Request().Context(), probeTimeout)
	defer cancel()
	if p.ready(ctx) {
		return c.JSON(http.StatusOK, map[string]string{"status": "ready"})
	}
	return c.JSON(http.StatusServiceUnavailable, map[string]string{"status": "not_ready"})
}

// Share a single check across callers, including when a driver is slow to
// return after its deadline. Each caller can stop waiting independently.
func (p *readinessProbe) ready(ctx context.Context) bool {
	if ctx.Err() != nil {
		return false
	}
	p.mu.Lock()
	result := p.latest
	if result == nil || !result.expires.IsZero() && time.Now().After(result.expires) {
		result = &probeResult{done: make(chan struct{})}
		p.latest = result
		go p.collect(result)
	}
	p.mu.Unlock()
	select {
	case <-ctx.Done():
		return false
	case <-result.done:
		return result.ready
	}
}

func (p *readinessProbe) collect(result *probeResult) {
	ctx, cancel := context.WithTimeout(context.Background(), probeTimeout)
	defer cancel()
	var wg sync.WaitGroup
	for i := range p.deps {
		d := &p.deps[i]
		wg.Go(func() {
			failed := !d.check(ctx) || ctx.Err() != nil
			if failed != d.failed {
				if failed {
					p.log.Warn("dependency unavailable", zap.String("dependency", d.name))
				} else {
					p.log.Info("dependency recovered", zap.String("dependency", d.name))
				}
				d.failed = failed
			}
		})
	}
	wg.Wait()
	result.ready = ctx.Err() == nil
	for _, dep := range p.deps {
		result.ready = result.ready && !dep.failed
	}
	p.mu.Lock()
	result.expires = time.Now().Add(probeTTL)
	close(result.done)
	p.mu.Unlock()
}
