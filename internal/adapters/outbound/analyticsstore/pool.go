// Package analyticsstore holds the Postgres adapters of the analytics read
// side (ADR 0006) over the SEPARATE analytical database: Projection (the
// writer used by cmd/inbound-projector), Reader (the read-only report
// queries used by cmd/inbound-reports), and Memory, an in-memory twin of
// both for tests. The same contract test runs against Memory and Postgres.
// No OLTP package may import this one (arch test).
package analyticsstore

import (
	"context"
	"errors"
	"fmt"

	"github.com/exaring/otelpgx"
	"github.com/golang-migrate/migrate/v4"
	_ "github.com/golang-migrate/migrate/v4/database/postgres" // the postgres:// driver
	"github.com/golang-migrate/migrate/v4/source/iofs"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/claudioed/inbound-receiving/analytics"
	"github.com/claudioed/inbound-receiving/internal/adapters/pgtrace"
)

const (
	// MaxConns is the projector's connection ceiling: one consumer loop
	// issuing single-event upserts needs very few.
	MaxConns = 5
	// ReportsMaxConns is the reports process's ceiling (stateless reads,
	// horizontally scalable by the chart).
	ReportsMaxConns = 5
	// StatementTimeout bounds one projector statement.
	StatementTimeout = "10s"
	// ReportsStatementTimeout bounds one report query: aggregates over a
	// caller-chosen range (at most 366 days) get more headroom than a
	// single-row upsert, but never run unbounded.
	ReportsStatementTimeout = "15s"
)

// RunMigrations applies every pending embedded analytical migration
// (analytics/migrations) against databaseURL, a DIRECT DSN (golang-migrate's
// advisory lock does not survive PgBouncer transaction pooling).
func RunMigrations(databaseURL string) error {
	src, err := iofs.New(analytics.Migrations, "migrations")
	if err != nil {
		return fmt.Errorf("open embedded analytics migrations: %w", err)
	}
	m, err := migrate.NewWithSourceInstance("iofs", src, databaseURL)
	if err != nil {
		return err
	}
	defer func() { _, _ = m.Close() }()
	if err := m.Up(); err != nil && !errors.Is(err, migrate.ErrNoChange) {
		return err
	}
	return nil
}

// NewPool opens the WRITER pool over the analytical database.
func NewPool(ctx context.Context, databaseURL string) (*pgxpool.Pool, error) {
	return newPool(ctx, databaseURL, MaxConns, StatementTimeout, false)
}

// NewReadOnlyPool opens the READER pool: every connection defaults to
// read-only transactions, so a bug in cmd/inbound-reports cannot mutate the
// model even if its database role could (defence in depth on top of the
// role).
func NewReadOnlyPool(ctx context.Context, databaseURL string) (*pgxpool.Pool, error) {
	return newPool(ctx, databaseURL, ReportsMaxConns, ReportsStatementTimeout, true)
}

func newPool(ctx context.Context, databaseURL string, maxConns int32, statementTimeout string, readOnly bool) (*pgxpool.Pool, error) {
	cfg, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		return nil, err
	}
	cfg.MaxConns = maxConns
	if readOnly {
		if cfg.ConnConfig.RuntimeParams == nil {
			cfg.ConnConfig.RuntimeParams = map[string]string{}
		}
		cfg.ConnConfig.RuntimeParams["default_transaction_read_only"] = "on"
	}
	cfg.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
		_, err := conn.Exec(ctx, fmt.Sprintf("SET statement_timeout = '%s'", statementTimeout))
		return err
	}
	cfg.ConnConfig.Tracer = pgtrace.NewTracer()
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, err
	}
	if err := otelpgx.RecordStats(pool); err != nil {
		pool.Close()
		return nil, fmt.Errorf("analyticsstore: record pool stats: %w", err)
	}
	return pool, nil
}
