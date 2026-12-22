package main

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgconn/ctxwatch"
	"github.com/jackc/pgx/v5/stdlib"
)

const dbTimeout = 3 * time.Second

func openDatabase(dsn string) (*sql.DB, error) {
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		return nil, err
	}
	cfg.ConnectTimeout = 2 * time.Second
	cfg.RuntimeParams["statement_timeout"] = "3500"
	cfg.BuildContextWatcherHandler = func(conn *pgconn.PgConn) ctxwatch.Handler {
		return &pgconn.CancelRequestContextWatcherHandler{Conn: conn, DeadlineDelay: 500 * time.Millisecond}
	}
	db := stdlib.OpenDB(*cfg)
	db.SetMaxOpenConns(12)
	db.SetMaxIdleConns(12)
	return db, nil
}

type store struct{ db *sql.DB }

var conflict = errors.New("insufficient funds or balance overflow")

func (s store) balance(ctx context.Context, id string) (int64, error) {
	ctx, cancel := context.WithTimeout(ctx, dbTimeout)
	defer cancel()
	var n int64
	err := s.db.QueryRowContext(ctx, "SELECT balance FROM wallets WHERE id=$1", id).Scan(&n)
	return n, err
}

func (s store) change(ctx context.Context, id, op string, amount int64) (int64, error) {
	if amount <= 0 || (op != "DEPOSIT" && op != "WITHDRAW") {
		return 0, errors.New("invalid operation")
	}
	q := `INSERT INTO wallets(id,balance) VALUES($1,$2)
ON CONFLICT(id) DO UPDATE SET balance=wallets.balance+EXCLUDED.balance
WHERE wallets.balance<=9223372036854775807-EXCLUDED.balance RETURNING balance`
	if op == "WITHDRAW" {
		// A separate existence check could observe a concurrent first deposit.
		q = `WITH locked AS (SELECT id,balance FROM wallets WHERE id=$1 FOR UPDATE),
changed AS (UPDATE wallets w SET balance=l.balance-$2 FROM locked l
WHERE w.id=l.id AND l.balance >= $2 RETURNING w.balance)
SELECT (SELECT balance FROM changed) FROM locked`
	}
	ctx, cancel := context.WithTimeout(ctx, dbTimeout)
	defer cancel()
	var n sql.NullInt64
	err := s.db.QueryRowContext(ctx, q, id, amount).Scan(&n)
	if op == "DEPOSIT" && errors.Is(err, sql.ErrNoRows) || err == nil && !n.Valid {
		return 0, conflict
	}
	return n.Int64, err
}
