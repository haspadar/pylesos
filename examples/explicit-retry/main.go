// Run against a native local Hobot server; all upstream URLs are loopback.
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
	"sync/atomic"
	"time"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run() error {
	api := flag.String("api", "http://127.0.0.1:3030/fetch", "native local Hobot endpoint")
	browser := flag.Bool("browser", false, "verify initial browser timeout recovery instead of read-only POST")
	flag.Parse()
	var calls, actions, active, overlaps atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/warm":
			_, _ = io.WriteString(w, "warm")
		case "/action":
			actions.Add(1)
			w.WriteHeader(503)
			_, _ = io.WriteString(w, "action once")
		case "/read":
			n := calls.Add(1)
			if active.Add(1) > 1 {
				overlaps.Add(1)
			}
			defer active.Add(-1)
			if *browser {
				if n == 1 {
					<-r.Context().Done()
					return
				}
				w.Header().Set("Content-Type", "text/html")
				_, _ = io.WriteString(w, `<h1>Recovered</h1><button id="go">Go</button><script>document.querySelector('#go').onclick=()=>fetch('/action',{method:'POST'})</script>`)
				return
			}
			body, err := io.ReadAll(r.Body)
			if err != nil || r.Method != "POST" || string(body) != `{"query":"pear"}` || r.Header.Get("X-Request") != "unchanged" || r.Header.Get("Content-Type") != "application/json" {
				w.WriteHeader(400)
				return
			}
			if n == 1 {
				// The read completed, but its response is lost. No state was changed.
				conn, _, err := http.NewResponseController(w).Hijack()
				if err == nil {
					_ = conn.Close()
				}
				return
			}
			_, _ = io.WriteString(w, "read recovered")
		default:
			w.WriteHeader(404)
		}
	}))
	defer upstream.Close()
	operation := map[string]any{
		"request":            map[string]any{"method": "POST", "url": upstream.URL + "/read", "body": map[string]string{"query": "pear"}, "headers": map[string]string{"X-Request": "unchanged"}},
		"retry_policy":       map[string]any{"attempts": 2, "backoff_ms": 100, "statuses": []int{}, "read_only_post": true, "errors": []string{"transport"}},
		"overall_timeout_ms": 5000, "attempt_timeout_ms": 500,
	}
	client := &http.Client{Timeout: 35 * time.Second}
	if *browser {
		// Startup is outside the short per-navigation budget of the actual example.
		if _, _, err := call(client, *api, map[string]any{"mode": "browser", "timeout_ms": 30000, "request": map[string]string{"url": upstream.URL + "/warm"}}); err != nil {
			return err
		}
		operation["mode"] = "browser"
		operation["request"] = map[string]string{"url": upstream.URL + "/read"}
		operation["retry_policy"] = map[string]any{"attempts": 2, "backoff_ms": 100, "statuses": []int{}, "errors": []string{"timeout"}}
		operation["steps"] = []map[string]any{{"action": "click", "selector": "#go", "wait_for_response": map[string]string{"method": "POST", "url": upstream.URL + "/action", "save_as": "action"}}}
		operation["result"] = map[string]string{"type": "response_body", "from": "action"}
	}
	// Exactly one API call owns the failed initial attempt and its recovery.
	code, body, err := call(client, *api, operation)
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
	wantStatus, wantBody, wantActions := 200, "read recovered", int32(0)
	if *browser {
		wantStatus, wantBody, wantActions = 503, "action once", 1
	}
	if code != 200 || result.Status != wantStatus || result.Body != wantBody || calls.Load() != 2 || actions.Load() != wantActions || overlaps.Load() != 0 {
		return fmt.Errorf("API=%d response=%s attempts=%d actions=%d overlap=%d", code, body, calls.Load(), actions.Load(), overlaps.Load())
	}
	return json.NewEncoder(os.Stdout).Encode(map[string]any{"api_status": code, "upstream_status": result.Status, "body": result.Body, "initial_attempts": calls.Load(), "actions": actions.Load(), "overlapping_attempts": overlaps.Load(), "operation": operation})
}

func call(client *http.Client, api string, operation map[string]any) (int, []byte, error) {
	data, err := json.Marshal(operation)
	if err != nil {
		return 0, nil, err
	}
	response, err := client.Post(api, "application/json", bytes.NewReader(data))
	if err != nil {
		return 0, nil, err
	}
	defer func() { _ = response.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	if err == nil && response.StatusCode != 200 {
		err = fmt.Errorf("API=%d %s", response.StatusCode, body)
	}
	return response.StatusCode, body, err
}
