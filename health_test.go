package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestHealthcheck(t *testing.T) {
	for _, tc := range []struct {
		status int
		body   string
		ready  bool
	}{
		{404, `{"error":"wallet not found"}`, true},
		{200, `{"walletId":"00000000-0000-0000-0000-000000000000","balance":0}`, true},
		{404, "404 page not found", false},
		{503, `{"error":"database unavailable"}`, false},
	} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != "GET" || r.URL.Path != "/api/v1/wallets/00000000-0000-0000-0000-000000000000" {
				t.Errorf("unexpected probe %s %s", r.Method, r.URL.Path)
			}
			w.WriteHeader(tc.status)
			w.Write([]byte(tc.body))
		}))
		err := healthcheck(server.URL)
		server.Close()
		if (err == nil) != tc.ready {
			t.Errorf("HTTP %d %s: ready=%t, err=%v", tc.status, tc.body, tc.ready, err)
		}
	}
}
