// Package testdb gives tests a fresh, migrated PostgreSQL database.
//
// Tests using it are skipped unless INTENTKIT_TEST_PG points at a server
// (a postgres:// URL with rights to create databases), e.g.
//
//	INTENTKIT_TEST_PG=postgres://postgres@127.0.0.1:5432/postgres?sslmode=disable
package testdb

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"testing"

	_ "github.com/jackc/pgx/v5/stdlib" // database/sql driver for admin statements
	"github.com/redis/go-redis/v9"
	"github.com/rs/xid"
	"go.uber.org/zap"
	"gorm.io/gorm"

	"github.com/crestalnetwork/intentkit/server/db"
)

// EnvVar names the admin connection URL.
const EnvVar = "INTENTKIT_TEST_PG"

// New creates an empty database, applies all migrations and drops the
// database when the test ends.
func New(t testing.TB) *gorm.DB {
	t.Helper()
	gdb, _ := NewWithDSN(t, true)
	return gdb
}

// NewWithDSN is New returning the DSN too; migrate=false leaves it empty.
func NewWithDSN(t testing.TB, migrate bool) (*gorm.DB, string) {
	t.Helper()
	admin := os.Getenv(EnvVar)
	if admin == "" {
		t.Skipf("%s not set", EnvVar)
	}
	ctx := context.Background()
	name := "ikt_" + xid.New().String()
	adminDB, err := sql.Open("pgx", admin)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := adminDB.ExecContext(ctx, "CREATE DATABASE "+name); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = adminDB.ExecContext(context.Background(), "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)")
		_ = adminDB.Close()
	})

	u, err := url.Parse(admin)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + name
	dsn := u.String()
	gdb, err := db.OpenDSN(ctx, dsn, 10, zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if s, err := gdb.DB(); err == nil {
			_ = s.Close()
		}
	})
	if migrate {
		if err := db.Migrate(ctx, gdb); err != nil {
			t.Fatal(fmt.Errorf("migrate test database: %w", err))
		}
	}
	return gdb, dsn
}

// RedisEnvVar names the Redis URL of tests that need one.
const RedisEnvVar = "INTENTKIT_TEST_REDIS"

// Redis connects to the test Redis, skipping the test when none is set.
func Redis(t testing.TB) *redis.Client {
	t.Helper()
	u := os.Getenv(RedisEnvVar)
	if u == "" {
		t.Skip(RedisEnvVar + " not set")
	}
	opt, err := redis.ParseURL(u)
	if err != nil {
		t.Fatalf("%s: %v", RedisEnvVar, err)
	}
	rdb := redis.NewClient(opt)
	t.Cleanup(func() { _ = rdb.Close() })
	return rdb
}
