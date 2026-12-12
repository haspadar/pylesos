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
	flag.Parse()
	var mu sync.Mutex
	var arrivals []time.Time
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		arrivals = append(arrivals, time.Now())
		n := len(arrivals)
		mu.Unlock()
		if n < 3 {
			w.WriteHeader(500)
		}
		_, _ = fmt.Fprintf(w, "attempt-%d", n)
	}))
	defer upstream.Close()
	operation := map[string]any{
		"request":            map[string]string{"url": upstream.URL},
		"retry_policy":       map[string]any{"attempts": 3, "backoff_ms": 500, "max_backoff_ms": 30000, "statuses": []int{500}},
		"overall_timeout_ms": 365000, "attempt_timeout_ms": 120000, "idle_timeout_ms": 30000,
	}
	data, err := json.Marshal(operation)
	if err != nil {
		return err
	}
	// One API call: Hobot owns all three upstream attempts.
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
	if response.StatusCode != 200 || result.Status != 200 || result.Body != "attempt-3" || len(arrivals) != 3 {
		return fmt.Errorf("API=%d response=%s upstream calls=%d", response.StatusCode, body, len(arrivals))
	}
	gaps := []int64{arrivals[1].Sub(arrivals[0]).Milliseconds(), arrivals[2].Sub(arrivals[1]).Milliseconds()}
	if gaps[0] < 500 || gaps[1] < 1000 {
		return fmt.Errorf("unexpected gaps: %v", gaps)
	}
	return json.NewEncoder(os.Stdout).Encode(map[string]any{"api_status": response.StatusCode, "upstream_status": result.Status, "body": result.Body, "upstream_calls": len(arrivals), "gaps_ms": gaps})
}
