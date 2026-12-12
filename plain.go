package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strings"
	"time"

	"golang.org/x/net/publicsuffix"
)

var defaultPlainBase64Limit = shippedConfiguration().Serve.PlainBase64Limit

type PlainFetcher struct {
	Transport   http.RoundTripper
	Base64Limit int
	doRequest   func(*http.Client, *http.Request, bool) (*http.Response, error)
}

func (f *PlainFetcher) Fetch(ctx context.Context, o Operation) (Result, error) {
	jar, err := cookiejar.New(&cookiejar.Options{PublicSuffixList: publicsuffix.List})
	if err != nil {
		return Result{}, err
	}
	transport := f.Transport
	if readOnlyPostOperation(o) {
		// Fresh HTTP/1 connections prevent net/http from silently retrying POST
		// on a reused connection or an HTTP/2 refused stream. Redirects still use
		// the original GetBody and the usual header/body contract.
		base := transport
		if base == nil {
			base = http.DefaultTransport
		}
		if standard, ok := base.(*http.Transport); ok {
			single := standard.Clone()
			single.DisableKeepAlives = true
			single.Protocols = new(http.Protocols)
			single.Protocols.SetHTTP1(true)
			defer single.CloseIdleConnections()
			transport = single
		}
	}
	if o.IdleTimeoutMS > 0 {
		transport = &idleTransport{next: transport, timeout: time.Duration(o.IdleTimeoutMS) * time.Millisecond}
	}
	var cookies http.CookieJar = jar
	state, redirectRetry := ctx.Value(redirectRetryKey{}).(*redirectRetryState)
	if redirectRetry {
		cookies = state.jar
		transport = redirectRetryTransport{next: transport, policy: o.RetryPolicy, state: state}
	}
	client := &http.Client{Transport: transport, Jar: cookies, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return fmt.Errorf("too many redirects")
		}
		if !validURL(req.URL.String()) {
			return fmt.Errorf("invalid redirect URL")
		}
		if redirectRetry && (!o.RetryPolicy.allowsRedirectURL(req.URL.String()) ||
			(req.Response != nil && len(req.Response.Header.Values("Cf-Mitigated")) != 0)) {
			return http.ErrUseLastResponse
		}
		if readOnlyPostOperation(o) && !sameOrigin(req.URL, via[0].URL) {
			return http.ErrUseLastResponse
		}
		if !sameOrigin(req.URL, via[0].URL) {
			// A different origin is outside the scope of the supplied credentials.
			if req.Body != nil && req.Body != http.NoBody {
				return http.ErrUseLastResponse
			}
			clear(req.Header)
			req.Host = ""
		}
		return nil
	}}
	var result Result
	if redirectRetry {
		result.recovery = state.outcomes
	}
	if len(o.Requests) > 1 {
		result.recovery = make(map[string]fetchOutcome)
	}
	for index, r := range o.Requests {
		req, err := http.NewRequestWithContext(ctx, r.Method, r.URL, bytes.NewReader(r.body()))
		if err != nil {
			return Result{}, err
		}
		for k, v := range r.Headers {
			if http.CanonicalHeaderKey(k) == "Host" {
				req.Host = v
			} else {
				req.Header.Set(k, v)
			}
		}
		raw := bytes.TrimSpace(r.Body)
		if req.Header.Get("Content-Type") == "" && len(raw) > 0 && (raw[0] == '{' || raw[0] == '[') {
			req.Header.Set("Content-Type", "application/json")
		}
		do := f.doRequest
		if do == nil {
			do = func(c *http.Client, req *http.Request, _ bool) (*http.Response, error) { return c.Do(req) }
		}
		response, err := do(client, req, r.Cloudflare)
		if err != nil {
			recordRecovery(ctx, result.recovery, r, Result{}, err)
			return Result{recovery: result.recovery}, err
		}
		result = Result{Status: response.StatusCode, Headers: response.Header, upstreamURL: req.URL.String(), recovery: result.recovery}
		if response.Request != nil {
			result.upstreamURL = response.Request.URL.String()
		}
		extract := o.Results != nil && index == len(o.Requests)-1 &&
			r.Method != http.MethodHead && response.StatusCode >= 200 && response.StatusCode < 300 && !emptyResponseStatus(response.StatusCode)
		limit := maxOutput
		if o.BodyEncoding == "base64" && index == len(o.Requests)-1 {
			limit = f.base64Limit()
		}
		if extract {
			limit = maxJSONSource
		}
		body, readErr := readPlainBody(response, limit, extract)
		closeErr := response.Body.Close()
		recordRecovery(ctx, result.recovery, r, result, readErr)
		if readErr != nil {
			return result, readErr
		}
		if closeErr != nil {
			return result, closeErr
		}
		if len(body) > limit {
			return result, fmt.Errorf("response exceeds %d bytes", limit)
		}
		if extract {
			diagnosticPhase(ctx, "extraction")
			parsed, parseErr := parseJSONDocument(ctx, string(body))
			return readNamedResults(ctx, result, o.Results, func(selection ResultSelection) (json.RawMessage, error) {
				if parseErr != nil {
					return nil, parseErr
				}
				return parsed.readPointer(ctx, *selection.Pointer)
			})
		}
		if err := ctx.Err(); err != nil {
			return result, err
		}
		if o.BodyEncoding == "base64" && index == len(o.Requests)-1 {
			result.Body = base64.StdEncoding.EncodeToString(body)
			result.BodyEncoding = "base64"
		} else {
			result.Body = string(body)
		}
	}
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	return result, nil
}

func (f *PlainFetcher) base64Limit() int {
	if f.Base64Limit > 0 {
		return f.Base64Limit
	}
	return defaultPlainBase64Limit
}

func readPlainBody(response *http.Response, limit int, extract bool) ([]byte, error) {
	var body io.Reader = response.Body
	if extract {
		switch strings.ToLower(strings.TrimSpace(response.Header.Get("Content-Encoding"))) {
		case "", "identity":
		case "gzip":
			reader, err := gzip.NewReader(body)
			if err != nil {
				return nil, err
			}
			defer func() { _ = reader.Close() }()
			body = reader
		default:
			return nil, fmt.Errorf("unsupported content encoding for JSON extraction")
		}
	}
	return io.ReadAll(io.LimitReader(body, int64(limit)+1))
}

func sameOrigin(left, right *url.URL) bool {
	return left.Scheme == right.Scheme &&
		strings.EqualFold(left.Hostname(), right.Hostname()) &&
		originPort(left) == originPort(right)
}

func originPort(target *url.URL) string {
	if port := target.Port(); port != "" {
		return port
	}
	if target.Scheme == "https" {
		return "443"
	}
	return "80"
}
