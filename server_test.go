package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func postOperation(t *testing.T, handler http.Handler, operation string) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(http.MethodPost, "/fetch", bytes.NewBufferString(operation))
	request.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	return recorder
}

func decodeResult(t *testing.T, response *httptest.ResponseRecorder) Result {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("HTTP %d: %s", response.Code, response.Body)
	}
	var result Result
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	return result
}

func TestPlainChainSharesCookiesWithinOneOperation(t *testing.T) {
	donor := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/catalog" && r.Method == http.MethodGet:
			http.SetCookie(w, &http.Cookie{Name: "catalog", Value: "ready", Path: "/"})
			w.WriteHeader(http.StatusNoContent)
		case r.URL.Path == "/items" && r.Method == http.MethodPost:
			cookie, err := r.Cookie("catalog")
			if err != nil || cookie.Value != "ready" {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			if r.Header.Get("Content-Type") != "application/json" {
				w.WriteHeader(http.StatusUnsupportedMediaType)
				return
			}
			w.WriteHeader(http.StatusCreated)
			_, _ = io.Copy(w, r.Body)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer donor.Close()
	handler := &FetchHandler{Plain: &PlainFetcher{}}
	first := `{"url":"` + donor.URL + `/catalog"}`
	post := `{"method":"POST","url":"` + donor.URL + `/items","body":{"page":2}}`

	chain := decodeResult(t, postOperation(t, handler, `{"requests":[`+first+`,`+post+`]}`))
	if chain.Status != http.StatusCreated || chain.Body != `{"page":2}` {
		t.Fatalf("unexpected chain result: %+v", chain)
	}
	separate := decodeResult(t, postOperation(t, handler, `{"request":`+post+`}`))
	if separate.Status != http.StatusForbidden {
		t.Fatalf("a separate operation received donor status %d, want 403", separate.Status)
	}
}

func TestPlainPreservesChallengeResponse(t *testing.T) {
	donor := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Cf-Mitigated", "challenge")
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, "check access")
	}))
	defer donor.Close()
	handler := &FetchHandler{Plain: &PlainFetcher{}}
	result := decodeResult(t, postOperation(t, handler, `{"request":{"url":"`+donor.URL+`"}}`))
	if result.Status != http.StatusForbidden || result.Headers.Get("Cf-Mitigated") != "challenge" || result.Body != "check access" {
		t.Fatalf("unexpected challenge response: %+v", result)
	}
}

func TestPlainRedirectDoesNotForwardHeadersToAnotherOrigin(t *testing.T) {
	destination := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" || r.Header.Get("X-Api-Key") != "" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_, _ = io.WriteString(w, "redirect destination")
	}))
	defer destination.Close()
	donor := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, destination.URL, http.StatusFound)
	}))
	defer donor.Close()

	handler := &FetchHandler{Plain: &PlainFetcher{}}
	result := decodeResult(t, postOperation(t, handler, `{"request":{"url":"`+donor.URL+
		`","headers":{"Authorization":"Bearer fixture","X-Api-Key":"fixture"}}}`))
	if result.Status != http.StatusOK || result.Body != "redirect destination" {
		t.Fatalf("unexpected redirect response: %+v", result)
	}
}

func TestFetchRejectsInvalidOperations(t *testing.T) {
	cases := map[string]string{
		"missing request":    `{}`,
		"unsupported URL":    `{"request":{"url":"file:///tmp/index.html"}}`,
		"unknown mode":       `{"mode":"unknown","request":{"url":"http://127.0.0.1/"}}`,
		"unknown field":      `{"debug":true,"request":{"url":"http://127.0.0.1/"}}`,
		"missing response":   `{"mode":"browser","request":{"url":"http://127.0.0.1/"},"result":{"type":"response_body","from":"absent"}}`,
		"mixed results":      `{"mode":"browser","request":{"url":"http://127.0.0.1/"},"result":{},"results":{"page":{"type":"html"}}}`,
		"empty results":      `{"mode":"browser","request":{"url":"http://127.0.0.1/"},"results":{}}`,
		"null results":       `{"mode":"browser","request":{"url":"http://127.0.0.1/"},"results":null}`,
		"unknown result key": `{"mode":"browser","request":{"url":"http://127.0.0.1/"},"results":{"page":{"type":"html","unexpected":true}}}`,
		"plain named result": `{"request":{"url":"http://127.0.0.1/"},"results":{"page":{"type":"html"}}}`,
		"extra document":     `{"request":{"url":"http://127.0.0.1/"}}{}`,
	}
	for name, payload := range cases {
		t.Run(name, func(t *testing.T) {
			response := postOperation(t, &FetchHandler{}, payload)
			if response.Code != http.StatusBadRequest {
				t.Fatalf("HTTP %d, want 400: %s", response.Code, response.Body)
			}
		})
	}
}

type failedFetcher struct {
	err error
}

func (f failedFetcher) Fetch(context.Context, Operation) (Result, error) {
	return Result{}, f.err
}

func TestFetchReportsServiceFailureStatus(t *testing.T) {
	cases := []struct {
		name   string
		err    error
		status int
	}{
		{"fetch failure", errors.New("connection refused"), http.StatusBadGateway},
		{"deadline exceeded", fmt.Errorf("fetch: %w", context.DeadlineExceeded), http.StatusGatewayTimeout},
		{"browser busy", fmt.Errorf("fetch: %w", errBrowserBusy), http.StatusServiceUnavailable},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fetcher := failedFetcher{err: tc.err}
			handler := &FetchHandler{Plain: fetcher, Browser: fetcher}
			response := postOperation(t, handler, `{"mode":"browser","request":{"url":"https://example.com/"}}`)
			if response.Code != tc.status {
				t.Fatalf("HTTP %d, want %d: %s", response.Code, tc.status, response.Body)
			}
		})
	}
}
