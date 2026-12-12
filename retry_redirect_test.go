package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func redirectHandler(policy *hostPolicy, transport http.RoundTripper) *FetchHandler {
	return &FetchHandler{Plain: hostLimitedFetcher{next: retryFetcher{next: &PlainFetcher{Transport: transport}}, policy: policy}}
}

func TestRedirectRetryValidation(t *testing.T) {
	for _, list := range []string{`null`, `[]`, `"fixture.invalid"`, `[null]`, `[1]`, `["*.invalid"]`, `["https://fixture.invalid"]`, `["fixture.invalid:80"]`, `["fixture.invalid/path"]`, `["u@fixture.invalid"]`, `[" fixture.invalid"]`, `["fixture.invalid","FIXTURE.INVALID."]`, `["other.invalid"]`, `["bad..invalid"]`} {
		t.Run(list, func(t *testing.T) {
			_, err := decodeOperation(strings.NewReader(`{"request":{"url":"http://fixture.invalid"},"retry_policy":{"attempts":2,"backoff_ms":1,"redirect_hosts":` + list + `}}`))
			if err == nil {
				t.Fatal("accepted invalid redirect allowlist")
			}
		})
	}
	for _, request := range []string{`"mode":"browser","request":{"url":"http://fixture.invalid"}`, `"request":{"url":"http://fixture.invalid","method":"POST"}`, `"request":{"url":"http://fixture.invalid","body":"x"}`, `"request":{"url":"http://fixture.invalid","cloudflare":true}`, `"requests":[{"url":"http://fixture.invalid"},{"url":"http://fixture.invalid"}]`} {
		_, err := decodeOperation(strings.NewReader(`{` + request + `,"retry_policy":{"attempts":2,"backoff_ms":1,"redirect_hosts":["fixture.invalid"]}}`))
		if err == nil {
			t.Fatalf("accepted unsafe redirect retry: %s", request)
		}
	}
	for _, host := range []string{"fixture.invalid", "FIXTURE.INVALID.", "127.0.0.1", "::1"} {
		rawURL := "http://" + host
		if host == "::1" {
			rawURL = "http://[::1]"
		}
		_, err := decodeOperation(strings.NewReader(fmt.Sprintf(`{"request":{"url":%q},"retry_policy":{"attempts":2,"backoff_ms":1,"redirect_hosts":[%q]}}`, rawURL, host)))
		if err != nil {
			t.Fatal(err)
		}
	}
}

func TestRedirectRetryLocalRecovery(t *testing.T) {
	for _, test := range []struct {
		name, method, fields, after string
		status                      int
		want                        int32
	}{
		{"503", "GET", `"redirect_hosts":["127.0.0.1","localhost"]`, "", 503, 2},
		{"429", "GET", `"redirect_hosts":["127.0.0.1","localhost"]`, "0", 429, 2},
		{"HEAD", "HEAD", `"redirect_hosts":["127.0.0.1","localhost"]`, "", 503, 2},
		{"default foreign exclusion", "GET", "", "", 503, 1},
		{"foreign forbidden", "GET", `"redirect_hosts":["127.0.0.1","localhost"]`, "", 403, 1},
		{"5xx Retry-After", "GET", `"redirect_hosts":["127.0.0.1","localhost"]`, "1", 503, 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			var starts, finals atomic.Int32
			target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				finals.Add(1)
				if r.Method != test.method || r.URL.RawQuery != "kind=all" {
					t.Errorf("unexpected final request: %s %s", r.Method, r.URL)
				}
				if finals.Load() == 1 {
					if test.after != "" {
						w.Header().Set("Retry-After", test.after)
					}
					w.WriteHeader(test.status)
					_, _ = io.WriteString(w, "temporary")
					return
				}
				_, _ = io.WriteString(w, "recovered")
			}))
			defer target.Close()
			finalURL := strings.Replace(target.URL, "127.0.0.1", "localhost", 1) + "/final?kind=all"
			source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				starts.Add(1)
				if r.URL.RawQuery != "city=all&cursor=1" {
					t.Errorf("original query changed: %s", r.URL)
				}
				http.Redirect(w, r, finalURL, http.StatusFound)
			}))
			defer source.Close()
			extra := test.fields
			if extra != "" {
				extra = "," + extra
			}
			policy := &hostPolicy{hosts: make(map[string]*hostState), concurrency: 1}
			response := postOperation(t, redirectHandler(policy, nil), fmt.Sprintf(`{"request":{"url":%q,"method":%q},"retry_policy":{"attempts":2,"backoff_ms":1,"statuses":[429,503]%s}}`, source.URL+"/start?city=all&cursor=1", test.method, extra))
			result := decodeResult(t, response)
			wantStatus := test.status
			if test.want == 2 {
				wantStatus = 200
			}
			if result.Status != wantStatus || starts.Load() != test.want || finals.Load() != test.want {
				t.Fatalf("starts=%d finals=%d result=%+v", starts.Load(), finals.Load(), result)
			}
			assertNoHostLeases(t, policy)
		})
	}
}

