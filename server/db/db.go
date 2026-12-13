// Package db opens the PostgreSQL connection pool and applies schema
// migrations.
//
// Goose runs the embedded baseline on empty databases and adopts supported
// existing schemas. The v2.42 bridge completes the baseline in the same
// transaction. Later changes live under migrations/.
package db

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"time"

	"github.com/pressly/goose/v3"
	"github.com/pressly/goose/v3/lock"
	"go.uber.org/zap"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"github.com/crestalnetwork/intentkit/server/config"
)

//go:embed migrations/*.sql
var migrationsFS embed.FS

//go:embed baseline.sql
var baselineSQL string

//go:embed upgrade_242.sql
var upgrade242 string

// alembicHead is the revision represented by baseline.sql.
const alembicHead = "d4a8c1e6b2f9"

// Some installations already removed the obsolete agent fee fields.
const alembicFeeRetirement = "f4d9e82a71bc"

// migrationLockID is the advisory lock key serializing migrations across
// instances starting at the same time.
const migrationLockID = 724_311_985_013

// Open connects to PostgreSQL and verifies the connection.
func Open(ctx context.Context, cfg config.DB, log *zap.Logger) (*gorm.DB, error) {
	return OpenDSN(ctx, cfg.DSN(), cfg.MaxConns, log)
}

// OpenDSN connects to the database at dsn with a pool of maxConns.
func OpenDSN(ctx context.Context, dsn string, maxConns int, log *zap.Logger) (*gorm.DB, error) {
	gdb, err := gorm.Open(postgres.Open(dsn), &gorm.Config{
		Logger:                 newGormLogger(log),
		DisableAutomaticPing:   true, // The bounded retry loop below owns the first connection.
		SkipDefaultTransaction: true,
		PrepareStmt:            false,
		TranslateError:         true,
	})
	if err != nil {
		return nil, fmt.Errorf("open database: %w", err)
	}
	sqlDB, err := gdb.DB()
	if err != nil {
		return nil, err
	}
	sqlDB.SetMaxOpenConns(maxConns)
	sqlDB.SetMaxIdleConns(maxConns)
	sqlDB.SetConnMaxIdleTime(5 * time.Minute)
	sqlDB.SetConnMaxLifetime(time.Hour)

	// Wait for the database: containers often start before it accepts
	// connections.
	wait, stop := context.WithTimeout(ctx, time.Minute)
	defer stop()
	for {
		pingCtx, cancel := context.WithTimeout(wait, 3*time.Second)
		err = sqlDB.PingContext(pingCtx)
		cancel()
		if err == nil {
			return gdb, nil
		}
		if wait.Err() == nil {
			log.Warn("waiting for database", zap.Error(err))
		}
		select {
		case <-wait.Done():
			_ = sqlDB.Close()
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, fmt.Errorf("database not reachable: %w", err)
		case <-time.After(time.Second):
		}
	}
}

// Migrate uses the same locked connection for the baseline and SQL migrations.
func Migrate(ctx context.Context, gdb *gorm.DB) error {
	sqlDB, err := gdb.DB()
	if err != nil {
		return err
	}
	files, err := fs.Sub(migrationsFS, "migrations")
	if err != nil {
		return err
	}
	locker, err := lock.NewPostgresSessionLocker(lock.WithLockID(migrationLockID))
	if err != nil {
		return err
	}
	provider, err := goose.NewProvider(goose.DialectPostgres, sqlDB, files,
		goose.WithSessionLocker(locker),
		goose.WithGoMigrations(goose.NewGoMigration(1, &goose.GoFunc{RunTx: baselineUp}, nil)))
	if err != nil {
		return err
	}
	if _, err := provider.Up(ctx); err != nil {
		return fmt.Errorf("migrate: %w", err)
	}
	return nil
}

// baselineUp initializes or adopts a supported database.
func baselineUp(ctx context.Context, sqlDB *sql.Tx) error {
	var agents sql.NullString
	if err := sqlDB.QueryRowContext(ctx, "SELECT to_regclass('public.agents')::text").Scan(&agents); err != nil {
		return err
	}
	if !agents.Valid {
		_, err := sqlDB.ExecContext(ctx, baselineSQL)
		return err
	}
	// Multiple Alembic heads may represent a partially merged schema.
	// Never adopt one based on the arbitrary order of rows.
	var heads int
	var rev string
	err := sqlDB.QueryRowContext(ctx, "SELECT count(*), COALESCE(min(version_num), '') FROM alembic_version_intentkit").Scan(&heads, &rev)
	if err != nil {
		return fmt.Errorf("existing schema without a readable Alembic revision: %w", err)
	}
	if heads != 1 {
		return fmt.Errorf("existing schema: expected exactly one Alembic revision, found %d", heads)
	}
	switch rev {
	case "b3f6a9c2d8e4", "c7e2a5d9f3b1":
		_, err = sqlDB.ExecContext(ctx, upgrade242)
		return err
	case alembicHead, alembicFeeRetirement:
	default:
		return fmt.Errorf("unsupported Alembic revision %s: upgrade to v2.42.0 first", rev)
	}
	return nil
}

type gormLogger struct {
	log *zap.Logger
}

func newGormLogger(log *zap.Logger) logger.Interface {
	return &gormLogger{log: log.Named("gorm")}
}

func (l *gormLogger) LogMode(logger.LogLevel) logger.Interface { return l }

func (l *gormLogger) Info(_ context.Context, msg string, args ...any) {
	l.log.Sugar().Infof(msg, args...)
}

func (l *gormLogger) Warn(_ context.Context, msg string, args ...any) {
	l.log.Sugar().Warnf(msg, args...)
}

func (l *gormLogger) Error(_ context.Context, msg string, args ...any) {
	l.log.Error("database error", zap.String("detail", fmt.Sprintf(msg, args...)))
}

// Trace logs failed and slow statements only.
func (l *gormLogger) Trace(_ context.Context, begin time.Time, _ func() (string, int64), err error) {
	elapsed := time.Since(begin)
	switch {
	case err != nil && !errors.Is(err, gorm.ErrRecordNotFound) && !errors.Is(err, context.Canceled):
		fields := []zap.Field{zap.Duration("elapsed", elapsed), zap.Error(err)}
		if pg, ok := errors.AsType[interface {
			error
			SQLState() string
		}](err); ok {
			fields = append(fields, zap.String("sqlstate", pg.SQLState()))
		}
		l.log.Error("sql error", fields...)
	case elapsed > 500*time.Millisecond:
		l.log.Warn("slow sql", zap.Duration("elapsed", elapsed))
	}
}
