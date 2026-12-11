package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestFlareSolverrReturnsPass(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1" || r.Method != http.MethodPost {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		var req solverRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("decode request: %v", err)
		}
		if req.Cmd != "request.get" || req.URL != "https://donor.test/" || req.MaxTimeout != 60000 {
			t.Errorf("unexpected request: %+v", req)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"status":"ok","solution":{"cookies":[{"name":"cf_clearance","value":"abc"},{"name":"other","value":"x"}],"userAgent":"ua-1"}}`)
	}))
	defer server.Close()

	solver := newFlareSolverr(server.URL, 60*time.Second)
	pass, err := solver.Solve(context.Background(), "https://donor.test/")
	if err != nil {
		t.Fatal(err)
	}
	if pass.Cookie != "cf_clearance=abc; other=x" || pass.UserAgent != "ua-1" {
		t.Fatalf("unexpected pass: %+v", pass)
	}
}

func TestFlareSolverrReportsSolverError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"status":"error","message":"challenge failed"}`)
	}))
	defer server.Close()

	solver := newFlareSolverr(server.URL, 60*time.Second)
	if _, err := solver.Solve(context.Background(), "https://donor.test/"); err == nil {
		t.Fatal("expected solver error")
	}
}