func TestRedirectRetryStopsBeforeUntrustedHop(t *testing.T) {
	for _, test := range []struct {
		name, location, challenge string
		allowTarget               bool
		wantStatus                int
		wantFinal                 int32
	}{
		{name: "unlisted", wantStatus: 302},
		{name: "challenge redirect", challenge: "challenge", allowTarget: true, wantStatus: 302},
		{name: "empty challenge redirect", challenge: "empty", allowTarget: true, wantStatus: 302},
		{name: "invalid scheme", location: "ftp://localhost/file", allowTarget: true, wantStatus: 502},
		{name: "invalid port", location: "http://localhost:bad/file", allowTarget: true, wantStatus: 502},
		{name: "credentials URL", location: "http://name:secret@localhost/file", allowTarget: true, wantStatus: 502},
	} {
		t.Run(test.name, func(t *testing.T) {
			var finals atomic.Int32
			target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { finals.Add(1); w.WriteHeader(503) }))
			defer target.Close()
			location := strings.Replace(target.URL, "127.0.0.1", "localhost", 1)
			if test.location != "" {
				location = test.location
			}
			source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if test.challenge != "" {
					value := test.challenge
					if value == "empty" {
						value = ""
					}
					w.Header()["Cf-Mitigated"] = []string{value}
				}
				http.Redirect(w, r, location, http.StatusFound)
			}))
			defer source.Close()
			hosts := `["127.0.0.1"]`
			if test.allowTarget {
				hosts = `["127.0.0.1","localhost"]`
			}
			response := postOperation(t, redirectHandler(&hostPolicy{hosts: make(map[string]*hostState)}, nil), fmt.Sprintf(`{"request":{"url":%q},"retry_policy":{"attempts":3,"backoff_ms":1,"redirect_hosts":%s}}`, source.URL, hosts))
			status := response.Code
			if response.Code == 200 {
				status = decodeResult(t, response).Status
			}
			if status != test.wantStatus || finals.Load() != test.wantFinal {
				t.Fatalf("status=%d finals=%d body=%s", status, finals.Load(), response.Body)
			}
		})
	}
}

func assertNoHostLeases(t *testing.T, p *hostPolicy) {
	t.Helper()
	p.mu.Lock()
	defer p.mu.Unlock()
	for host, state := range p.hosts {
		if state.active != 0 {
			t.Errorf("host %s retained %d leases", host, state.active)
		}
		for route, breaker := range state.breakers {
			if breaker.active != 0 {
				t.Errorf("host %s route %s retained %d leases", host, route, breaker.active)
			}
		}
	}
}

func TestRedirectRetryCredentialsAndCookies(t *testing.T) {
	var mu sync.Mutex
	var arrivals []time.Time
	var sourceCalls, targetCalls int
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.URL.Hostname() == "a.fixture.invalid" {
			sourceCalls++
			if r.Header.Get("Authorization") != "Bearer source" || r.Header.Get("X-Api-Key") != "source" {
				t.Error("source lost caller headers")
			}
			http.SetCookie(w, &http.Cookie{Name: "source", Value: "private", Domain: "fixture.invalid", Path: "/"})
			http.Redirect(w, r, "http://b.fixture.invalid/final", http.StatusFound)
			return
		}
		targetCalls++
		arrivals = append(arrivals, time.Now())
		for _, name := range []string{"Authorization", "X-Api-Key", "X-Trace", "Origin", "Referer"} {
			if r.Header.Get(name) != "" {
				t.Errorf("cross-origin credential %s=%q", name, r.Header.Get(name))
			}
		}
		if strings.Contains(r.Header.Get("Cookie"), "source") || strings.Contains(r.Header.Get("Cookie"), "caller") {
			t.Errorf("cross-origin cookies=%s", r.Header.Get("Cookie"))
		}
		if targetCalls == 1 {
			http.SetCookie(w, &http.Cookie{Name: "target", Value: "sticky", Path: "/"})
			w.WriteHeader(503)
			return
		}
		cookie, err := r.Cookie("target")
		if err != nil || cookie.Value != "sticky" {
			t.Errorf("target cookies lost: %v %v", cookie, err)
		}
		_, _ = io.WriteString(w, "recovered")
	}))
	defer proxy.Close()
	endpoint, err := url.Parse(proxy.URL)
	if err != nil {
		t.Fatal(err)
	}
	transport := &http.Transport{Proxy: http.ProxyURL(endpoint)}
	defer transport.CloseIdleConnections()
	p := &hostPolicy{hosts: make(map[string]*hostState), concurrency: 1}
	result := decodeResult(t, postOperation(t, redirectHandler(p, transport), `{"request":{"url":"http://a.fixture.invalid/start","headers":{"Authorization":"Bearer source","X-Api-Key":"source","Cookie":"caller=private","X-Trace":"source","Origin":"http://a.fixture.invalid","Referer":"http://a.fixture.invalid/start"}},"retry_policy":{"attempts":2,"backoff_ms":1,"redirect_hosts":["a.fixture.invalid","b.fixture.invalid"]}}`))
	mu.Lock()
	if result.Status != 200 || result.Body != "recovered" || sourceCalls != 2 || targetCalls != 2 || len(arrivals) != 2 {
		t.Fatalf("source=%d target=%d result=%+v", sourceCalls, targetCalls, result)
	}
	if gap := arrivals[1].Sub(arrivals[0]); gap < hostInterval {
		t.Errorf("target pacing gap=%v", gap)
	}
	mu.Unlock()
	assertNoHostLeases(t, p)
}

