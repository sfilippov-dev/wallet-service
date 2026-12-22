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
	if _, e := s.change(ctx, key, "WITHDRAW", 1); e != sql.ErrNoRows {
		t.Fatal(e)
	}
	for _, op := range []string{"DEPOSIT", "WITHDRAW"} {
		var w sync.WaitGroup
		for range 100 {
			w.Go(func() {
				_, e := s.change(ctx, key, op, 1)
				if e != nil {
					t.Error(e)
				}
			})
		}
		w.Wait()
		want := int64(100)
		if op == "WITHDRAW" {
			want = 0
		}
		if n, e := s.balance(ctx, key); n != want || e != nil {
			t.Fatal(n, e)
		}
	}
	if _, e := s.change(ctx, key, "WITHDRAW", 1); e != conflict {
		t.Fatal(e)
	}
	if _, e := s.change(ctx, key, "DEPOSIT", math.MaxInt64); e != nil {
		t.Fatal(e)
	}
	if _, e := s.change(ctx, key, "DEPOSIT", 1); e != conflict {
		t.Fatal(e)
	}
}
