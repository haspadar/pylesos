// Run from the repository root against a native local Hobot server.
package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"time"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run() error {
	api := flag.String("api", "http://127.0.0.1:3030/fetch", "local Hobot fetch endpoint")
	rateLimit := flag.Bool("rate-limit", false, "verify explicit 429 Retry-After waiting")
	flag.Parse()
	attempts, status := 3, 500
	minimumGaps := []int64{500, 1000}
	if *rateLimit {
		attempts, status = 2, 429
		minimumGaps = []int64{1000}
	}
	var mu sync.Mutex
	var arrivals []time.Time
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		arrivals = append(arrivals, time.Now())
		n := len(arrivals)
		mu.Unlock()
		if n < attempts {
			if *rateLimit {
				w.Header().Set("Retry-After", "1")
			}
			w.WriteHeader(status)
		}
		_, _ = fmt.Fprintf(w, "attempt-%d", n)
	}))
	defer upstream.Close()
	operation := map[string]any{
		"request":            map[string]string{"url": upstream.URL},
		"retry_policy":       map[string]any{"attempts": attempts, "backoff_ms": 500, "max_backoff_ms": 30000, "statuses": []int{status}},
		"overall_timeout_ms": 365000, "attempt_timeout_ms": 120000, "idle_timeout_ms": 30000,
	}
	data, err := json.Marshal(operation)
	if err != nil {
		return err
	}
	// One API call: Hobot owns all upstream attempts.
	client := &http.Client{Timeout: 370 * time.Second}
	response, err := client.Post(*api, "application/json", bytes.NewReader(data))
	if err != nil {
		return err
	}
	defer func() { _ = response.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	if err != nil {
		return err
	}
	var result struct {
		Status int    `json:"status"`
		Body   string `json:"body"`
	}
	if err := json.Unmarshal(body, &result); err != nil {
		return err
	}
	mu.Lock()
	defer mu.Unlock()
	if response.StatusCode != 200 || result.Status != 200 || result.Body != fmt.Sprintf("attempt-%d", attempts) || len(arrivals) != attempts {
		return fmt.Errorf("API=%d response=%s upstream calls=%d", response.StatusCode, body, len(arrivals))
	}
	gaps := make([]int64, len(minimumGaps))
	for i, minimum := range minimumGaps {
		gaps[i] = arrivals[i+1].Sub(arrivals[i]).Milliseconds()
		if gaps[i] < minimum {
			return fmt.Errorf("unexpected gaps: %v", gaps)
		}
	}
	return json.NewEncoder(os.Stdout).Encode(map[string]any{"api_status": response.StatusCode, "upstream_status": result.Status, "body": result.Body, "upstream_calls": len(arrivals), "gaps_ms": gaps})
}
