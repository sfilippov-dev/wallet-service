package main

import (
	"context"
	"database/sql"
	"math"
	"os"
	"sync"
	"testing"
)

const id = "11111111-1111-4111-8111-111111111111"

func TestStore(t *testing.T) {
	dsn := os.Getenv("TEST_DSN")
	if dsn == "" {
		t.Skip("set TEST_DSN for integration test")
	}
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(8)
	ddl, err := os.ReadFile("db/schema.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(string(ddl)); err != nil {
		t.Fatal(err)
	}
	var key string
	if err = db.QueryRow("SELECT gen_random_uuid()").Scan(&key); err != nil {
		t.Fatal(err)
	}
	defer db.Exec("DELETE FROM wallets WHERE id=$1", key)
	s := store{db}
	ctx := context.Background()
	assertBalance := func(want int64) {
		t.Helper()
		if got, err := s.balance(ctx, key); err != nil || got != want {
			t.Fatalf("balance = %d, %v, want %d", got, err, want)
		}
	}
	if _, err := s.balance(ctx, key); err != sql.ErrNoRows {
		t.Fatalf("missing balance: got %v, want sql.ErrNoRows", err)
	}
	if _, err := s.change(ctx, key, "WITHDRAW", 1); err != sql.ErrNoRows {
		t.Fatalf("missing withdrawal: got %v, want sql.ErrNoRows", err)
	}
	if _, err := s.balance(ctx, key); err != sql.ErrNoRows {
		t.Fatalf("failed withdrawal created a wallet: %v", err)
	}

	// Race the first insert too. Only 33 of the 100 withdrawals can succeed.
	for _, tc := range []struct {
		op              string
		amount, balance int64
		conflicts       int
	}{
		{"DEPOSIT", 1, 100, 0},
		{"WITHDRAW", 3, 1, 67},
	} {
		start := make(chan struct{})
		results := make(chan error, 100)
		var w sync.WaitGroup
		for range cap(results) {
			w.Go(func() {
				<-start
				_, err := s.change(ctx, key, tc.op, tc.amount)
				results <- err
			})
		}
		close(start)
		w.Wait()
		close(results)
		conflicts := 0
		for err := range results {
			switch err {
			case nil:
			case conflict:
				conflicts++
			default:
				t.Fatalf("%s: %v", tc.op, err)
			}
		}
		if conflicts != tc.conflicts {
			t.Fatalf("%s: got %d conflicts, want %d", tc.op, conflicts, tc.conflicts)
		}
		assertBalance(tc.balance)
	}
	if _, err := s.change(ctx, key, "WITHDRAW", 2); err != conflict {
		t.Fatalf("insufficient funds: got %v, want conflict", err)
	}
	assertBalance(1)
	if got, err := s.change(ctx, key, "WITHDRAW", 1); err != nil || got != 0 {
		t.Fatalf("withdraw exact balance: got %d, %v", got, err)
	}
	assertBalance(0)
	if got, err := s.change(ctx, key, "DEPOSIT", math.MaxInt64); err != nil || got != math.MaxInt64 {
		t.Fatalf("deposit to limit: got %d, %v", got, err)
	}
	if _, err := s.change(ctx, key, "DEPOSIT", 1); err != conflict {
		t.Fatalf("overflow: got %v, want conflict", err)
	}
	assertBalance(math.MaxInt64)
}