func TestRedirectRetryReusesLeaseOnReturn(t *testing.T) {
	var calls atomic.Int32
	var base string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		switch r.URL.Path {
		case "/start":
			http.Redirect(w, r, strings.Replace(base, "127.0.0.1", "localhost", 1)+"/middle", http.StatusFound)
		case "/middle":
			http.Redirect(w, r, base+"/done", http.StatusFound)
		default:
			_, _ = io.WriteString(w, "done")
		}
	}))
	defer upstream.Close()
	base = upstream.URL
	p := &hostPolicy{hosts: make(map[string]*hostState), concurrency: 1}
	result := decodeResult(t, postOperation(t, redirectHandler(p, nil), fmt.Sprintf(`{"request":{"url":%q},"retry_policy":{"attempts":1,"backoff_ms":1,"redirect_hosts":["127.0.0.1","localhost"]}}`, base+"/start")))
	if result.Status != 200 || calls.Load() != 3 {
		t.Fatalf("calls=%d result=%+v", calls.Load(), result)
	}
	assertNoHostLeases(t, p)
}

func TestRedirectRetryOppositeChainsDoNotDeadlock(t *testing.T) {
	var ready sync.WaitGroup
	ready.Add(2)
	var base string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/done" {
			_, _ = io.WriteString(w, "done")
			return
		}
		ready.Done()
		ready.Wait()
		target := base + "/done"
		if r.Host == strings.TrimPrefix(base, "http://") {
			target = strings.Replace(base, "127.0.0.1", "localhost", 1) + "/done"
		}
		http.Redirect(w, r, target, http.StatusFound)
	}))
	defer upstream.Close()
	base = upstream.URL
	p := &hostPolicy{hosts: make(map[string]*hostState), concurrency: 1}
	h := redirectHandler(p, nil)
	done := make(chan int, 2)
	for _, raw := range []string{base, strings.Replace(base, "127.0.0.1", "localhost", 1)} {
		go func() {
			response := postOperation(t, h, fmt.Sprintf(`{"request":{"url":%q},"retry_policy":{"attempts":1,"backoff_ms":1,"redirect_hosts":["127.0.0.1","localhost"]}}`, raw+"/start"))
			done <- response.Code
		}()
	}
	for range 2 {
		select {
		case status := <-done:
			if status != 200 && status != 503 {
				t.Errorf("unexpected API status=%d", status)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("opposite redirect chains deadlocked")
		}
	}
	assertNoHostLeases(t, p)
}

func TestRedirectRetryCancellationReleasesHosts(t *testing.T) {
	arrived := make(chan struct{})
	target := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { close(arrived); <-r.Context().Done() }))
	defer target.Close()
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, strings.Replace(target.URL, "127.0.0.1", "localhost", 1), http.StatusFound)
	}))
	defer source.Close()
	p := &hostPolicy{hosts: make(map[string]*hostState), concurrency: 1}
	o, err := decodeOperation(strings.NewReader(fmt.Sprintf(`{"request":{"url":%q},"retry_policy":{"attempts":2,"backoff_ms":1,"redirect_hosts":["127.0.0.1","localhost"]}}`, source.URL)))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { _, err := redirectHandler(p, nil).Plain.Fetch(ctx, o); done <- err }()
	<-arrived
	cancel()
	select {
	case err := <-done:
		if err == nil {
			t.Error("cancellation succeeded unexpectedly")
		}
	case <-time.After(time.Second):
		t.Fatal("cancellation did not finish operation")
	}
	assertNoHostLeases(t, p)
}

