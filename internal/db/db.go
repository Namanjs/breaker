package db

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"net/url"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed schema.sql
var schema string

type Store struct {
	pool *pgxpool.Pool
	tx   pgx.Tx
}

var ErrDatabaseConnect = errors.New("database connection failed")

func New(ctx context.Context, databaseURL string) (*Store, error) {
	pool, err := pgxpool.New(ctx, databaseURL)
	if err != nil {
		var parseErr *pgconn.ParseConfigError
		var urlErr *url.Error
		if errors.As(err, &parseErr) || errors.As(err, &urlErr) {
			return nil, errors.New("configure database pool: invalid DATABASE_URL")
		}
		return nil, fmt.Errorf("configure database pool: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		if ctx.Err() != nil {
			return nil, fmt.Errorf("ping database: %w", ctx.Err())
		}
		return nil, fmt.Errorf("ping database: %w", ErrDatabaseConnect)
	}
	return &Store{pool: pool}, nil
}

func (s *Store) Close() {
	s.pool.Close()
}

func (s *Store) Migrate(ctx context.Context) error {
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		// Serialize schema creation when multiple processes start together.
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtext('breaker.schema'))"); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, schema)
		return err
	})
	if err != nil {
		return fmt.Errorf("migrate database: %w", err)
	}
	return nil
}

type executor interface {
	Begin(context.Context) (pgx.Tx, error)
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
	Query(context.Context, string, ...any) (pgx.Rows, error)
	QueryRow(context.Context, string, ...any) pgx.Row
}

func (s *Store) executor() executor {
	if s.tx != nil {
		return s.tx
	}
	return s.pool
}

// WithSeedTransaction serializes demo seed operations and commits their writes together.
func (s *Store) WithSeedTransaction(ctx context.Context, fn func(*Store) error) error {
	return pgx.BeginFunc(ctx, s.executor(), func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtext('breaker.demo_seed'))"); err != nil {
			return err
		}
		return fn(&Store{pool: s.pool, tx: tx})
	})
}
