//go:build load

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const (
	rate  = 1000
	count = 30 * rate
)

func compose(t *testing.T, args ...string) string {
	t.Helper()
	env := os.Getenv("COMPOSE_ENV_FILES")
	if env == "" {
		env = "config.env"
	}
	cmd := exec.Command("docker", append([]string{"compose", "-f", "compose.yaml", "--env-file", env}, args...)...)
	cmd.Stderr = os.Stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("docker compose %s: %v", args[0], err)
	}
	return strings.TrimSpace(string(out))
}

func query(t *testing.T, sql string) string {
	t.Helper()
	return compose(t, "exec", "-T", "db", "sh", "-ec",
		`PGPASSWORD="$POSTGRES_PASSWORD" psql -XAt -v ON_ERROR_STOP=1 -h 127.0.0.1 -U "$POSTGRES_USER" -d "$POSTGRES_DB" -c "$1"`, "sh", sql)
}

type sample struct {
	transition
	status int
	err    error
}

func requestWallet(ctx context.Context, client *http.Client, base, id string, delta int) sample {
	method, path, body := "GET", "/api/v1/wallets/"+id, ""
	if delta != 0 {
		op, amount := "DEPOSIT", delta
		if delta < 0 {
			op, amount = "WITHDRAW", -delta
		}
		method, path = "POST", "/api/v1/wallet"
		body = fmt.Sprintf(`{"valletId":%q,"operationType":%q,"amount":%d}`, id, op, amount)
	}
	req, err := http.NewRequestWithContext(ctx, method, base+path, strings.NewReader(body))
	if err != nil {
		return sample{err: err}
	}
	req.Header.Set("Content-Type", "application/json")
	s := sample{transition: transition{delta: delta, start: time.Now()}}
	resp, err := client.Do(req)
	if err != nil {
		s.done, s.err = time.Now(), err
		return s
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	s.done, s.status, s.err = time.Now(), resp.StatusCode, err
	var result struct {
		WalletID string `json:"walletId"`
		Balance  *int   `json:"balance"`
		Error    string `json:"error"`
	}
	if s.err == nil {
		valid := resp.Header.Get("Content-Type") == "application/json" && json.Unmarshal(data, &result) == nil
		if valid && s.status == 409 && result.Error == conflict.Error() && result.Balance == nil && result.WalletID == "" {
			s.err = conflict
		} else if !valid || s.status != 200 || result.WalletID != id || result.Balance == nil || *result.Balance < 0 || result.Error != "" {
			s.err = fmt.Errorf("HTTP %d: %.200s", s.status, data)
		} else {
			s.balance = *result.Balance
		}
	}
	return s
}

func loadWallet(t *testing.T, initial int) (*http.Client, string, string) {
	t.Helper()
	type publisher struct{ Publishers []struct{ PublishedPort int } }
	raw := compose(t, "ps", "--format", "json", "api")
	if !strings.HasPrefix(raw, "[") {
		raw = "[" + raw + "]"
	}
	var services []publisher
	if err := json.Unmarshal([]byte(raw), &services); err != nil {
		t.Fatal(err)
	}
	if len(services) != 1 || len(services[0].Publishers) != 1 || services[0].Publishers[0].PublishedPort == 0 {
		t.Fatal("expected one published API port")
	}
	base := fmt.Sprintf("http://127.0.0.1:%d", services[0].Publishers[0].PublishedPort)
	client := &http.Client{
		Timeout:       5 * time.Second,
		Transport:     &http.Transport{MaxIdleConnsPerHost: rate},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	t.Cleanup(client.CloseIdleConnections)
	id := query(t, "SELECT gen_random_uuid()")
	if !uuid.MatchString(id) {
		t.Fatalf("invalid UUID %q", id)
	}
	seed := requestWallet(t.Context(), client, base, id, initial)
	if seed.err != nil || seed.balance != initial {
		t.Fatalf("seed balance=%d err=%v", seed.balance, seed.err)
	}
	return client, base, id
}

func verifyBalance(t *testing.T, client *http.Client, base, id string, expected int) {
	t.Helper()
	get := requestWallet(t.Context(), client, base, id, 0)
	sql := query(t, fmt.Sprintf("SELECT balance FROM wallets WHERE id='%s'", id))
	t.Logf("wallet=%s GET=%d PostgreSQL=%s expected=%d", id, get.balance, sql, expected)
	if get.err != nil || get.balance != expected || sql != fmt.Sprint(expected) {
		t.Fatalf("incorrect final balance or GET error: %v", get.err)
	}
}

func TestLoad(t *testing.T) {
	runLoad(t, count, 2)
}

func TestLoadHistory(t *testing.T) {
	runLoad(t, count/2, count+1)
}

const (
	interval = time.Second / rate
	maxLag   = 50 * time.Millisecond
)

func nextWrite(due time.Time, writes []time.Time) time.Time {
	if len(writes) >= 5 {
		earliest := writes[len(writes)-5].Add(4 * interval)
		if earliest.After(due) {
			return earliest
		}
	}
	return due
}

func TestPacing(t *testing.T) {
	start := time.Now()
	var writes []time.Time
	now := start
	for i := range rate {
		due := start.Add(time.Duration(i) * interval)
		if i == 100 {
			now = now.Add(40 * time.Millisecond)
		}
		if at := nextWrite(due, writes); at.After(now) {
			now = at
		}
		if now.Before(due) || i >= 5 && now.Sub(writes[i-5]) < 4*interval {
			t.Fatalf("early or burst write %d at %s", i, now.Sub(start))
		}
		writes = append(writes, now)
	}
	if now.Sub(start) != time.Second-interval {
		t.Fatal("did not sustain target rate")
	}
}

func TestLateStart(t *testing.T) {
	var received atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		received.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer server.Close()
	s := scheduledPost(t.Context(), server.Client(), server.URL, "id", 2, time.Now().Add(-maxLag))
	if received.Load() != 0 || s.err == nil {
		t.Fatalf("received=%d sample=%+v", received.Load(), s)
	}
}

func scheduledPost(ctx context.Context, client *http.Client, base, id string, delta int, due time.Time) sample {
	if lag := time.Since(due); lag >= maxLag {
		return sample{err: fmt.Errorf("generator: skipped late start, lag %v", lag)}
	}
	return requestWallet(ctx, client, base, id, delta)
}

func TestQueuedWrite(t *testing.T) {
	var received atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		received.Add(1)
		time.Sleep(4 * maxLag)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer server.Close()
	client := &http.Client{Transport: &http.Transport{MaxConnsPerHost: 1}, Timeout: time.Second}
	defer client.CloseIdleConnections()
	start := time.Now()
	samples, writes, err := sendLoad(t.Context(), client, server.URL, "id", 2, 1, func(i int) time.Time { return start.Add(time.Duration(i) * interval) })
	if err == nil || received.Load() != 1 || len(writes) != 1 || len(samples) != 1 || samples[0].status != 503 {
		t.Fatalf("received=%d written=%d err=%v samples=%+v", received.Load(), len(writes), err, samples)
	}
}

func sendLoad(ctx context.Context, client *http.Client, base, id string, deposit, limit int, due func(int) time.Time) ([]sample, []time.Time, error) {
	deltas := [2]int{deposit, -1}
	samples := make([]sample, count)
	writes := make([]time.Time, 0, count)
	var wg sync.WaitGroup
	defer wg.Wait()
	active := make(chan struct{}, limit)
	for i := range samples {
		time.Sleep(time.Until(nextWrite(due(i), writes)))
		if lag := time.Since(due(i)); lag >= maxLag {
			return samples[:i], writes, fmt.Errorf("generator: stopped before operation %d, dispatch lag %v (limit %v)", i, lag, maxLag)
		}
		select {
		case active <- struct{}{}:
		default:
			return samples[:i], writes, fmt.Errorf("transport: %d requests still in flight, stopped before operation %d", limit, i)
		}
		req, cancel := context.WithCancel(ctx)
		written := make(chan time.Time, 1)
		timer := time.AfterFunc(time.Until(due(i).Add(maxLag)), func() {
			cancel()
			written <- time.Time{}
		})
		trace := &httptrace.ClientTrace{WroteRequest: func(info httptrace.WroteRequestInfo) {
			if info.Err == nil && timer.Stop() {
				written <- time.Now()
			}
		}}
		wg.Go(func() {
			defer func() { <-active }()
			defer cancel()
			samples[i] = scheduledPost(httptrace.WithClientTrace(req, trace), client, base, id, deltas[i%2], due(i))
		})
		at := <-written
		if at.IsZero() {
			return samples[:i+1], writes, fmt.Errorf("transport: no confirmed write for operation %d by %v after its scheduled time", i, maxLag)
		}
		writes = append(writes, at)
		if lag := at.Sub(due(i)); lag >= maxLag {
			return samples[:i+1], writes, fmt.Errorf("transport: stopped at operation %d, write lag %v (limit %v)", i, lag, maxLag)
		}
	}
	return samples, writes, nil
}

func runLoad(t *testing.T, initial, deposit int) {
	client, base, id := loadWallet(t, initial)
	expected := initial + count/2*(deposit-1)
	t.Logf("wallet=%s initial=%d operations=%d target_rps=%d", id, initial, count, rate)

	start := time.Now()
	due := func(i int) time.Time { return start.Add(time.Duration(i) * interval) }
	samples, writes, sendErr := sendLoad(t.Context(), client, base, id, deposit, rate, due)
	elapsed := time.Since(start)
	if sendErr != nil {
		t.Error(sendErr)
	}
	statuses := map[int]int{}
	invalid, serverErrors := 0, 0
	var dispatch, transport, lag, response, latency []time.Duration
	history := make([]transition, len(samples))
	perSecond := make([]int, count/rate+1)
	var first5xx time.Duration
	acknowledged := initial
	for i, s := range samples {
		statuses[s.status]++
		if s.status >= 500 && s.status < 600 {
			serverErrors++
			if serverErrors == 1 || s.done.Sub(start) < first5xx {
				first5xx = s.done.Sub(start)
			}
		}
		if i < len(writes) {
			sent := writes[i]
			lag = append(lag, sent.Sub(due(i)))
			dispatch = append(dispatch, s.start.Sub(due(i)))
			transport = append(transport, sent.Sub(s.start))
			response = append(response, s.done.Sub(sent))
			perSecond[min(int(sent.Sub(start)/time.Second), len(perSecond)-1)]++
		}
		if !s.done.IsZero() {
			latency = append(latency, s.done.Sub(due(i)))
		}
		if s.err != nil {
			if invalid == 0 {
				t.Errorf("operation %d: %v", i, s.err)
			}
			invalid++
			continue
		}
		history[i] = s.transition
		acknowledged += s.delta
	}
	t.Logf("statuses=%v invalid=%d 5xx=%d elapsed=%v completed_rps=%.2f", statuses, invalid, serverErrors, elapsed, float64(len(samples)-statuses[0])/elapsed.Seconds())
	if serverErrors > 0 {
		t.Errorf("API: %d server errors, first 5xx at %v", serverErrors, first5xx)
	}
	t.Logf("writes per second (last bucket is overflow)=%v", perSecond)
	if len(writes) > 1 {
		last := writes[len(writes)-1].Sub(start)
		t.Logf("send_rps=%.2f last_write=%v", float64(len(writes)-1)/last.Seconds(), last)
	}
	report := func(name string, values []time.Duration) {
		if len(values) == 0 {
			return
		}
		slices.Sort(values)
		t.Logf("%s n=%d p95=%v p99=%v max=%v", name, len(values), values[(len(values)*95-1)/100], values[(len(values)*99-1)/100], values[len(values)-1])
	}
	report("dispatch_lag", dispatch)
	report("dispatch_to_write", transport)
	report("write_lag", lag)
	report("write_to_response", response)
	report("scheduled_to_response", latency)
	if len(writes) != count {
		t.Errorf("generator: invalid profile, confirmed %d of %d writes at %d RPS", len(writes), count, rate)
	}
	if elapsed >= count*interval+time.Second {
		t.Error("responses exceeded the completion limit")
	}
	if invalid > 0 || statuses[200] != count || len(writes) != count || len(latency) != count {
		t.Error("incomplete history: missing or invalid responses or timestamps")
		get := requestWallet(t.Context(), client, base, id, 0)
		sql := query(t, fmt.Sprintf("SELECT balance FROM wallets WHERE id='%s'", id))
		t.Logf("incomplete run: acknowledged balance=%d full target=%d GET=%d err=%v PostgreSQL=%s", acknowledged, expected, get.balance, get.err, sql)
		return
	}
	var err error
	if deposit == 2 {
		err = checkMixed(initial, expected, history)
	} else {
		err = checkHistory(history)
	}
	if err != nil {
		t.Error(err)
	}
	verifyBalance(t, client, base, id, expected)
}

func TestOverdraft(t *testing.T) {
	client, base, id := loadWallet(t, 100)
	start := make(chan struct{})
	results := make([]sample, 100)
	var wg sync.WaitGroup
	for i := range results {
		wg.Go(func() {
			<-start
			results[i] = requestWallet(t.Context(), client, base, id, -3)
		})
	}
	close(start)
	wg.Wait()
	var balances []int
	for _, s := range results {
		switch s.err {
		case nil:
			balances = append(balances, s.balance)
		case conflict:
		default:
			t.Fatal(s.err)
		}
	}
	t.Logf("HTTP 200=%d 409=%d", len(balances), len(results)-len(balances))
	if len(balances) != 33 {
		t.Fatalf("expected 33 successful withdrawals, got %d", len(balances))
	}
	slices.Sort(balances)
	for i, balance := range balances {
		if balance != 1+3*i {
			t.Fatalf("unexpected balances %v", balances)
		}
	}
	verifyBalance(t, client, base, id, 1)
}