func TestRedirectRetryOriginCookieJar(t *testing.T) {
	jar := &originCookieJar{jars: make(map[string]http.CookieJar)}
	source, err := url.Parse("https://a.fixture.invalid:443/")
	if err != nil {
		t.Fatal(err)
	}
	jar.SetCookies(source, []*http.Cookie{{Name: "source", Value: "secret", Domain: "fixture.invalid", Path: "/"}})
	for _, raw := range []string{"https://b.fixture.invalid/", "http://a.fixture.invalid/", "https://a.fixture.invalid:8443/"} {
		target, parseErr := url.Parse(raw)
		if parseErr != nil {
			t.Fatal(parseErr)
		}
		if cookies := jar.Cookies(target); len(cookies) != 0 {
			t.Errorf("cookies crossed origin: %s %v", raw, cookies)
		}
	}
	canonical, err := url.Parse("https://a.fixture.invalid/")
	if err != nil {
		t.Fatal(err)
	}
	if cookies := jar.Cookies(canonical); len(cookies) != 1 || cookies[0].Value != "secret" {
		t.Fatalf("origin cookie missing: %v", cookies)
	}
}

func TestRedirectRetryStripsCredentialsAcrossPorts(t *testing.T) {
	var calls atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Header.Get("Authorization") != "" || r.Header.Get("X-Secret") != "" || r.Header.Get("Cookie") != "" {
			t.Errorf("credentials crossed port: %v", r.Header)
		}
		if strings.HasPrefix(r.Host, "private.") {
			t.Error("Host override crossed port")
		}
		_, _ = io.WriteString(w, "done")
	}))
	defer target.Close()
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.SetCookie(w, &http.Cookie{Name: "source", Value: "private", Path: "/"})
		http.Redirect(w, r, target.URL, http.StatusFound)
	}))
	defer source.Close()
	p := &hostPolicy{hosts: make(map[string]*hostState), concurrency: 1}
	result := decodeResult(t, postOperation(t, redirectHandler(p, nil), fmt.Sprintf(`{"request":{"url":%q,"headers":{"Host":"private.invalid","Authorization":"source","Cookie":"caller=private","X-Secret":"private"}},"retry_policy":{"attempts":1,"backoff_ms":1,"redirect_hosts":["127.0.0.1"]}}`, source.URL)))
	if result.Status != 200 || calls.Load() != 1 {
		t.Fatalf("calls=%d result=%+v", calls.Load(), result)
	}
	assertNoHostLeases(t, p)
}

func TestRedirectRetryAttributesBreakerToActualHost(t *testing.T) {
	var targets atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { targets.Add(1); w.WriteHeader(503) }))
	defer target.Close()
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, strings.Replace(target.URL, "127.0.0.1", "localhost", 1), http.StatusFound)
	}))
	defer source.Close()
	p := &hostPolicy{hosts: make(map[string]*hostState), concurrency: 1}
	h := redirectHandler(p, nil)
	payload := fmt.Sprintf(`{"request":{"url":%q},"retry_policy":{"attempts":1,"backoff_ms":1,"redirect_hosts":["127.0.0.1","localhost"]}}`, source.URL)
	for range breakerFailures {
		result := decodeResult(t, postOperation(t, h, payload))
		if result.Status != 503 {
			t.Fatalf("result=%+v", result)
		}
	}
	response := postOperation(t, h, payload)
	if response.Code != 503 || targets.Load() != breakerFailures {
		t.Fatalf("api=%d targets=%d body=%s", response.Code, targets.Load(), response.Body)
	}
	p.mu.Lock()
	sourceState := p.hosts["127.0.0.1"]
	if sourceState != nil && sourceState.breakers[""] != nil && sourceState.breakers[""].failures != 0 {
		t.Error("foreign failures opened source breaker")
	}
	p.mu.Unlock()
	assertNoHostLeases(t, p)
}

