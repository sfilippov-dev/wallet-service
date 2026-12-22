package main

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func TestAPI(t *testing.T) {
	dsn := os.Getenv("TEST_DSN")
	if dsn == "" {
		t.Skip("set TEST_DSN for integration test")
	}
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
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
	defer db.Exec("DELETE FROM wallets WHERE id=$1", key)
	h := routes(store{db})
	get := "/api/v1/wallets/" + key
	post := "/api/v1/wallet"
	deposit := fmt.Sprintf(`{"valletId":%q,"operationType":"DEPOSIT","amount":1000}`, key)
	withdraw := fmt.Sprintf(`{"walletId":%q,"operationType":"WITHDRAW","amount":400}`, key)
	both := fmt.Sprintf(`{"valletId":%q,"walletId":%q,"operationType":"DEPOSIT","amount":1}`, key, strings.ToUpper(key))
	for _, tc := range []struct {
		method, path, body string
		status             int
		balance            int64
	}{
		{"GET", get, "", 404, 0},
		{"POST", post, withdraw, 404, 0},
		{"POST", post, deposit, 200, 1000},
		{"POST", post, withdraw, 200, 600},
		{"GET", get, "", 200, 600},
		{"POST", post, strings.Replace(withdraw, "400}", "601}", 1), 409, 600},
		{"POST", post, strings.Replace(deposit, "1000}", "9223372036854775807}", 1), 409, 600},
		{"POST", post, strings.Replace(both, key, id, 1), 400, 600},
		{"POST", post, both, 200, 601},
		{"GET", get, "", 200, 601},
	} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body)))
		if w.Code != tc.status || w.Header().Get("Content-Type") != "application/json" {
			t.Fatalf("%+v: got %d %s", tc, w.Code, w.Body)
		}
		var got struct {
			WalletID string `json:"walletId"`
			Balance  int64
			Error    string
		}
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if tc.status == 200 {
			if got.WalletID != key || got.Balance != tc.balance || got.Error != "" {
				t.Fatalf("%+v: got %+v", tc, got)
			}
		} else if got.Error == "" {
			t.Fatalf("%+v: missing error", tc)
		}
		var balance int64
		err := db.QueryRow("SELECT balance FROM wallets WHERE id=$1", key).Scan(&balance)
		if tc.status == 404 {
			if err != sql.ErrNoRows {
				t.Fatalf("expected missing wallet, got %d, %v", balance, err)
			}
		} else if err != nil || balance != tc.balance {
			t.Fatalf("%+v: database balance %d, %v", tc, balance, err)
		}
	}
}

func TestAPIInvalidFields(t *testing.T) {
	h := routes(nil)
	good := `{"walletId":"` + id + `","operationType":"DEPOSIT","amount":5}`
	check := func(method, path, body string) {
		t.Helper()
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(method, path, strings.NewReader(body)))
		if w.Code != 400 || !json.Valid(w.Body.Bytes()) {
			t.Errorf("%s %s %.160s: got %d %s", method, path, body, w.Code, w.Body)
		}
	}
	for _, value := range []string{"invalid", ".", "..", "", "/" + id, "bad%2Fid"} {
		check("GET", "/api/v1/wallets/"+value, "")
	}
	for _, body := range []string{
		"", "{}", "null", "[]", "{", good + "{}", good + "x", good + strings.Repeat(" ", 4096),
		strings.Replace(good, id, "invalid", 1),
		`{"walletId":"","valletId":"` + id + `","operationType":"DEPOSIT","amount":5}`,
		strings.Replace(good, "DEPOSIT", "UNKNOWN", 1),
		strings.Replace(good, ":5", ":0", 1),
		strings.Replace(good, ":5", ":null", 1),
		strings.Replace(good, `"DEPOSIT"`, "null", 1),
		strings.Replace(good, ":5", ":-1", 1),
		strings.Replace(good, ":5", ":1.5", 1),
		strings.Replace(good, ":5", ":9223372036854775808", 1),
		`{"operationType":"DEPOSIT","amount":5}`,
		`{"walletId":"` + id + `","amount":5}`,
		`{"walletId":"` + id + `","operationType":"DEPOSIT"}`,
	} {
		check("POST", "/api/v1/wallet", body)
	}
	for _, field := range []string{
		`"walletId":""`, `"valletId":null`, `"valletId":""`,
		`"walletId":"22222222-2222-4222-8222-222222222222"`,
		`"valletId":"22222222-2222-4222-8222-222222222222"`,
		`"amount":50`, `"operationType":"WITHDRAW"`, `"unknown":true`,
	} {
		check("POST", "/api/v1/wallet", "{"+field+","+good[1:])
	}
}

func TestAPIRoutes(t *testing.T) {
	deposit := `{"walletId":"` + id + `","operationType":"DEPOSIT","amount":7}`
	h := routes(nil)
	for _, tc := range []struct {
		method, path string
		status       int
		allow        string
	}{
		{"GET", "/api/v1/wallet", 405, "POST"},
		{"POST", "/api/v1/wallets/" + id, 405, "GET, HEAD"},
		{"POST", "/api/v1/wallet/extra", 404, ""},
		{"GET", "/api/v1/wallets/" + id + "/extra", 404, ""},
		{"GET", "/api/v1/wallets/" + id + "/", 404, ""},
		{"HEAD", "/api/v1/wallets/" + id + "/extra", 404, ""},
		{"POST", "/api/v1/wallets/" + id + "/extra", 404, ""},
		{"POST", "/api/v1%2Fwallet", 404, ""},
		{"POST", "/api%2fv1/wallet", 404, ""},
		{"GET", "/api/v1/wallets%2F" + id, 404, ""},
		{"GET", "/api/v1%2fwallets/" + id, 404, ""},
	} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(tc.method, tc.path, strings.NewReader(deposit)))
		if w.Code != tc.status || w.Header().Get("Allow") != tc.allow {
			t.Errorf("%s %s: got %d Allow=%q", tc.method, tc.path, w.Code, w.Header().Get("Allow"))
		}
	}
}
