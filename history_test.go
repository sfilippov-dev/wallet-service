package main

import (
	"fmt"
	"testing"
	"time"
)

type transition struct {
	delta, balance int
	start, done    time.Time
}

func checkMixed(initial, final int, history []transition) error {
	flow := map[int]int{initial: 1, final: -1}
	next := make(map[int][]int)
	for _, op := range history {
		before := op.balance - op.delta
		flow[before]--
		flow[op.balance]++
		next[before] = append(next[before], op.balance)
	}
	for balance, n := range flow {
		if n != 0 {
			return fmt.Errorf("unmatched transitions at balance %d: %d", balance, n)
		}
	}
	pending := []int{initial}
	for len(pending) > 0 {
		i := len(pending) - 1
		balance := pending[i]
		pending = append(pending[:i], next[balance]...)
		delete(next, balance)
	}
	if len(next) > 0 {
		return fmt.Errorf("unreachable balances: %d", len(next))
	}
	return nil
}

func checkHistory(history []transition) error {
	initial, step := len(history)/2, len(history)+1
	ordered := make([]*transition, len(history))
	for i, op := range history {
		// B = deposits * step + (initial - withdrawals), with the remainder always smaller than step.
		deposits, withdrawals := op.balance/step, initial-op.balance%step
		rank := deposits + withdrawals
		if op.balance < 0 || deposits > initial || withdrawals < 0 || rank < 1 || rank > len(history) {
			return fmt.Errorf("operation %d: impossible balance %d", i, op.balance)
		}
		if ordered[rank-1] != nil {
			return fmt.Errorf("duplicate position %d", rank)
		}
		ordered[rank-1] = &history[i]
	}
	balance := initial
	var latest time.Time
	for i, op := range ordered {
		if balance+op.delta != op.balance {
			return fmt.Errorf("position %d: %d + %d != %d", i+1, balance, op.delta, op.balance)
		}
		if op.done.Before(latest) {
			return fmt.Errorf("position %d precedes an earlier operation", i+1)
		}
		if op.start.After(latest) {
			latest = op.start
		}
		balance = op.balance
	}
	return nil
}

func TestHistory(t *testing.T) {
	mixed := []transition{{delta: 2, balance: 12}, {delta: -1, balance: 11}, {delta: -1, balance: 10}, {delta: 2, balance: 30002}}
	if checkMixed(30000, 30002, mixed) == nil {
		t.Fatal("accepted disconnected cycle")
	}
	mixed[0].balance = 30002
	mixed[1].balance = 30001
	mixed[2].balance = 30000
	if err := checkMixed(30000, 30002, mixed); err != nil {
		t.Fatal(err)
	}
	history := []transition{{delta: 5, balance: 7}, {delta: -1, balance: 10}, {delta: 5, balance: 11}, {delta: -1, balance: 6}}
	if err := checkHistory(history); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []transition{
		{delta: 5, balance: 11}, {delta: -1, balance: 7}, {delta: 5, balance: 4}, {delta: 5, balance: 7, start: time.Now()},
	} {
		history[0] = bad
		if checkHistory(history) == nil {
			t.Errorf("accepted invalid transition %+v", bad)
		}
	}
}
