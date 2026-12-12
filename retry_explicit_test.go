package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestExplicitRetryValidation(t *testing.T) {
	for _, fields := range []string{
		`"errors":null`, `"errors":false`, `"errors":["other"]`, `"errors":["transport","transport"]`,
		`"read_only_post":null`, `"read_only_post":"true"`, `"read_only_post":true`,
	} {
		t.Run(fields, func(t *testing.T) {
			_, err := decodeOperation(strings.NewReader(`{"request":{"url":"http://fixture.invalid"},"retry_policy":{"attempts":2,"backoff_ms":1,` + fields + `}}`))
			if err == nil {
				t.Fatal("accepted invalid option")
			}
		})
	}
	for _, request := range []string{
		`"requests":[{"method":"POST","url":"http://fixture.invalid"},{"url":"http://fixture.invalid"}]`,
		`"request":{"method":"PUT","url":"http://fixture.invalid"}`,
		`"request":{"method":"POST","url":"http://fixture.invalid","cloudflare":true}`,
		`"request":{"method":"POST","url":"http://fixture.invalid"},"mode":"browser"`,
		`"request":{"method":"POST","url":"http://fixture.invalid"},"retry":false`,
	} {
		_, err := decodeOperation(strings.NewReader(`{` + request + `,"retry_policy":{"attempts":2,"backoff_ms":1,"read_only_post":true}}`))
		if err == nil {
			t.Fatalf("accepted %s", request)
		}
	}
	_, err := decodeOperation(strings.NewReader(`{"request":{"method":"POST","url":"http://fixture.invalid"},"retry_policy":{"attempts":2,"backoff_ms":1,"read_only_post":true,"redirect_hosts":["fixture.invalid"]}}`))
	if err == nil {
		t.Fatal("accepted POST redirect_hosts")
	}
}

func TestExplicitRetryErrorsRoundTrip(t *testing.T) {
	for _, fields := range []string{``, `,"errors":[]`, `,"errors":["transport"]`, `,"errors":["timeout"]`} {
		t.Run(fields, func(t *testing.T) {
			operation, err := decodeOperation(strings.NewReader(`{"request":{"url":"http://fixture.invalid"},"retry_policy":{"attempts":2,"backoff_ms":1` + fields + `}}`))
			if err != nil {
				t.Fatal(err)
			}
			data, err := json.Marshal(operation.RetryPolicy)
			if err != nil {
				t.Fatal(err)
			}
			var policy RetryPolicy
			if err := json.Unmarshal(data, &policy); err != nil {
				t.Fatal(err)
			}
			if (policy.Errors == nil) != (operation.RetryPolicy.Errors == nil) || len(policy.Errors) != len(operation.RetryPolicy.Errors) {
				t.Fatalf("lost error selection: %s", data)
			}
		})
	}
}

func TestExplicitPostRetryPreservesRequest(t *testing.T) {
	for _, failure := range []string{"status", "transport", "timeout", "idle", "partial", "omitted", "empty", "forbidden", "challenge"} {
		t.Run(failure, func(t *testing.T) {
			var calls atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				n := calls.Add(1)
				body, err := io.ReadAll(r.Body)
				if err != nil {
					t.Error(err)
				}
				if r.Method != "POST" || string(body) != `{"query":"pear"}` || r.Header.Get("X-Request") != "unchanged" || r.Header.Get("Content-Type") != "application/json" || r.Header.Get("Idempotency-Key") != "same" {
					t.Errorf("request changed: %s %s %v", r.Method, body, r.Header)
				}
				if n == 1 {
					switch failure {
					case "transport", "omitted", "empty":
						conn, _, e := http.NewResponseController(w).Hijack()
						if e != nil {
							t.Error(e)
							return
						}
						_ = conn.Close()
						return
					case "timeout", "idle":
						<-r.Context().Done()
						return
					case "partial":
						w.Header().Set("Content-Length", "100")
						_, _ = io.WriteString(w, "partial")
						return
					case "forbidden":
						w.WriteHeader(403)
						return
					case "challenge":
						w.Header()["Cf-Mitigated"] = []string{""}
						w.WriteHeader(503)
						return
					default:
						w.WriteHeader(503)
						return
					}
				}
				_, _ = io.WriteString(w, "recovered")
			}))
			defer upstream.Close()
			fields := `,"retry_policy":{"attempts":2,"backoff_ms":1,"read_only_post":true,"errors":["transport","timeout"]}`
			if failure == "omitted" {
				fields = `,"retry_policy":{"attempts":2,"backoff_ms":1,"read_only_post":true}`
			}
			if failure == "empty" {
				fields = `,"retry_policy":{"attempts":2,"backoff_ms":1,"read_only_post":true,"errors":[]}`
			}
			idle := 0
			if failure == "idle" {
				idle = 100
			}
			response := postOperation(t, &FetchHandler{Plain: retryFetcher{next: &PlainFetcher{}}}, fmt.Sprintf(`{"request":{"url":%q,"method":"POST","body":{"query":"pear"},"headers":{"X-Request":"unchanged","Idempotency-Key":"same"}},"overall_timeout_ms":3000,"attempt_timeout_ms":200,"idle_timeout_ms":%d%s}`, upstream.URL, idle, fields))
			want := int32(2)
			switch failure {
			case "omitted", "empty", "forbidden", "challenge":
				want = 1
			}
			if calls.Load() != want {
				t.Fatalf("calls=%d want=%d API=%d %s", calls.Load(), want, response.Code, response.Body)
			}
			if want == 2 && (response.Code != 200 || decodeResult(t, response).Body != "recovered") {
				t.Fatalf("API=%d %s", response.Code, response.Body)
			}
		})
	}
}

