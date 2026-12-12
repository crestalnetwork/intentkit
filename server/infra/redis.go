// Package infra connects the external services the server depends on.
package infra

import (
	"context"
	"crypto/tls"
	"fmt"
	"time"

	"github.com/redis/go-redis/v9"
	"go.uber.org/zap"

	"github.com/crestalnetwork/intentkit/server/config"
)

// OpenRedis connects to Redis, waiting up to a minute for it to come up.
// It returns nil when no host is configured: features that need Redis
// (cross-instance locks and cancels, rate limits) fall back to process-local
// behavior.
func OpenRedis(ctx context.Context, cfg config.Redis, log *zap.Logger) (*redis.Client, error) {
	if cfg.Host == "" {
		return nil, nil
	}
	opts := &redis.Options{
		Addr:     cfg.Addr(),
		Password: cfg.Password,
		DB:       cfg.DB,
		PoolSize: 64,
	}
	if cfg.SSL {
		opts.TLSConfig = &tls.Config{MinVersion: tls.VersionTLS12, ServerName: cfg.Host}
	}
	rdb := redis.NewClient(opts)
	deadline := time.Now().Add(time.Minute)
	for {
		err := rdb.Ping(ctx).Err()
		if err == nil {
			return rdb, nil
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			_ = rdb.Close()
			return nil, fmt.Errorf("connect redis %s: %w", cfg.Addr(), err)
		}
		log.Warn("waiting for redis", zap.Error(err))
		select {
		case <-ctx.Done():
		case <-time.After(2 * time.Second):
		}
	}
}
