package main

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

func testWallet(t *testing.T) (store, string) {
	t.Helper()
	dsn := os.Getenv("TEST_DSN")
	if dsn == "" {
		t.Skip("set TEST_DSN for integration test")
	}
	db, err := openDatabase(dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	db.SetMaxOpenConns(8)
	ddl, err := os.ReadFile("db/schema.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(string(ddl)); err != nil {
		t.Fatal(err)
	}
	var key string
	if err := db.QueryRow("SELECT gen_random_uuid()").Scan(&key); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := db.Exec("DELETE FROM wallets WHERE id=$1", key); err != nil {
			t.Error(err)
		}
	})
	return store{db}, key
}

func TestDatabaseWaits(t *testing.T) {
	s, key := testWallet(t)
	s.db.SetMaxOpenConns(2)
	if _, err := s.change(t.Context(), key, "DEPOSIT", 10); err != nil {
		t.Fatal(err)
	}
	t.Run("pool", func(t *testing.T) {
		s.db.SetMaxOpenConns(1)
		defer s.db.SetMaxOpenConns(2)
		conn, err := s.db.Conn(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		before := s.db.Stats().WaitCount
		_, err = s.balance(ctx, key)
		if !errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil || s.db.Stats().WaitCount == before {
			t.Fatalf("waiting for connection: err=%v parent=%v stats=%+v", err, ctx.Err(), s.db.Stats())
		}
	})
	for _, name := range []string{"deadline", "cancel"} {
		t.Run(name, func(t *testing.T) {
			tx, err := s.db.Begin()
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			if _, err := tx.Exec("SELECT id FROM wallets WHERE id=$1 FOR UPDATE", key); err != nil {
				t.Fatal(err)
			}
			// The server timeout would otherwise hide a missing application deadline.
			if _, err := s.db.Exec("SET statement_timeout = 0"); err != nil {
				t.Fatal(err)
			}
			started := time.Now()
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			done := make(chan error, 1)
			go func() {
				_, err := s.change(ctx, key, "WITHDRAW", 1)
				done <- err
			}()
			for {
				var blocked bool
				err := tx.QueryRowContext(ctx, "SELECT EXISTS (SELECT FROM pg_locks WHERE NOT granted AND pg_backend_pid() = ANY(pg_blocking_pids(pid)))").Scan(&blocked)
				if err != nil {
					t.Fatal(err)
				}
				if blocked {
					break
				}
				time.Sleep(10 * time.Millisecond)
			}
			want := context.DeadlineExceeded
			limit := 6 * time.Second
			if name == "cancel" {
				cancel()
				want = context.Canceled
				limit = time.Second
			}
			select {
			case err := <-done:
				var pgErr *pgconn.PgError
				canceled := errors.Is(err, want) || errors.As(err, &pgErr) && pgErr.Code == "57014"
				if !canceled || errors.Is(ctx.Err(), context.DeadlineExceeded) || name == "deadline" && time.Since(started) < dbTimeout {
					t.Fatalf("waiting for row: err=%v parent=%v", err, ctx.Err())
				}
			case <-time.After(limit):
				t.Fatal("database wait did not end")
			}
		})
	}
	if n := s.db.Stats().InUse; n != 0 {
		t.Fatalf("%d connections still in use", n)
	}
	if got, err := s.change(t.Context(), key, "DEPOSIT", 1); err != nil || got != 11 {
		t.Fatalf("after waits: balance=%d err=%v", got, err)
	}
}
