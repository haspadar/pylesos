package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/publicsuffix"
)

func (o Operation) validateRedirectHosts() error {
	p := o.RetryPolicy
	if p.RedirectHosts == nil {
		return nil
	}
	if !safeRetryOperation(o) || len(p.RedirectHosts) == 0 {
		return fmt.Errorf("redirect_hosts requires a nonempty host list and one plain GET/HEAD without body")
	}
	seen := make(map[string]bool, len(p.RedirectHosts))
	for index, raw := range p.RedirectHosts {
		host, ok := redirectHostName(raw)
		if !ok || seen[host] {
			return fmt.Errorf("redirect_hosts must contain unique exact hostnames without URL, port or wildcard")
		}
		seen[host] = true
		p.RedirectHosts[index] = host
	}
	if !p.allowsRedirectURL(o.Requests[0].URL) {
		return fmt.Errorf("redirect_hosts must include the initial hostname")
	}
	return nil
}

func redirectHostName(raw string) (string, bool) {
	host := strings.ToLower(strings.TrimSuffix(raw, "."))
	if host == "" || len(host) > 253 || raw != strings.TrimSpace(raw) {
		return "", false
	}
	if ip := net.ParseIP(host); ip != nil {
		return ip.String(), true
	}
	for _, label := range strings.Split(host, ".") {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return "", false
		}
		for _, char := range label {
			if (char < 'a' || char > 'z') && (char < '0' || char > '9') && char != '-' {
				return "", false
			}
		}
	}
	return host, true
}

func (p *RetryPolicy) allowsRedirectURL(raw string) bool {
	if !validURL(raw) {
		return false
	}
	host, err := requestHost(raw)
	if err != nil {
		return false
	}
	host, ok := redirectHostName(host)
	if !ok {
		return false
	}
	for _, allowed := range p.RedirectHosts {
		if host == allowed {
			return true
		}
	}
	return false
}

func retryHostAllowed(o Operation, result Result, err error) bool {
	if o.RetryPolicy.RedirectHosts == nil {
		return sameUpstreamHost(o.Requests[0], result, err)
	}
	actual := result.upstreamURL
	var requestError *url.Error
	if errors.As(err, &requestError) {
		actual = requestError.URL
	}
	if actual == "" {
		actual = o.Requests[0].URL
	}
	return o.RetryPolicy.allowsRedirectURL(actual)
}

type redirectRetryKey struct{}

var errRetryAdmissionBudget = fmt.Errorf("host pacing exceeds attempt budget: %w", context.DeadlineExceeded)

// One synchronous safe chain owns this state across all of its attempts.
type redirectRetryState struct {
	policy        *hostPolicy
	route         string
	leases        map[string]hostLease
	owned         map[string]bool
	outcomes      map[string]fetchOutcome
	firstAdmitted bool
	jar           *originCookieJar
}

func newRedirectRetryState(ctx context.Context) *redirectRetryState {
	s := &redirectRetryState{
		policy: &hostPolicy{hosts: make(map[string]*hostState)},
		leases: make(map[string]hostLease), owned: make(map[string]bool),
		outcomes: make(map[string]fetchOutcome), jar: &originCookieJar{jars: make(map[string]http.CookieJar)},
	}
	if lease, ok := ctx.Value(retryLeaseKey{}).(hostLease); ok {
		s.policy, s.route = lease.policy, lease.route
		for host := range lease.generations {
			s.leases[host] = lease
		}
		s.firstAdmitted = true
	}
	return s
}

func (s *redirectRetryState) admit(ctx context.Context, raw string) error {
	host, err := requestHost(raw)
	if err != nil {
		return err
	}
	lease, exists := s.leases[host]
	if !exists {
		lease, err = s.policy.acquire(map[string]struct{}{host: {}}, s.route, time.Now())
		if err != nil {
			return err
		}
		s.leases[host], s.owned[host] = lease, true
	}
	if s.firstAdmitted {
		s.firstAdmitted = false
		return ctx.Err()
	}
	deadline, _ := ctx.Deadline()
	admitted, err := lease.waitBefore(ctx, deadline)
	if err != nil {
		return err
	}
	if !admitted {
		return errRetryAdmissionBudget
	}
	return nil
}

func (s *redirectRetryState) record(raw string, result Result, err error) {
	host, hostErr := requestHost(raw)
	if hostErr == nil {
		s.outcomes[host] = requestOutcome(Request{URL: raw}, result, err)
	}
}

func (s *redirectRetryState) release(cancelled bool) {
	for host := range s.owned {
		outcome := s.outcomes[host]
		if cancelled {
			outcome = noOutcome
		}
		s.leases[host].release(outcome, nil)
	}
}

type redirectRetryTransport struct {
	next   http.RoundTripper
	policy *RetryPolicy
	state  *redirectRetryState
}

func (t redirectRetryTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if !t.policy.allowsRedirectURL(req.URL.String()) ||
		(req.Method != http.MethodGet && req.Method != http.MethodHead) ||
		(req.Body != nil && req.Body != http.NoBody) {
		return nil, fmt.Errorf("redirect retry requires an allowlisted bodyless GET/HEAD")
	}
	if err := t.state.admit(req.Context(), req.URL.String()); err != nil {
		return nil, err
	}
	next := t.next
	if next == nil {
		next = http.DefaultTransport
	}
	response, err := next.RoundTrip(req)
	result := Result{upstreamURL: req.URL.String()}
	if response != nil {
		result.Status, result.Headers = response.StatusCode, response.Header
	}
	t.state.record(req.URL.String(), result, err)
	if response != nil && response.Body != nil {
		response.Body = &redirectRetryBody{body: response.Body, state: t.state, result: result}
	}
	return response, err
}

type redirectRetryBody struct {
	body   io.ReadCloser
	state  *redirectRetryState
	result Result
}

func (b *redirectRetryBody) Read(data []byte) (int, error) {
	n, err := b.body.Read(data)
	if err != nil && err != io.EOF {
		b.state.record(b.result.upstreamURL, b.result, err)
	}
	return n, err
}

func (b *redirectRetryBody) Close() error {
	err := b.body.Close()
	if err != nil {
		b.state.record(b.result.upstreamURL, b.result, err)
	}
	return err
}

// Domain cookies remain inside the origin that set them, including scheme/port.
type originCookieJar struct {
	mu   sync.Mutex
	jars map[string]http.CookieJar
}

func (j *originCookieJar) jar(u *url.URL) http.CookieJar {
	key := strings.ToLower(u.Scheme+"://"+u.Hostname()) + ":" + originPort(u)
	j.mu.Lock()
	defer j.mu.Unlock()
	if jar := j.jars[key]; jar != nil {
		return jar
	}
	jar, err := cookiejar.New(&cookiejar.Options{PublicSuffixList: publicsuffix.List})
	if err != nil {
		return nil
	}
	j.jars[key] = jar
	return jar
}

func (j *originCookieJar) Cookies(u *url.URL) []*http.Cookie {
	if jar := j.jar(u); jar != nil {
		return jar.Cookies(u)
	}
	return nil
}

func (j *originCookieJar) SetCookies(u *url.URL, cookies []*http.Cookie) {
	if jar := j.jar(u); jar != nil {
		jar.SetCookies(u, cookies)
	}
}
