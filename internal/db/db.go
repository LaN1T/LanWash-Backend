// Package db — подключение к PostgreSQL, миграции и транзакции.
package db

import (
	"context"
	"database/sql"
	"embed"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
)

//go:embed migrations/*.sql
var migrations embed.FS

// Q — общий интерфейс пула и транзакции.
type Q interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// Limits — защита базы от зависших запросов и транзакций. Нулевые значения — без ограничения (для миграций).
type Limits struct {
	StatementTimeout         time.Duration
	LockTimeout              time.Duration
	IdleInTransaction        time.Duration
	MaxConns, MinConns       int32
	MaxConnLifetime, MaxIdle time.Duration
}

// ServerLimits — для API: запрос дольше 15 с или блокировка дольше 5 с — ошибка, а не зависание пула.
var ServerLimits = Limits{StatementTimeout: 15 * time.Second, LockTimeout: 5 * time.Second, IdleInTransaction: 30 * time.Second,
	MaxConns: 20, MinConns: 2, MaxConnLifetime: time.Hour, MaxIdle: 15 * time.Minute}

func Open(ctx context.Context, url string) (*pgxpool.Pool, error) {
	return OpenWith(ctx, url, Limits{})
}

// OpenWith открывает пул с ограничениями. Размер пула из DATABASE_URL (pool_max_conns) важнее значения по умолчанию.
func OpenWith(ctx context.Context, url string, l Limits) (*pgxpool.Pool, error) {
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		return nil, fmt.Errorf("DATABASE_URL: %w", err)
	}
	params := cfg.ConnConfig.RuntimeParams
	for name, d := range map[string]time.Duration{"statement_timeout": l.StatementTimeout, "lock_timeout": l.LockTimeout,
		"idle_in_transaction_session_timeout": l.IdleInTransaction} {
		if d > 0 {
			params[name] = fmt.Sprint(d.Milliseconds())
		}
	}
	if l.MaxConns > 0 && !strings.Contains(url, "pool_max_conns") {
		cfg.MaxConns = l.MaxConns
	}
	if l.MinConns > 0 && !strings.Contains(url, "pool_min_conns") {
		cfg.MinConns = l.MinConns
	}
	if l.MaxConnLifetime > 0 {
		cfg.MaxConnLifetime = l.MaxConnLifetime
	}
	if l.MaxIdle > 0 {
		cfg.MaxConnIdleTime = l.MaxIdle
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, err
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("подключение к базе: %w", err)
	}
	return pool, nil
}

// Migrate применяет вшитые миграции.
func Migrate(ctx context.Context, pool *pgxpool.Pool) error {
	goose.SetBaseFS(migrations)
	goose.SetLogger(goose.NopLogger())
	if err := goose.SetDialect("postgres"); err != nil {
		return err
	}
	conn := stdlib.OpenDBFromPool(pool)
	defer func(c *sql.DB) { _ = c.Close() }(conn)
	return goose.UpContext(ctx, conn, "migrations")
}

// Tx выполняет fn в одной транзакции. Ошибка fn откатывает её.
func Tx(ctx context.Context, pool *pgxpool.Pool, fn func(tx pgx.Tx) error) error {
	return pgx.BeginFunc(ctx, pool, fn)
}

// Lock берёт транзакционные advisory-блокировки по ключам в фиксированном порядке, чтобы не было взаимных блокировок.
func Lock(ctx context.Context, tx pgx.Tx, keys ...string) error {
	keys = slices.Clone(keys)
	slices.Sort(keys)
	keys = slices.Compact(keys)
	for _, key := range keys {
		if _, err := tx.Exec(ctx, "select pg_advisory_xact_lock(hashtextextended($1, 0))", key); err != nil {
			return err
		}
	}
	return nil
}

// All собирает строки запроса в срез структур по тегам db. Пустой результат — пустой срез, не nil.
func All[T any](ctx context.Context, q Q, query string, args ...any) ([]T, error) {
	rows, err := q.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	items, err := pgx.CollectRows(rows, pgx.RowToStructByNameLax[T])
	if err != nil {
		return nil, err
	}
	if items == nil {
		items = []T{}
	}
	return items, nil
}

// Column собирает первый столбец строк запроса (например, id) в срез.
func Column[T any](ctx context.Context, q Q, query string, args ...any) ([]T, error) {
	rows, err := q.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[T])
}

// One возвращает одну строку или nil, если её нет.
func One[T any](ctx context.Context, q Q, query string, args ...any) (*T, error) {
	rows, err := q.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	item, err := pgx.CollectOneRow(rows, pgx.RowToAddrOfStructByNameLax[T])
	if err == pgx.ErrNoRows {
		return nil, nil
	}
	return item, err
}
