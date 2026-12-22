//go:build load

package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptrace"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	rate     = 1000
	count    = 30 * rate
	initial  = 30000
	expected = initial + count/2
)

func compose(t *testing.T, args ...string) string {
	t.Helper()
	cmd := exec.Command("docker", append([]string{"compose", "--env-file", "config.env"}, args...)...)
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
	sent, done      time.Time
	status, balance int
	err             error
}

func requestWallet(client *http.Client, base, id string, delta int) sample {
	method, path, body := "GET", "/api/v1/wallets/"+id, ""
	if delta != 0 {
		op, amount := "DEPOSIT", delta
		if delta < 0 {
			op, amount = "WITHDRAW", -delta
		}
		method, path = "POST", "/api/v1/wallet"
		body = fmt.Sprintf(`{"valletId":%q,"operationType":%q,"amount":%d}`, id, op, amount)
	}
	req, err := http.NewRequest(method, base+path, strings.NewReader(body))
	if err != nil {
		return sample{err: err}
	}
	req.Header.Set("Content-Type", "application/json")
	written := make(chan time.Time, 1)
	trace := &httptrace.ClientTrace{WroteRequest: func(info httptrace.WroteRequestInfo) {
		if info.Err == nil {
			written <- time.Now()
		}
	}}
	resp, err := client.Do(req.WithContext(httptrace.WithClientTrace(req.Context(), trace)))
	if err != nil {
		return sample{err: err}
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	s := sample{status: resp.StatusCode, done: time.Now(), err: err}
	select {
	case s.sent = <-written:
	case <-time.After(time.Second):
		s.err = fmt.Errorf("missing write timestamp")
	}
	var result struct {
		WalletID string `json:"walletId"`
		Balance  *int   `json:"balance"`
	}
	if s.err == nil {
		if s.status != 200 || json.Unmarshal(data, &result) != nil || result.WalletID != id || result.Balance == nil || *result.Balance < 0 {
			s.err = fmt.Errorf("HTTP %d: %.200s", s.status, data)
		} else {
			s.balance = *result.Balance
		}
	}
	return s
}

func TestLoad(t *testing.T) {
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
		Transport:     &http.Transport{MaxIdleConnsPerHost: rate, MaxConnsPerHost: rate},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	defer client.CloseIdleConnections()
	id := query(t, "SELECT gen_random_uuid()")
	if !uuid.MatchString(id) {
		t.Fatalf("invalid UUID %q", id)
	}
	seed := requestWallet(client, base, id, initial)
	if seed.err != nil || seed.balance != initial {
		t.Fatalf("seed balance=%d err=%v", seed.balance, seed.err)
	}
	t.Logf("wallet=%s initial=%d operations=%d target_rps=%d", id, initial, count, rate)

	deltas := [2]int{2, -1}
	samples := make([]sample, count)
	var wg sync.WaitGroup
	start := time.Now()
	due := func(i int) time.Time { return start.Add(time.Duration(i) * (time.Second / rate)) }
	for i := range samples {
		time.Sleep(time.Until(due(i)))
		wg.Go(func() { samples[i] = requestWallet(client, base, id, deltas[i%2]) })
	}
	wg.Wait()
	elapsed := time.Since(start)
	statuses := map[int]int{}
	invalid, serverErrors := 0, 0
	var lag, latency []time.Duration
	// Responses can arrive out of order, so intermediate balances must cancel in aggregate.
	flow := map[int]int{initial: 1, expected: -1}
	last := start
	var perSecond [31]int
	for i, s := range samples {
		statuses[s.status]++
		if s.status >= 500 && s.status < 600 {
			serverErrors++
		}
		if !s.sent.IsZero() {
			lag = append(lag, s.sent.Sub(due(i)))
			second := int(s.sent.Sub(start) / time.Second)
			perSecond[min(second, len(perSecond)-1)]++
			if s.sent.After(last) {
				last = s.sent
			}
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
		flow[s.balance-deltas[i%2]]--
		flow[s.balance]++
	}
	t.Logf("statuses=%v invalid=%d 5xx=%d elapsed=%v completed_rps=%.2f", statuses, invalid, serverErrors, elapsed, count/elapsed.Seconds())
	t.Logf("writes per second (30 buckets + overflow)=%v", perSecond)
	if len(lag) > 1 {
		t.Logf("send_rps=%.2f last_write=%v", (float64(len(lag))-1)/last.Sub(start).Seconds(), last.Sub(start))
	}
	report := func(name string, values []time.Duration) {
		if len(values) == 0 {
			return
		}
		slices.Sort(values)
		t.Logf("%s n=%d p95=%v p99=%v max=%v", name, len(values), values[(len(values)*95-1)/100], values[(len(values)*99-1)/100], values[len(values)-1])
	}
	report("write_lag", lag)
	report("scheduled_to_response", latency)
	if invalid > 0 || statuses[200] != count || len(lag) != count || len(latency) != count {
		t.Fatal("missing or invalid responses or timestamps")
	}
	for balance, n := range flow {
		if n != 0 {
			t.Errorf("unmatched transitions at balance %d: %d", balance, n)
			break
		}
	}
	if last.Sub(start) >= 31*time.Second || lag[count-1] >= time.Second || lag[count*99/100-1] >= 100*time.Millisecond {
		t.Error("load generator fell behind schedule")
	}
	if elapsed >= 31*time.Second {
		t.Error("responses exceeded the completion limit")
	}
	get := requestWallet(client, base, id, 0)
	sql := query(t, fmt.Sprintf("SELECT balance FROM wallets WHERE id='%s'", id))
	t.Logf("wallet=%s GET=%d PostgreSQL=%s expected=%d", id, get.balance, sql, expected)
	if get.err != nil || get.balance != expected || sql != fmt.Sprint(expected) {
		t.Fatalf("incorrect final balance or GET error: %v", get.err)
	}
}
