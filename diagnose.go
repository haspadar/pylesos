package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"time"
)

type diagnosticReport struct {
	Cases      []diagnosticResult `json:"cases"`
	StopReason string             `json:"stop_reason,omitempty"`
}
type diagnosticResult struct {
	Name               string          `json:"name"`
	Transport          string          `json:"transport"`
	Route              string          `json:"route"`
	Configuration      Operation       `json:"configuration"`
	Defaults           string          `json:"transport_defaults"`
	SourceStatus       int             `json:"source_status"`
	ClientStatus       string          `json:"client_status"`
	ErrorKind          string          `json:"error_kind,omitempty"`
	ClientHTTPStatus   int             `json:"client_http_status"`
	Phase              string          `json:"phase"`
	Redirects          []diagnosticHop `json:"response_chain,omitempty"`
	RedirectsAvailable bool            `json:"response_chain_available"`
	DurationMS         int64           `json:"duration_ms"`
	CheckStatus        string          `json:"check_status"`
	CheckReason        string          `json:"check_reason,omitempty"`
}
type diagnosticRun struct {
	routes   proxyRoutes
	browser  *BrowserFetcher
	solver   string
	budget   time.Duration
	attempts int
}

func (r diagnosticRun) execute(ctx context.Context, cases []diagnosticCase) diagnosticReport {
	ctx, cancel := context.WithTimeout(ctx, r.budget)
	defer cancel()
	report := diagnosticReport{Cases: make([]diagnosticResult, 0, len(cases))}
	for i, c := range cases {
		if i >= r.attempts {
			report.StopReason = "attempt_limit"
			break
		}
		if ctx.Err() != nil {
			report.StopReason = "budget"
			break
		}
		item, refused := r.executeCase(ctx, c)
		report.Cases = append(report.Cases, item)
		if refused {
			report.StopReason = "refusal"
			break
		}
	}
	return report
}
func (r diagnosticRun) executeCase(parent context.Context, c diagnosticCase) (diagnosticResult, bool) {
	o := c.Operation
	trace := &diagnosticTrace{phase: "setup"}
	ctx, cancel := context.WithTimeout(context.WithValue(parent, diagnosticKey{}, trace), o.timeout())
	defer cancel()
	item := diagnosticResult{Name: c.Name, Transport: c.Transport, Route: "direct", Configuration: diagnosticPublicOperation(o), ClientStatus: "ok", ClientHTTPStatus: 200, CheckStatus: "not_run", RedirectsAvailable: c.Transport != "flaresolverr"}
	if o.Proxy != "" {
		item.Route = "proxy:" + o.Proxy
	}
	start := time.Now()
	result, err := r.fetch(ctx, c, trace)
	item.DurationMS = time.Since(start).Milliseconds()
	trace.mu.Lock()
	item.Phase = trace.phase
	item.SourceStatus = trace.status
	item.Redirects = append([]diagnosticHop(nil), trace.hops...)
	refused, unsafe := trace.refused, trace.unsafe
	trace.mu.Unlock()
	if item.SourceStatus == 0 {
		item.SourceStatus = result.Status
	}
	switch c.Transport {
	case "plain":
		item.Defaults = "net/http: штатная проверка TLS, стандартные headers/UA; proxy окружения отключён"
	case "browser":
		item.Defaults = "Chromium: штатная проверка TLS, стандартные headers/UA; только GET/HEAD"
	case "curl":
		item.Defaults = "curl: штатная проверка TLS и headers/UA; .curlrc и proxy окружения отключены"
	case "flaresolverr":
		item.Defaults = "FlareSolverr: собственные TLS/headers/UA/маршрут; цепочка редиректов недоступна"
	}
	refused = refused || result.Status == 401 || result.Status == 403 || strings.EqualFold(result.Headers.Get("Cf-Mitigated"), "challenge") || trace.challenge(result.Body)
	if err != nil {
		item.ClientStatus = "error"
		item.ErrorKind = item.Phase + "_failure"
		item.ClientHTTPStatus = fetchErrorStatus(ctx, err)
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
			item.ClientStatus = "timeout"
			item.ErrorKind = item.Phase + "_timeout"
			if item.Phase == "extraction" {
				item.ErrorKind = "selector_unavailable"
			}
		}
		if errors.Is(err, errUpstreamIdleTimeout) {
			item.ClientStatus = "idle_timeout"
			item.ErrorKind = "upstream_idle_timeout"
		}
	}
	if unsafe {
		item.ClientStatus = "unsafe_method_blocked"
		item.ErrorKind = "unsafe_method_blocked"
		item.ClientHTTPStatus = 400
	}
	if refused {
		item.ClientStatus = "refusal"
		item.ErrorKind = "access_refused"
		item.ClientHTTPStatus = 200
		item.CheckReason = "401/403 или challenge; серия остановлена"
		return item, true
	}
	if err != nil || unsafe {
		return item, false
	}
	item.CheckStatus, item.CheckReason = checkDiagnosticResult(c.Check, result)
	item.Phase = "complete"
	return item, false
}
func (r diagnosticRun) fetch(ctx context.Context, c diagnosticCase, trace *diagnosticTrace) (Result, error) {
	o := c.Operation
	// validate() populates internal Requests for the shared fetchers.
	if err := o.validate(); err != nil {
		return Result{}, err
	}
	if c.Transport == "browser" {
		if endpoint := r.routes.endpoints[o.Proxy]; endpoint != nil {
			proxy := endpoint.Scheme + "://" + endpoint.Host
			if endpoint.Scheme == "socks5h" {
				proxy = "socks5://" + endpoint.Host
			}
			return r.browser.fetch(ctx, o, proxy)
		}
		return r.browser.fetch(ctx, o, "direct://")
	}
	if c.Transport == "flaresolverr" {
		return diagnosticSolverFetch(ctx, r.solver, o, trace)
	}
	defaultTransport, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		return Result{}, errors.New("стандартный HTTP-транспорт недоступен")
	}
	transport := defaultTransport.Clone()
	transport.Proxy = nil
	defer transport.CloseIdleConnections()
	if endpoint := r.routes.endpoints[o.Proxy]; endpoint != nil {
		transport.Proxy = http.ProxyURL(endpoint)
	}
	var next http.RoundTripper = transport
	if c.Transport == "curl" {
		next = diagnosticCurlTransport{proxy: r.routes.endpoints[o.Proxy]}
	}
	return (&PlainFetcher{Transport: diagnosticTransport{next: next, trace: trace}}).Fetch(ctx, o)
}
func diagnosticPublicOperation(o Operation) Operation {
	o.Requests = nil
	if o.Request != nil {
		request := *o.Request
		request.URL = diagnosticURL(request.URL)
		o.Request = &request
	}
	o.Steps = append([]Step(nil), o.Steps...)
	for i, s := range o.Steps {
		if s.WaitForResponse != nil {
			match := *s.WaitForResponse
			match.URL = diagnosticURL(match.URL)
			o.Steps[i].WaitForResponse = &match
		}
	}
	return o
}
func checkDiagnosticResult(check diagnosticCheck, result Result) (string, string) {
	if result.Status != check.Status {
		return "fail", "source_status"
	}
	if check.ContentType != "" && !strings.EqualFold(strings.TrimSpace(strings.Split(result.Headers.Get("Content-Type"), ";")[0]), check.ContentType) {
		return "fail", "content_type"
	}
	body := []byte(result.Body)
	if result.BodyEncoding == "base64" {
		var err error
		body, err = base64.StdEncoding.DecodeString(result.Body)
		if err != nil {
			return "fail", "body_encoding"
		}
	}
	if len(body) < check.MinBytes {
		return "fail", "min_bytes"
	}
	if check.Contains != "" && !strings.Contains(string(body), check.Contains) {
		return "fail", "contains"
	}
	if len(check.Equals) > 0 {
		raw, ok := result.Results[check.Result]
		if !ok {
			return "fail", "missing_result"
		}
		var actual, expected any
		if json.Unmarshal(raw, &actual) != nil || json.Unmarshal(check.Equals, &expected) != nil || !reflect.DeepEqual(actual, expected) {
			return "fail", "equals"
		}
	}
	return "pass", ""
}
func writeDiagnosticReport(out io.Writer, report diagnosticReport, asJSON bool) error {
	if asJSON {
		encoder := json.NewEncoder(out)
		encoder.SetIndent("", "  ")
		return encoder.Encode(report)
	}
	for _, item := range report.Cases {
		phase := item.Phase
		if item.ErrorKind != "" {
			phase += " (" + item.ErrorKind + ")"
		}
		check := item.CheckStatus
		if item.CheckReason != "" {
			check += " (" + item.CheckReason + ")"
		}
		if _, err := fmt.Fprintf(out, "%s | %s | %s | источник=%d | клиент=%s (%d) | фаза=%s | %d мс | проверка=%s\n", item.Name, item.Transport, item.Route, item.SourceStatus, item.ClientStatus, item.ClientHTTPStatus, phase, item.DurationMS, check); err != nil {
			return err
		}
		config, err := json.Marshal(item.Configuration)
		if err != nil {
			return err
		}
		if _, err = fmt.Fprintf(out, "  Конфигурация: %s\n  Транспорт: %s\n", config, item.Defaults); err != nil {
			return err
		}
		if !item.RedirectsAvailable {
			if _, err = fmt.Fprintln(out, "  Цепочка ответов недоступна"); err != nil {
				return err
			}
		}
		for _, hop := range item.Redirects {
			if _, err = fmt.Fprintf(out, "  %d %s\n", hop.Status, hop.URL); err != nil {
				return err
			}
		}
	}
	if report.StopReason != "" {
		_, err := fmt.Fprintf(out, "Серия остановлена: %s\n", report.StopReason)
		return err
	}
	return nil
}
func exportDiagnostic(cases []diagnosticCase, report diagnosticReport, name, path string) error {
	for _, item := range report.Cases {
		if item.Name != name {
			continue
		}
		if item.ClientStatus != "ok" || item.CheckStatus != "pass" {
			return errors.New("выбранный случай не прошёл диагностику")
		}
		if item.Transport != "plain" && item.Transport != "browser" {
			return errors.New("эталонный транспорт не представим публичным Operation; выберите plain или browser")
		}
		for _, c := range cases {
			if c.Name != name {
				continue
			}
			payload, err := json.MarshalIndent(c.Operation, "", "  ")
			if err != nil {
				return err
			}
			payload = append(payload, '\n')
			// Publish only a fully written file, with an atomic no-overwrite link.
			file, err := os.CreateTemp(filepath.Dir(path), ".hobot-scenario-*")
			if err != nil {
				return errors.New("не удалось создать временный файл сценария")
			}
			temporary := file.Name()
			defer func() { _ = os.Remove(temporary) }()
			_, writeErr := file.Write(payload)
			if writeErr == nil {
				writeErr = file.Sync()
			}
			closeErr := file.Close()
			if writeErr != nil || closeErr != nil {
				return errors.New("не удалось записать сценарий")
			}
			if err := os.Link(temporary, path); err != nil {
				return errors.New("не удалось создать новый файл сценария")
			}

			return nil
		}
	}
	return errors.New("выбранный случай не выполнен")
}