func TestRedirectRetryKeepsProxyPoolRoute(t *testing.T) {
	var sourceCalls, targetCalls, otherCalls atomic.Int32
	first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Hostname() == "a.fixture.invalid" {
			sourceCalls.Add(1)
			http.Redirect(w, r, "http://b.fixture.invalid/final", http.StatusFound)
			return
		}
		if targetCalls.Add(1) == 1 {
			w.WriteHeader(503)
			return
		}
		_, _ = io.WriteString(w, "fixed-route")
	}))
	defer first.Close()
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { otherCalls.Add(1); _, _ = io.WriteString(w, "other") }))
	defer other.Close()
	p := &hostPolicy{hosts: make(map[string]*hostState), concurrency: 1}
	h := &FetchHandler{proxies: make(map[string]Fetcher), pools: map[string]*proxyPool{"pool": {members: []string{"first", "other"}}}}
	for name, raw := range map[string]string{"first": first.URL, "other": other.URL} {
		endpoint, err := url.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		transport := &http.Transport{Proxy: http.ProxyURL(endpoint)}
		defer transport.CloseIdleConnections()
		h.proxies[name] = hostLimitedFetcher{next: retryFetcher{next: &PlainFetcher{Transport: transport}}, policy: p, route: name}
	}
	result := decodeResult(t, postOperation(t, h, `{"proxy":"pool","request":{"url":"http://a.fixture.invalid/start"},"retry_policy":{"attempts":2,"backoff_ms":1,"redirect_hosts":["a.fixture.invalid","b.fixture.invalid"]}}`))
	if result.Body != "fixed-route" || sourceCalls.Load() != 2 || targetCalls.Load() != 2 || otherCalls.Load() != 0 {
		t.Fatalf("source=%d target=%d other=%d result=%+v", sourceCalls.Load(), targetCalls.Load(), otherCalls.Load(), result)
	}
	assertNoHostLeases(t, p)
}

func TestRedirectRetryPacingRetainsLastResponse(t *testing.T) {
	for _, status := range []int{503, 429} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var calls int
				transport := passTestTransport{send: func(req *http.Request) (*http.Response, error) {
					calls++
					return &http.Response{StatusCode: status, Header: http.Header{"Retry-After": nil, "X-Fixture": {"retained"}}, Body: io.NopCloser(strings.NewReader("temporary")), Request: req}, nil
				}}
				// Zero Retry-After allows the 429 retry to reach the shared pacer.
				if status == 429 {
					transport.send = func(req *http.Request) (*http.Response, error) {
						calls++
						return &http.Response{StatusCode: status, Header: http.Header{"Retry-After": {"0"}, "X-Fixture": {"retained"}}, Body: io.NopCloser(strings.NewReader("temporary")), Request: req}, nil
					}
				}
				p := &hostPolicy{hosts: make(map[string]*hostState)}
				response := postOperation(t, redirectHandler(p, transport), `{"request":{"url":"http://fixture.invalid"},"retry_policy":{"attempts":2,"backoff_ms":1,"statuses":[429,503],"redirect_hosts":["fixture.invalid"]},"overall_timeout_ms":100}`)
				result := decodeResult(t, response)
				if result.Status != status || result.Body != "temporary" || result.Headers.Get("X-Fixture") != "retained" || calls != 1 {
					t.Fatalf("calls=%d result=%+v", calls, result)
				}
				assertNoHostLeases(t, p)
			})
		})
	}
}

func TestRedirectRetryOutputFormats(t *testing.T) {
	for _, test := range []struct{ name, fields, body string }{
		{"binary", `"body_encoding":"base64"`, string([]byte{0xff, 0})},
		{"named", `"results":{"value":{"type":"json_value","pointer":"/value"}}`, `{"value":7}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var targets int
				transport := passTestTransport{send: func(req *http.Request) (*http.Response, error) {
					response := &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(test.body)), Request: req}
					if req.URL.Hostname() == "a.fixture.invalid" {
						response.StatusCode = 302
						response.Header.Set("Location", "http://b.fixture.invalid/final")
						return response, nil
					}
					targets++
					if targets == 1 {
						response.StatusCode = 503
						response.Body = io.NopCloser(strings.NewReader("temporary"))
					}
					return response, nil
				}}
				p := &hostPolicy{hosts: make(map[string]*hostState)}
				response := postOperation(t, redirectHandler(p, transport), `{"request":{"url":"http://a.fixture.invalid/start"},"retry_policy":{"attempts":2,"backoff_ms":1,"redirect_hosts":["a.fixture.invalid","b.fixture.invalid"]},`+test.fields+`}`)
				result := decodeResult(t, response)
				if result.Status != 200 || targets != 2 {
					t.Fatalf("targets=%d result=%+v", targets, result)
				}
				if test.name == "binary" && (result.Body != "/wA=" || result.BodyEncoding != "base64") {
					t.Fatalf("binary result=%+v", result)
				}
				if test.name == "named" && (len(result.Results) != 1 || string(result.Results["value"]) != "7") {
					t.Fatalf("named result=%+v", result)
				}
				assertNoHostLeases(t, p)
			})
		})
	}
}
