package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestPlainRetryOptionDelayed503(t *testing.T) {
	for _, setting := range []struct {
		name, option string
		attempts     int
	}{{"omitted", "", 2}, {"enabled", `,"retry":true`, 2}, {"disabled", `,"retry":false`, 1}} {
		for _, format := range []struct {
			name, option, body, encoding string
			named                        bool
		}{{"text", "", `{"message":"busy"}`, "", false}, {"base64", `,"body_encoding":"base64"`, "eyJtZXNzYWdlIjoiYnVzeSJ9", "base64", false}, {"named refusal fallback", `,"results":{"message":{"type":"json_value","pointer":"/message"}}`, `{"message":"busy"}`, "", true}} {
			t.Run(setting.name+"/"+format.name, func(t *testing.T) {
				var calls atomic.Int32
				upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					calls.Add(1)
					timer := time.NewTimer(20 * time.Millisecond)
					defer timer.Stop()
					<-timer.C
					w.Header().Set("X-Fixture", "busy")
					w.WriteHeader(http.StatusServiceUnavailable)
					_, _ = w.Write([]byte(`{"message":"busy"}`))
				}))
				defer upstream.Close()
				r := postOperation(t, &FetchHandler{Plain: retryFetcher{next: &PlainFetcher{}}}, fmt.Sprintf(`{"request":{"url":%q}%s%s}`, upstream.URL, setting.option, format.option))
				result := decodeResult(t, r)
				if int(calls.Load()) != setting.attempts || result.Status != 503 || result.Headers.Get("X-Fixture") != "busy" || result.Body != format.body || result.BodyEncoding != format.encoding {
					t.Fatalf("calls=%d result=%+v, want calls=%d upstream 503 with %s format", calls.Load(), result, setting.attempts, format.name)
				}
				if format.named && result.Results != nil {
					t.Fatalf("results=%s", r.Body.String())
				}
			})
		}
	}
}

func TestRetryOptionValidation(t *testing.T) {
	for _, value := range []string{`null`, `0`, `"false"`, `{}`, `[]`} {
		t.Run(value, func(t *testing.T) {
			r := postOperation(t, &FetchHandler{}, `{"retry":`+value+`,"request":{"url":"http://example.invalid"}}`)
			if r.Code != http.StatusBadRequest {
				t.Fatalf("status=%d body=%s", r.Code, r.Body.String())
			}
		})
	}
	for _, value := range []string{`false`, `true`} {
		t.Run("browser/"+value, func(t *testing.T) {
			r := postOperation(t, &FetchHandler{}, `{"mode":"browser","retry":`+value+`,"request":{"url":"http://example.invalid"}}`)
			if r.Code != http.StatusBadRequest {
				t.Fatalf("status=%d body=%s", r.Code, r.Body.String())
			}
		})
	}
}

func TestRetryOptionDoesNotReplayChain(t *testing.T) {
	for _, setting := range []string{"", `,"retry":false`, `,"retry":true`} {
		t.Run(setting, func(t *testing.T) {
			var calls atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { calls.Add(1); w.WriteHeader(503) }))
			defer upstream.Close()
			r := postOperation(t, &FetchHandler{Plain: retryFetcher{next: &PlainFetcher{}}}, fmt.Sprintf(`{"requests":[{"url":%q},{"url":%q}]%s}`, upstream.URL, upstream.URL, setting))
			result := decodeResult(t, r)
			if calls.Load() != 2 || result.Status != 503 {
				t.Fatalf("calls=%d status=%d", calls.Load(), result.Status)
			}
		})
	}
}

func TestRetryOptionJSONOmission(t *testing.T) {
	for _, input := range []string{`{}`, `{"retry":false}`, `{"retry":true}`} {
		t.Run(input, func(t *testing.T) {
			var o Operation
			if err := json.Unmarshal([]byte(input), &o); err != nil {
				t.Fatal(err)
			}
			encoded, err := json.Marshal(o)
			if err != nil {
				t.Fatal(err)
			}
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(encoded, &fields); err != nil {
				t.Fatal(err)
			}
			var original map[string]json.RawMessage
			if err := json.Unmarshal([]byte(input), &original); err != nil {
				t.Fatal(err)
			}
			if string(fields["retry"]) != string(original["retry"]) {
				t.Fatalf("encoded=%s", encoded)
			}
		})
	}
}
