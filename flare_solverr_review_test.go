package main

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestFlareSolverrRejectsIncompletePass(t *testing.T) {
	for _, body := range []string{
		`{"status":"ok","solution":{"userAgent":"ua"}}`,
		`{"status":"ok","solution":{"cookies":[{"name":"cf_clearance","value":"abc"}]}}`,
		`{"status":"ok","solution":{"userAgent":"ua","cookies":[{"name":"other","value":"abc"}]}}`,
		`{"status":"ok","solution":{"userAgent":"ua","cookies":[{"name":"cf_clearance","value":""}]}}`,
		`{"status":"ok","solution":{"userAgent":"ua\r\nX: bad","cookies":[{"name":"cf_clearance","value":"abc"}]}}`,
	} {
		t.Run(body, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, body) }))
			defer server.Close()
			cache := newCachedPass(newFlareSolverr(server.URL, time.Second))
			for range 2 {
				if _, err := cache.Solve(context.Background(), "https://donor.test/"); err == nil {
					t.Fatal("incomplete pass accepted")
				}
			}
		})
	}
}

func TestRetryingSolverClassifiesFailures(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
		want   int
	}{
		{name: "bad request", status: 400, want: 1},
		{name: "not found", status: 404, want: 1},
		{name: "unauthorized", status: 401, want: 1},
		{name: "invalid JSON", status: 200, body: "bad-json", want: 1},
		{name: "invalid pass", status: 200, body: `{"status":"ok"}`, want: 1},
		{name: "rate limited", status: 429, want: 3},
		{name: "server error", status: 503, want: 3},
		{name: "challenge failure", status: 200, body: `{"status":"error","message":"challenge failed"}`, want: 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				calls.Add(1)
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer server.Close()
			solver := newRetryingSolver(newFlareSolverr(server.URL, time.Second), 3, 0)
			if _, err := solver.Solve(context.Background(), "https://donor.test/"); err == nil {
				t.Fatal("expected error")
			}
			if got := int(calls.Load()); got != tc.want {
				t.Fatalf("attempts=%d want=%d", got, tc.want)
			}
		})
	}
}

func TestFlareSolverrAttemptDeadlineAllowsRetry(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		if calls.Add(1) == 1 {
			<-r.Context().Done()
			return
		}
		_, _ = io.WriteString(w, `{"status":"ok","solution":{"cookies":[{"name":"cf_clearance","value":"abc"}],"userAgent":"ua"}}`)
	}))
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	solver := newRetryingSolver(newFlareSolverr(server.URL, 100*time.Millisecond), 2, 0)
	if _, err := solver.Solve(ctx, "https://donor.test/"); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 2 || ctx.Err() != nil {
		t.Fatalf("attempts=%d parent=%v", calls.Load(), ctx.Err())
	}
}

func TestFlareSolverrHonorsParentCancellation(t *testing.T) {
	started := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		close(started)
		<-r.Context().Done()
	}))
	defer server.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := newFlareSolverr(server.URL, time.Minute).Solve(ctx, "https://donor.test/")
		done <- err
	}()
	<-started
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("error=%v", err)
	}
}

func TestSolverRejectsSubMillisecondTimeout(t *testing.T) {
	if err := serveCommand([]string{"--flare-solverr-timeout=1ns"}); err == nil {
		t.Fatal("CLI accepted sub-millisecond timeout")
	}
	if _, err := newFlareSolverr("http://unused.test", time.Nanosecond).Solve(context.Background(), "https://donor.test/"); err == nil {
		t.Fatal("solver accepted sub-millisecond timeout")
	}
}

func TestRetryingSolverDoesNotStartWithCanceledContext(t *testing.T) {
	inner := &countingSolver{}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := newRetryingSolver(inner, 3, 0).Solve(ctx, "https://donor.test/")
	if !errors.Is(err, context.Canceled) || inner.calls != 0 {
		t.Fatalf("error=%v attempts=%d", err, inner.calls)
	}
}

func TestFlareSolverrBodyDeadlineAllowsRetry(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		if calls.Add(1) == 1 {
			w.WriteHeader(http.StatusOK)
			if err := http.NewResponseController(w).Flush(); err != nil {
				t.Error(err)
				return
			}
			<-r.Context().Done()
			return
		}
		_, _ = io.WriteString(w, `{"status":"ok","solution":{"cookies":[{"name":"cf_clearance","value":"abc"}],"userAgent":"ua"}}`)
	}))
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	solver := newRetryingSolver(newFlareSolverr(server.URL, 100*time.Millisecond), 2, 0)
	if _, err := solver.Solve(ctx, "https://donor.test/"); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 2 || ctx.Err() != nil {
		t.Fatalf("attempts=%d parent=%v", calls.Load(), ctx.Err())
	}
}

func TestRetryingSolverDistinguishesTruncatedJSONAndNetworkBody(t *testing.T) {
	for _, brokenNetwork := range []bool{false, true} {
		t.Run(map[bool]string{true: "network truncation", false: "invalid JSON"}[brokenNetwork], func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				calls.Add(1)
				if brokenNetwork {
					w.Header().Set("Content-Length", "100")
				}
				_, _ = io.WriteString(w, `{"status":`)
			}))
			defer server.Close()
			solver := newRetryingSolver(newFlareSolverr(server.URL, time.Second), 3, 0)
			if _, err := solver.Solve(context.Background(), "https://donor.test/"); err == nil {
				t.Fatal("expected failure")
			}
			want := int32(1)
			if brokenNetwork {
				want = 3
			}
			if calls.Load() != want {
				t.Fatalf("attempts=%d want=%d", calls.Load(), want)
			}
		})
	}
}
