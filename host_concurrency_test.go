package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// A subprocess runs the real serve CLI without delivering signals to the test runner.
func TestHostConcurrencyServerProcess(t *testing.T) {
	if os.Getenv("SUCKER_TEST_SERVE") != "1" {
		return
	}
	if err := serveCommand(strings.Split(os.Getenv("SUCKER_TEST_ARGS"), " ")); err != nil {
		t.Fatal(err)
	}
}

func TestServeRejectsInvalidHostConcurrency(t *testing.T) {
	for _, value := range []string{"0", "-1", "1.5", "many", "9999999999999999999999999999999999"} {
		t.Run(value, func(t *testing.T) {
			if err := serveCommand([]string{"--host-concurrency", value}); err == nil {
				t.Fatal("invalid limit accepted")
			}
		})
	}
}

func TestServeHostConcurrencyLocal(t *testing.T) {
	for _, test := range []struct {
		name, flag string
		limit      int
	}{{"default", "", 20}, {"explicit", " --host-concurrency 3", 3}} {
		t.Run(test.name, func(t *testing.T) { checkServeHostConcurrency(t, test.flag, test.limit) })
	}
}

func checkServeHostConcurrency(t *testing.T, flag string, limit int) {
	t.Helper()
	release := make(chan struct{})
	starts := make(chan time.Time, limit+1)
	donor := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/held" {
			starts <- time.Now()
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
		}
		_, _ = io.WriteString(w, "file")
	}))
	defer donor.Close()
	defer close(release)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	command := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestHostConcurrencyServerProcess$")
	command.Env = append(os.Environ(), "SUCKER_TEST_SERVE=1", "SUCKER_TEST_ARGS=--addr "+address+flag)
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = command.Process.Kill(); _ = command.Wait() }()
	client := &http.Client{Timeout: 15 * time.Second}
	api := "http://" + address + "/fetch"
	deadline := time.Now().Add(10 * time.Second)
	for {
		response, err := client.Get(api)
		if err == nil {
			_ = response.Body.Close()
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("serve did not start: %v", err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	results := make(chan error, limit)
	var previous time.Time
	for i := 0; i < limit; i++ {
		go func() { results <- fetchFixture(client, api, donor.URL+"/held", http.StatusOK) }()
		select {
		case start := <-starts:
			if !previous.IsZero() && start.Sub(previous) < 225*time.Millisecond {
				t.Fatalf("starts only %s apart", start.Sub(previous))
			}
			previous = start
		case <-time.After(10 * time.Second):
			t.Fatalf("operation %d of %d did not reach donor", i+1, limit)
		}
	}
	if err := fetchFixture(client, api, donor.URL+"/overflow", http.StatusServiceUnavailable); err != nil {
		t.Fatal(err)
	}
	other := strings.Replace(donor.URL, "127.0.0.1", "localhost", 1)
	if err := fetchFixture(client, api, other+"/independent", http.StatusOK); err != nil {
		t.Fatal(err)
	}
	// Release blocked downloads and confirm each admitted call completed successfully.
	for range limit {
		release <- struct{}{}
	}
	for range limit {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
	t.Logf("accepted=%d overflow=503 independent-host=200 pacing>=225ms (configured 250ms)", limit)
}

func fetchFixture(client *http.Client, api, target string, want int) error {
	response, err := client.Post(api, "application/json", strings.NewReader(`{"timeout_ms":15000,"request":{"url":"`+target+`"}}`))
	if err != nil {
		return err
	}
	defer func() { _ = response.Body.Close() }()
	var body struct {
		Status int    `json:"status"`
		Body   string `json:"body"`
		Error  string `json:"error"`
	}
	if err := json.NewDecoder(response.Body).Decode(&body); err != nil {
		return err
	}
	if response.StatusCode != want {
		return fmt.Errorf("API status=%d want=%d error=%s", response.StatusCode, want, body.Error)
	}
	if want == http.StatusServiceUnavailable && body.Error != errHostBusy.Error() {
		return fmt.Errorf("unexpected overflow error: %q", body.Error)
	}
	if want == http.StatusOK && (body.Status != http.StatusOK || body.Body != "file") {
		return fmt.Errorf("download status=%d body=%q", body.Status, body.Body)
	}
	return nil
}