func TestExplicitPostNeverCrossesOrigin(t *testing.T) {
	for _, status := range []int{301, 302, 303, 307, 308} {
		for _, body := range []string{``, `,"body":"payload"`} {
			t.Run(fmt.Sprintf("%d%s", status, body), func(t *testing.T) {
				var starts, foreign atomic.Int32
				target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { foreign.Add(1); w.WriteHeader(503) }))
				defer target.Close()
				source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { starts.Add(1); http.Redirect(w, r, target.URL, status) }))
				defer source.Close()
				response := postOperation(t, &FetchHandler{Plain: retryFetcher{next: &PlainFetcher{}}}, fmt.Sprintf(`{"request":{"method":"POST","url":%q%s},"retry_policy":{"attempts":3,"backoff_ms":1,"read_only_post":true,"errors":["transport","timeout"]}}`, source.URL, body))
				result := decodeResult(t, response)
				if starts.Load() != 1 || foreign.Load() != 0 || result.Status != status {
					t.Fatalf("starts=%d foreign=%d result=%+v", starts.Load(), foreign.Load(), result)
				}
			})
		}
	}
}

func TestExplicitErrorsPlainCompatibility(t *testing.T) {
	for _, method := range []string{"GET", "HEAD"} {
		for _, fields := range []string{"", `,"errors":[]`, `,"errors":["timeout"]`, `,"errors":["transport"]`} {
			t.Run(method+fields, func(t *testing.T) {
				var calls atomic.Int32
				upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					calls.Add(1)
					conn, _, err := http.NewResponseController(w).Hijack()
					if err != nil {
						t.Error(err)
						return
					}
					_ = conn.Close()
				}))
				defer upstream.Close()
				response := postOperation(t, &FetchHandler{Plain: retryFetcher{next: &PlainFetcher{}}}, fmt.Sprintf(`{"request":{"method":%q,"url":%q},"retry_policy":{"attempts":2,"backoff_ms":1%s}}`, method, upstream.URL, fields))
				want := int32(1)
				if fields == "" || strings.Contains(fields, "transport") {
					want = 2
				}
				if calls.Load() != want || response.Code != 502 {
					t.Fatalf("calls=%d want=%d API=%d", calls.Load(), want, response.Code)
				}
			})
		}
	}
}

func TestExplicitPostWithoutPolicyNeverReplays(t *testing.T) {
	for _, body := range []string{``, `,"body":"original bytes"`} {
		t.Run(body, func(t *testing.T) {
			var calls atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { calls.Add(1); w.WriteHeader(503) }))
			defer upstream.Close()
			response := postOperation(t, &FetchHandler{Plain: retryFetcher{next: &PlainFetcher{}}}, fmt.Sprintf(`{"request":{"method":"POST","url":%q%s}}`, upstream.URL, body))
			if result := decodeResult(t, response); calls.Load() != 1 || result.Status != 503 {
				t.Fatalf("calls=%d result=%+v", calls.Load(), result)
			}
		})
	}
}

func TestExplicitPostSameOriginRedirectPreservesBody(t *testing.T) {
	for _, status := range []int{307, 308} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			var starts, finals atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/start" {
					starts.Add(1)
					http.Redirect(w, r, "/final", status)
					return
				}
				body, err := io.ReadAll(r.Body)
				if err != nil {
					t.Error(err)
				}
				if r.Method != "POST" || string(body) != "original bytes" || r.Header.Get("X-Request") != "unchanged" {
					t.Errorf("request changed %s %s %v", r.Method, body, r.Header)
				}
				if finals.Add(1) == 1 {
					w.WriteHeader(503)
					return
				}
				_, _ = io.WriteString(w, "recovered")
			}))
			defer upstream.Close()
			response := postOperation(t, &FetchHandler{Plain: retryFetcher{next: &PlainFetcher{}}}, fmt.Sprintf(`{"request":{"method":"POST","url":%q,"body":"original bytes","headers":{"X-Request":"unchanged"}},"retry_policy":{"attempts":2,"backoff_ms":1,"read_only_post":true}}`, upstream.URL+"/start"))
			if result := decodeResult(t, response); starts.Load() != 2 || finals.Load() != 2 || result.Body != "recovered" {
				t.Fatalf("starts=%d finals=%d result=%+v", starts.Load(), finals.Load(), result)
			}
		})
	}
}

func TestExplicitPostDoesNotGainHiddenIdempotencyRetries(t *testing.T) {
	for _, body := range []string{``, `,"body":"original bytes"`} {
		t.Run(body, func(t *testing.T) {
			var calls atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				calls.Add(1)
				conn, _, err := http.NewResponseController(w).Hijack()
				if err != nil {
					t.Error(err)
					return
				}
				_ = conn.Close()
			}))
			defer upstream.Close()
			response := postOperation(t, &FetchHandler{Plain: retryFetcher{next: &PlainFetcher{}}}, fmt.Sprintf(`{"request":{"method":"POST","url":%q,"headers":{"Idempotency-Key":"unchanged"}%s},"retry_policy":{"attempts":2,"backoff_ms":1,"read_only_post":true,"errors":[]}}`, upstream.URL, body))
			if calls.Load() != 1 || response.Code != 502 {
				t.Fatalf("calls=%d API=%d %s", calls.Load(), response.Code, response.Body)
			}
		})
	}
}
