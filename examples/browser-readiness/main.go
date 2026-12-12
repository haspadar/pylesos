// Run against native local Hobot; the fixture never contacts external hosts.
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
	"strings"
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
	flag.Parse()
	var calls atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/hang":
			<-r.Context().Done()
		case "/warm":
			_, _ = io.WriteString(w, "warm")
		case "/card":
			calls.Add(1)
			w.Header().Set("Content-Type", "text/html")
			w.Header().Set("X-Fixture", "ready-dom")
			_, _ = io.WriteString(w, `<img src="/hang"><a id="phone"></a><script>addEventListener('DOMContentLoaded',()=>{document.querySelector('#phone').href='tel:123';document.querySelector('#phone').textContent='Ready'})</script>`)
		default:
			w.WriteHeader(404)
		}
	}))
	defer target.Close()
	client := &http.Client{Timeout: 35 * time.Second}
	if code, body, err := call(client, *api, map[string]any{"mode": "browser", "timeout_ms": 30000, "request": map[string]string{"url": target.URL + "/warm"}}); err != nil || code != 200 {
		return fmt.Errorf("разогрев: HTTP=%d %s: %v", code, body, err)
	}
	var output []map[string]any
	for _, wait := range []string{"load", "domcontentloaded"} {
		operation := map[string]any{"mode": "browser", "wait_until": wait, "request": map[string]string{"url": target.URL + "/card"}, "attempt_timeout_ms": 1500, "overall_timeout_ms": 10000, "retry_policy": map[string]any{"attempts": 3, "backoff_ms": 100, "errors": []string{"transport", "timeout"}}}
		start := time.Now()
		code, body, err := call(client, *api, operation)
		if err != nil {
			return err
		}
		if wait == "load" && code != 504 {
			return fmt.Errorf("load: HTTP=%d %s", code, body)
		}
		if wait == "domcontentloaded" {
			var result struct {
				Status  int
				Headers http.Header
				Body    string
			}
			if err := json.Unmarshal(body, &result); err != nil {
				return err
			}
			if code != 200 || result.Status != 200 || result.Headers.Get("X-Fixture") != "ready-dom" || !strings.Contains(result.Body, `href="tel:123"`) || !strings.Contains(result.Body, `>Ready</a>`) {
				return fmt.Errorf("domcontentloaded: HTTP=%d %s", code, body)
			}
		}
		output = append(output, map[string]any{"wait_until": wait, "api_status": code, "duration_ms": time.Since(start).Milliseconds(), "operation": operation})
	}
	if calls.Load() != 2 {
		return fmt.Errorf("запросов=%d, ожидалось 2: сценарий повторился", calls.Load())
	}
	return json.NewEncoder(os.Stdout).Encode(map[string]any{"проверки": output, "начальных_GET": calls.Load()})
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
	return response.StatusCode, body, err
}
