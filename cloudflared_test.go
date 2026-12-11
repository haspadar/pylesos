package main

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
)

type passTestTransport struct {
	send func(*http.Request) (*http.Response, error)
}

func (t passTestTransport) RoundTrip(r *http.Request) (*http.Response, error) { return t.send(r) }

func passResponse(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}
}

func TestCloudflaredLaysPassOnEachProtectedRequest(t *testing.T) {
	solver := &countingSolver{pass: Pass{Cookie: "cf_clearance=abc", UserAgent: "ua"}}
	headers := map[string]string{"cookie": "caller=1", "user-agent": "caller", "Accept": "text/html"}
	calls := 0
	transport := passTestTransport{send: func(r *http.Request) (*http.Response, error) {
		calls++
		if r.URL.Path == "/protected" {
			if r.Header.Get("Cookie") != solver.pass.Cookie || r.UserAgent() != "ua" || r.Header.Get("Accept") != "text/html" {
				t.Errorf("unexpected headers: %v", r.Header)
			}
		} else if r.Header.Get("Cookie") != "session=one" {
			t.Errorf("operation cookie jar lost: %v", r.Header)
		}
		response := passResponse(200, "ok")
		if r.URL.Path == "/protected" {
			response.Header.Set("Set-Cookie", "session=one; Path=/")
		}
		return response, nil
	}}
	chain := &cloudflaredFetcher{solver: newCachedPass(solver), next: &PlainFetcher{Transport: transport}}
	_, err := chain.Fetch(context.Background(), Operation{Requests: []Request{
		{URL: "https://donor.test/protected", Method: "GET", Cloudflare: true, Headers: headers},
		{URL: "https://donor.test/next", Method: "GET"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if calls != 2 || solver.calls != 1 || headers["cookie"] != "caller=1" {
		t.Fatalf("calls=%d solves=%d headers=%v", calls, solver.calls, headers)
	}
}

func TestCloudflaredEvictionFollowsIndividualRequest(t *testing.T) {
	for _, tc := range []struct {
		name              string
		firstStatus       int
		firstErr, lastErr error
		lastStatus        int
		mitigated         bool
		want              int
	}{
		{name: "intermediate challenge", firstStatus: 403, lastStatus: 200, want: 2},
		{name: "mitigated success", firstStatus: 200, lastStatus: 200, mitigated: true, want: 2},
		{name: "protected network failure", firstErr: errors.New("connection reset"), want: 2},
		{name: "protected cancellation", firstErr: context.Canceled, want: 1},
		{name: "protected deadline", firstErr: context.DeadlineExceeded, want: 1},
		{name: "unprotected forbidden", firstStatus: 200, lastStatus: 403, want: 1},
		{name: "unprotected network failure", firstStatus: 200, lastErr: errors.New("connection reset"), want: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			solver := &countingSolver{pass: Pass{Cookie: "cf_clearance=abc", UserAgent: "ua"}}
			transport := passTestTransport{send: func(r *http.Request) (*http.Response, error) {
				if r.URL.Host == "protected.test" {
					if tc.firstErr != nil {
						return nil, tc.firstErr
					}
					response := passResponse(tc.firstStatus, "ok")
					if tc.mitigated {
						response.Header.Set("Cf-Mitigated", "challenge")
					}
					return response, nil
				}
				if tc.lastErr != nil {
					return nil, tc.lastErr
				}
				return passResponse(tc.lastStatus, "ok"), nil
			}}
			chain := &cloudflaredFetcher{solver: newCachedPass(solver), next: &PlainFetcher{Transport: transport}}
			op := Operation{Requests: []Request{{URL: "https://protected.test/", Method: "GET", Cloudflare: true}, {URL: "https://other.test/", Method: "GET"}}}
			for range 2 {
				_, err := chain.Fetch(context.Background(), op)
				if (err != nil) != (tc.firstErr != nil || tc.lastErr != nil) {
					t.Fatalf("error=%v", err)
				}
			}
			if solver.calls != tc.want {
				t.Fatalf("solves=%d want=%d", solver.calls, tc.want)
			}
		})
	}
}

func TestCloudflaredKeepsPassOnResultProcessingFailure(t *testing.T) {
	pointer := "/value"
	for _, tc := range []struct {
		name, body, encoding string
		extract              bool
	}{
		{name: "invalid JSON", body: "not-json", extract: true},
		{name: "body limit", body: strings.Repeat("x", maxOutput+1)},
		{name: "invalid gzip", body: "not-gzip", encoding: "gzip", extract: true},
		{name: "unsupported encoding", body: "data", encoding: "br", extract: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			solver := &countingSolver{pass: Pass{Cookie: "cf_clearance=abc", UserAgent: "ua"}}
			transport := passTestTransport{send: func(*http.Request) (*http.Response, error) {
				response := passResponse(200, tc.body)
				response.Header.Set("Content-Encoding", tc.encoding)
				return response, nil
			}}
			chain := &cloudflaredFetcher{solver: newCachedPass(solver), next: &PlainFetcher{Transport: transport}}
			op := Operation{Requests: []Request{{URL: "https://donor.test/", Method: "GET", Cloudflare: true}}}
			if tc.extract {
				op.Results = map[string]ResultSelection{"value": {Type: "json_value", Pointer: &pointer}}
			}
			for range 2 {
				if _, err := chain.Fetch(context.Background(), op); err == nil {
					t.Fatal("expected processing failure")
				}
			}
			if solver.calls != 1 {
				t.Fatalf("solves=%d want=1", solver.calls)
			}
		})
	}
}

func TestCloudflaredRedirectFailureKeepsOriginalHostPass(t *testing.T) {
	solver := &countingSolver{pass: Pass{Cookie: "cf_clearance=abc", UserAgent: "ua"}}
	transport := passTestTransport{send: func(r *http.Request) (*http.Response, error) {
		if r.URL.Host == "donor.test" {
			response := passResponse(302, "")
			response.Header.Set("Location", "https://other.test/")
			return response, nil
		}
		if r.Header.Get("Cookie") != "" {
			t.Error("credentials crossed origin")
		}
		return passResponse(403, "denied"), nil
	}}
	chain := &cloudflaredFetcher{solver: newCachedPass(solver), next: &PlainFetcher{Transport: transport}}
	for range 2 {
		if _, err := chain.Fetch(context.Background(), Operation{Requests: []Request{{URL: "https://donor.test/", Method: "GET", Cloudflare: true}}}); err != nil {
			t.Fatal(err)
		}
	}
	if solver.calls != 1 {
		t.Fatalf("solves=%d want=1", solver.calls)
	}
}

func TestCloudflaredReplacesRejectedPassBeforeNextRequest(t *testing.T) {
	solver := &countingSolver{pass: Pass{Cookie: "cf_clearance=abc", UserAgent: "ua"}}
	transport := passTestTransport{send: func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/first" {
			return passResponse(403, "challenge"), nil
		}
		if solver.calls != 2 {
			t.Errorf("next request used rejected pass: solves=%d", solver.calls)
		}
		return passResponse(200, "ok"), nil
	}}
	chain := &cloudflaredFetcher{solver: newCachedPass(solver), next: &PlainFetcher{Transport: transport}}
	_, err := chain.Fetch(context.Background(), Operation{Requests: []Request{
		{URL: "https://donor.test/first", Method: "GET", Cloudflare: true},
		{URL: "https://donor.test/second", Method: "GET", Cloudflare: true},
	}})
	if err != nil {
		t.Fatal(err)
	}
}

type failedPassBody struct{}

func (failedPassBody) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }
func (failedPassBody) Close() error             { return nil }

func TestCloudflaredEvictsOnBodyNetworkFailure(t *testing.T) {
	solver := &countingSolver{pass: Pass{Cookie: "cf_clearance=abc", UserAgent: "ua"}}
	transport := passTestTransport{send: func(*http.Request) (*http.Response, error) {
		response := passResponse(200, "")
		response.Body = failedPassBody{}
		return response, nil
	}}
	chain := &cloudflaredFetcher{solver: newCachedPass(solver), next: &PlainFetcher{Transport: transport}}
	for range 2 {
		_, err := chain.Fetch(context.Background(), Operation{Requests: []Request{{URL: "https://donor.test/", Method: "GET", Cloudflare: true}}})
		if !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Fatalf("error=%v", err)
		}
	}
	if solver.calls != 2 {
		t.Fatalf("solves=%d want=2", solver.calls)
	}
}
