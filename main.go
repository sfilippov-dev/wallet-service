package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"os"
	"os/signal"
	"regexp"
	"strings"
	"syscall"
	"time"
)

type wallets interface {
	balance(context.Context, string) (int64, error)
	change(context.Context, string, string, int64) (int64, error)
}

var uuid = regexp.MustCompile("(?i)^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$")

type request struct {
	id, op string
	amount int64
}

func parseRequest(body io.Reader) (request, bool) {
	var p request
	d := json.NewDecoder(body)
	if start, err := d.Token(); err != nil || start != json.Delim('{') {
		return p, false
	}
	seen := make(map[string]bool)
	for d.More() {
		token, err := d.Token()
		key, ok := token.(string)
		if err != nil || !ok || seen[key] {
			return p, false
		}
		seen[key] = true
		switch key {
		case "walletId", "valletId":
			var id string
			if d.Decode(&id) != nil || !uuid.MatchString(id) {
				return p, false
			}
			if p.id != "" && !strings.EqualFold(p.id, id) {
				return p, false
			}
			p.id = id
		case "operationType":
			if d.Decode(&p.op) != nil || (p.op != "DEPOSIT" && p.op != "WITHDRAW") {
				return p, false
			}
		case "amount":
			if d.Decode(&p.amount) != nil || p.amount <= 0 {
				return p, false
			}
		default:
			return p, false
		}
	}
	if end, err := d.Token(); err != nil || end != json.Delim('}') || d.Decode(new(any)) != io.EOF {
		return p, false
	}
	return p, p.id != "" && p.op != "" && p.amount > 0
}

func reply(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func result(w http.ResponseWriter, id string, n int64, err error) {
	switch {
	case err == nil:
		reply(w, 200, map[string]any{"walletId": strings.ToLower(id), "balance": n})
	case errors.Is(err, sql.ErrNoRows):
		reply(w, 404, map[string]string{"error": "wallet not found"})
	case errors.Is(err, conflict):
		reply(w, 409, map[string]string{"error": conflict.Error()})
	default:
		log.Printf("database: %v", err)
		reply(w, 503, map[string]string{"error": "database unavailable"})
	}
}

func invalid(w http.ResponseWriter) {
	reply(w, 400, map[string]string{"error": "invalid wallet request"})
}

func routes(s wallets) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/wallets/{id}", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		if !uuid.MatchString(id) {
			invalid(w)
			return
		}
		n, err := s.balance(r.Context(), id)
		result(w, id, n, err)
	})
	mux.HandleFunc("POST /api/v1/wallet", func(w http.ResponseWriter, r *http.Request) {
		p, ok := parseRequest(http.MaxBytesReader(w, r.Body, 4096))
		if !ok {
			invalid(w)
			return
		}
		n, err := s.change(r.Context(), p.id, p.op, p.amount)
		result(w, p.id, n, err)
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet || r.Method == http.MethodHead {
			id, ok := strings.CutPrefix(r.URL.EscapedPath(), "/api/v1/wallets/")
			if ok && (id == "" || id == "." || id == ".." || strings.HasPrefix(id, "/")) {
				invalid(w)
				return
			}
		}
		mux.ServeHTTP(w, r)
	})
}

func healthcheck(base string) error {
	const id = "00000000-0000-0000-0000-000000000000"
	client := http.Client{Timeout: 2 * time.Second}
	resp, err := client.Get(base + "/api/v1/wallets/" + id)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	var result struct {
		WalletID string `json:"walletId"`
		Error    string `json:"error"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return err
	}
	if (resp.StatusCode == 404 && result.Error == "wallet not found") ||
		(resp.StatusCode == 200 && result.WalletID == id) {
		return nil
	}
	return errors.New("wallet API not ready")
}

func main() {
	if len(os.Args) == 2 && os.Args[1] == "healthcheck" {
		if err := healthcheck("http://127.0.0.1" + os.Getenv("HTTP_ADDR")); err != nil {
			log.Fatal(err)
		}
		return
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx); err != nil {
		log.Fatal(err)
	}
}

func run(ctx context.Context) error {
	db, err := openDatabase("")
	if err != nil {
		return err
	}
	defer db.Close()
	startup, cancel := context.WithTimeout(ctx, dbTimeout)
	var superuser bool
	err = db.QueryRowContext(startup, "SELECT rolsuper FROM pg_roles WHERE rolname=current_user").Scan(&superuser)
	cancel()
	if err != nil {
		return err
	}
	if superuser {
		return errors.New("the API requires a non-superuser database role")
	}
	srv := &http.Server{
		Addr:              os.Getenv("HTTP_ADDR"),
		Handler:           routes(store{db}),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	stopped := make(chan error, 1)
	go func() { stopped <- srv.ListenAndServe() }()
	select {
	case err := <-stopped:
		return err
	case <-ctx.Done():
		drain, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if err := srv.Shutdown(drain); err != nil {
			srv.Close()
			return err
		}
		if err := <-stopped; !errors.Is(err, http.ErrServerClosed) {
			return err
		}
		return nil
	}
}
