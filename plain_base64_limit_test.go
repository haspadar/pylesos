package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestPlainBase64DefaultLimit(t *testing.T) {
	if got := (&PlainFetcher{}).base64Limit(); got != 104857600 {
		t.Fatalf("default = %d, want 104857600", got)
	}
}

func TestServeRejectsInvalidPlainBase64Limit(t *testing.T) {
	for _, value := range []string{"0", "-1", "abc", "9223372036854775807", "9223372036854775808"} {
		t.Run(value, func(t *testing.T) {
			if err := serveCommand([]string{"--plain-base64-limit", value}); err == nil {
				t.Fatal("invalid limit accepted")
			}
		})
	}
}

func TestPlainBase64AboveLegacyLimit(t *testing.T) {
	body := bytes.Repeat([]byte{0xff}, 7368333)
	donor := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(body)
	}))
	defer donor.Close()
	for _, chain := range []bool{false, true} {
		t.Run(fmt.Sprint(chain), func(t *testing.T) {
			request := fmt.Sprintf(`"request":{"url":%q}`, donor.URL)
			if chain {
				request = fmt.Sprintf(`"requests":[{"url":%q,"method":"HEAD"},{"url":%q}]`, donor.URL, donor.URL)
			}
			response := postOperation(t, &FetchHandler{Plain: &PlainFetcher{}}, `{"body_encoding":"base64",`+request+`}`)
			result := decodeResult(t, response)
			decoded, err := base64.StdEncoding.Strict().DecodeString(result.Body)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(decoded, body) {
				t.Fatalf("decoded length = %d", len(decoded))
			}
		})
	}
}

func TestPlainBase64BoundedTransportBody(t *testing.T) {
	const limit = 37
	for _, encoding := range []string{"chunked", "gzip"} {
		for _, size := range []int{limit, limit + 1} {
			t.Run(fmt.Sprintf("%s/%d", encoding, size), func(t *testing.T) {
				body := bytes.Repeat([]byte{0xff}, size)
				donor := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					if encoding == "gzip" {
						w.Header().Set("Content-Encoding", "gzip")
						writer := gzip.NewWriter(w)
						_, _ = writer.Write(body)
						_ = writer.Close()
						return
					}
					if err := http.NewResponseController(w).Flush(); err != nil {
						t.Error(err)
						return
					}
					_, _ = w.Write(body)
				}))
				defer donor.Close()
				response := postOperation(t, &FetchHandler{Plain: &PlainFetcher{Base64Limit: limit}}, `{"body_encoding":"base64","request":{"url":"`+donor.URL+`"}}`)
				if size > limit {
					var fields map[string]json.RawMessage
					if err := json.Unmarshal(response.Body.Bytes(), &fields); err != nil {
						t.Fatal(err)
					}
					if response.Code != http.StatusBadGateway || len(fields) != 1 || fields["error"] == nil || !strings.Contains(string(fields["error"]), "response exceeds 37 bytes") {
						t.Fatalf("unexpected failure HTTP %d: %s", response.Code, response.Body)
					}
					return
				}
				result := decodeResult(t, response)
				decoded, err := base64.StdEncoding.Strict().DecodeString(result.Body)
				if err != nil {
					t.Fatal(err)
				}
				if !bytes.Equal(decoded, body) {
					t.Fatalf("decoded length = %d", len(decoded))
				}
			})
		}
	}
}

func TestPlainBase64CancellationWhileReading(t *testing.T) {
	started := make(chan struct{})
	donor := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("partial"))
		if err := http.NewResponseController(w).Flush(); err != nil {
			t.Error(err)
			return
		}
		close(started)
		<-r.Context().Done()
	}))
	defer donor.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	handler := &FetchHandler{Plain: &PlainFetcher{}}
	request := httptest.NewRequest(http.MethodPost, "/fetch", strings.NewReader(`{"body_encoding":"base64","request":{"url":"`+donor.URL+`"}}`)).WithContext(ctx)
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	done := make(chan struct{})
	go func() { defer close(done); handler.ServeHTTP(response, request) }()
	<-started
	cancel()
	<-done
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(response.Body.Bytes(), &fields); err != nil {
		t.Fatal(err)
	}
	if response.Code != http.StatusBadGateway || len(fields) != 1 || fields["error"] == nil {
		t.Fatalf("partial result: %s", response.Body)
	}
}

func TestPlainTextRetainsLegacyLimit(t *testing.T) {
	donor := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(bytes.Repeat([]byte("x"), maxOutput+1))
	}))
	defer donor.Close()
	response := postOperation(t, &FetchHandler{Plain: &PlainFetcher{Base64Limit: defaultPlainBase64Limit}}, `{"request":{"url":"`+donor.URL+`"}}`)
	if response.Code != http.StatusBadGateway || !strings.Contains(response.Body.String(), "response exceeds 4194304 bytes") {
		t.Fatalf("HTTP %d: %s", response.Code, response.Body)
	}
}

func TestServePlainBase64LimitLocal(t *testing.T) {
	donor := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(bytes.Repeat([]byte{0xff}, 38))
	}))
	defer donor.Close()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	command := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestHostConcurrencyServerProcess$")
	command.Env = append(os.Environ(), "SUCKER_TEST_SERVE=1", "SUCKER_TEST_ARGS=--addr "+address+" --plain-base64-limit 37")
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = command.Process.Kill(); _ = command.Wait() }()
	client := &http.Client{Timeout: 5 * time.Second}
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
	response, err := client.Post(api, "application/json", strings.NewReader(`{"body_encoding":"base64","request":{"url":"`+donor.URL+`"}}`))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	var fields map[string]json.RawMessage
	if err := json.NewDecoder(response.Body).Decode(&fields); err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusBadGateway || len(fields) != 1 || !strings.Contains(string(fields["error"]), "response exceeds 37 bytes") {
		t.Fatalf("override not applied: HTTP %d: %s", response.StatusCode, fields)
	}
}
