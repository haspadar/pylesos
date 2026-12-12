package main

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func diagnosticCases(t *testing.T, raw string, routes proxyRoutes) []diagnosticCase {
	t.Helper()
	plan, err := readDiagnosticPlan(strings.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	cases, err := plan.prepare(routes)
	if err != nil {
		t.Fatal(err)
	}
	return cases
}
func diagnosticTestRun(t *testing.T, routes proxyRoutes) diagnosticRun {
	t.Helper()
	return diagnosticRun{routes: routes, budget: 10 * time.Second, attempts: 8}
}
func TestDiagnoseRefusalStopsEveryVariant(t *testing.T) {
	for _, fixture := range []struct {
		name   string
		status int
		body   string
		header string
	}{
		{"401", 401, "denied", ""}, {"403", 403, "denied", ""}, {"marker", 200, "<script>window._cf_chl_opt={}</script>", ""}, {"header", 200, "blocked", "challenge"},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			var hits atomic.Int32
			target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				hits.Add(1)
				w.Header().Set("Cf-Mitigated", fixture.header)
				w.WriteHeader(fixture.status)
				_, _ = io.WriteString(w, fixture.body)
			}))
			defer target.Close()
			cases := diagnosticCases(t, `{"cases":[{"name":"first","transport":"plain","operation":{"request":{"url":"`+target.URL+`"}},"check":{"status":200,"contains":"ok"}},{"name":"other","transport":"plain","operation":{"request":{"url":"`+target.URL+`","headers":{"User-Agent":"different"}}},"check":{"status":200,"contains":"ok"}}]}`, proxyRoutes{})
			report := diagnosticTestRun(t, proxyRoutes{}).execute(context.Background(), cases)
			if hits.Load() != 1 || len(report.Cases) != 1 || report.StopReason != "refusal" || report.Cases[0].SourceStatus != fixture.status {
				t.Fatalf("hits=%d report=%+v", hits.Load(), report)
			}
		})
	}
}
func TestDiagnoseRedirectAndExport(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/start" {
			http.SetCookie(w, &http.Cookie{Name: "private", Value: "hidden-cookie"})
			http.Redirect(w, r, "/ready?session=hidden-query", http.StatusFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"label":"ready","private":"hidden-body"}`)
	}))
	defer target.Close()
	cases := diagnosticCases(t, `{"header_sets":{"json":{"Accept":"application/json"}},"cases":[{"name":"json","transport":"plain","header_set":"json","operation":{"request":{"url":"`+target.URL+`/start?public=filter"},"results":{"label":{"type":"json_value","pointer":"/label"}}},"check":{"status":200,"result":"label","equals":"ready"}}]}`, proxyRoutes{})
	report := diagnosticTestRun(t, proxyRoutes{}).execute(context.Background(), cases)
	item := report.Cases[0]
	if item.SourceStatus != 200 || item.CheckStatus != "pass" || len(item.Redirects) != 2 || item.Redirects[0].Status != 302 {
		t.Fatalf("%+v", item)
	}
	var output bytes.Buffer
	if err := writeDiagnosticReport(&output, report, true); err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"hidden-cookie", "hidden-query", "hidden-body", "public=filter"} {
		if strings.Contains(output.String(), secret) {
			t.Fatalf("утечка %s", secret)
		}
	}
	path := filepath.Join(t.TempDir(), "operation.json")
	if err := exportDiagnostic(cases, report, "json", path); err != nil {
		t.Fatal(err)
	}
	payload, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	operation, err := decodeOperation(bytes.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	if operation.Request.URL != target.URL+"/start?public=filter" || operation.Requests[0].Headers["Accept"] != "application/json" || !operation.Retry.set || operation.Retry.value {
		t.Fatalf("%s", payload)
	}
	if err := exportDiagnostic(cases, report, "json", path); err == nil {
		t.Fatal("существующий файл перезаписан")
	}
}
func TestDiagnoseNamedProxyAndAttemptLimit(t *testing.T) {
	var hits atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.URL.Host != "source.invalid" {
			t.Errorf("неожиданный адрес %s", r.URL)
		}
		_, _ = io.WriteString(w, "through proxy")
	}))
	defer proxy.Close()
	routes, err := (proxyConfig{Proxies: map[string]string{"fixture": proxy.URL}}).routes()
	if err != nil {
		t.Fatal(err)
	}
	cases := diagnosticCases(t, `{"cases":[{"name":"one","transport":"plain","operation":{"proxy":"fixture","request":{"url":"http://source.invalid/"}},"check":{"status":200,"contains":"proxy"}},{"name":"two","transport":"plain","operation":{"proxy":"fixture","request":{"url":"http://source.invalid/"}},"check":{"status":200,"contains":"proxy"}}]}`, routes)
	run := diagnosticTestRun(t, routes)
	run.attempts = 1
	report := run.execute(context.Background(), cases)
	if hits.Load() != 1 || len(report.Cases) != 1 || report.StopReason != "attempt_limit" || report.Cases[0].Route != "proxy:fixture" || report.Cases[0].CheckStatus != "pass" {
		t.Fatalf("%+v hits=%d", report, hits.Load())
	}
}
func TestDiagnoseNetworkTimeoutKeepsPhase(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }))
	defer target.Close()
	cases := diagnosticCases(t, `{"cases":[{"name":"silent","transport":"plain","operation":{"timeout_ms":30,"request":{"url":"`+target.URL+`"}},"check":{"status":200,"contains":"ok"}}]}`, proxyRoutes{})
	report := diagnosticTestRun(t, proxyRoutes{}).execute(context.Background(), cases)
	if item := report.Cases[0]; item.ClientStatus != "timeout" || item.Phase != "network" || item.SourceStatus != 0 || item.CheckStatus != "not_run" {
		t.Fatalf("%+v", item)
	}
}
func TestDiagnoseRejectsUnsafePlansBeforeNetwork(t *testing.T) {
	for _, operation := range []string{
		`{"request":{"url":"http://localhost/","method":"POST"}}`,
		`{"request":{"url":"http://localhost/","body":"x"}}`,
		`{"request":{"url":"http://localhost/","cloudflare":true}}`,
		`{"retry":true,"request":{"url":"http://localhost/"}}`,
		`{"retry_policy":{"attempts":1,"backoff_ms":1},"request":{"url":"http://localhost/"}}`,
		`{"request":{"url":"http://localhost/?token=hidden"}}`,
		`{"request":{"url":"http://localhost/","headers":{"Cookie":"hidden"}}}`,
		`{"proxy":"pool","request":{"url":"http://localhost/"}}`,
		`{"mode":"browser","request":{"url":"http://localhost/"},"steps":[{"action":"click","selector":"button","wait_for_response":{"method":"POST","url":"http://localhost/","save_as":"x"}}]}`,
	} {
		plan, err := readDiagnosticPlan(strings.NewReader(`{"cases":[{"name":"unsafe","transport":"plain","operation":` + operation + `,"check":{"status":200,"contains":"ok"}}]}`))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := plan.prepare(proxyRoutes{}); err == nil {
			t.Fatalf("принята небезопасная операция %s", operation)
		}
	}
}
func TestDiagnoseRequiresContentCheck(t *testing.T) {
	plan, err := readDiagnosticPlan(strings.NewReader(`{"cases":[{"name":"status","transport":"plain","operation":{"request":{"url":"http://localhost/"}},"check":{"status":200}}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := plan.prepare(proxyRoutes{}); err == nil {
		t.Fatal("200 принят без проверки содержимого")
	}
}
func TestDiagnoseCurlUsesPlainContract(t *testing.T) {
	if _, err := exec.LookPath("curl"); err != nil {
		t.Skip("curl недоступен")
	}
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("User-Agent") != "Fixture/1" {
			t.Errorf("UA=%q", r.Header.Get("User-Agent"))
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"answer":23}`)
	}))
	defer target.Close()
	cases := diagnosticCases(t, `{"cases":[{"name":"reference","transport":"curl","operation":{"request":{"url":"`+target.URL+`","headers":{"User-Agent":"Fixture/1"}},"results":{"answer":{"type":"json_value","pointer":"/answer"}}},"check":{"status":200,"result":"answer","equals":23}}]}`, proxyRoutes{})
	if err := diagnosticCapabilities(cases, false, "", false); err == nil {
		t.Fatal("curl включён без opt-in")
	}
	run := diagnosticTestRun(t, proxyRoutes{})
	report := run.execute(context.Background(), cases)
	if report.Cases[0].CheckStatus != "pass" {
		t.Fatalf("%+v", report)
	}
	if err := exportDiagnostic(cases, report, "reference", filepath.Join(t.TempDir(), "scenario.json")); err == nil {
		t.Fatal("curl экспортирован как plain")
	}
}
func TestDiagnoseSolverIsSeparateControlTransport(t *testing.T) {
	var solves atomic.Int32
	solver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		solves.Add(1)
		var request solverRequest
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
		}
		if r.URL.Path != "/v1" || request.Cmd != "request.get" {
			t.Errorf("%+v", request)
		}
		_, _ = io.WriteString(w, `{"status":"ok","solution":{"status":200,"response":"<main>fixture</main>","userAgent":"Solver/1","cookies":[{"name":"cf_clearance","value":"hidden-cookie"}]}}`)
	}))
	defer solver.Close()
	cases := diagnosticCases(t, `{"cases":[{"name":"solver","transport":"flaresolverr","operation":{"request":{"url":"http://127.0.0.1:1234/page"}},"check":{"status":200,"contains":"fixture"}}]}`, proxyRoutes{})
	if err := diagnosticCapabilities(cases, false, solver.URL, false); err == nil {
		t.Fatal("решатель запущен без контрольного стенда")
	}
	if err := diagnosticCapabilities(cases, false, solver.URL, true); err != nil {
		t.Fatal(err)
	}
	run := diagnosticTestRun(t, proxyRoutes{})
	run.solver = solver.URL
	report := run.execute(context.Background(), cases)
	if solves.Load() != 1 || report.Cases[0].CheckStatus != "pass" || report.Cases[0].RedirectsAvailable {
		t.Fatalf("%+v solves=%d", report, solves.Load())
	}
	if err := exportDiagnostic(cases, report, "solver", filepath.Join(t.TempDir(), "scenario.json")); err == nil {
		t.Fatal("решатель экспортирован как plain")
	}
}
func TestDiagnoseCommandJSONAndHelp(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "stable fixture") }))
	defer target.Close()
	path := filepath.Join(t.TempDir(), "plan.json")
	data := `{"cases":[{"name":"plain","transport":"plain","operation":{"request":{"url":"` + target.URL + `"}},"check":{"status":200,"contains":"stable fixture"}}]}`
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	var output, stderr bytes.Buffer
	if err := diagnoseCommand([]string{"--plan", path, "--json"}, &output, &stderr); err != nil {
		t.Fatal(err)
	}
	var report diagnosticReport
	if err := json.Unmarshal(output.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	if len(report.Cases) != 1 || report.Cases[0].CheckStatus != "pass" {
		t.Fatalf("%s", output.Bytes())
	}
	output.Reset()
	if err := diagnoseCommand([]string{"--help"}, &output, &stderr); err == nil || !strings.Contains(stderr.String(), "401/403") {
		t.Fatal("нет понятного help")
	}
}

func TestDiagnoseSolverDoesNotFollowReturnedExternalURL(t *testing.T) {
	var calls atomic.Int32
	solver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		_, _ = io.WriteString(w, `{"status":"ok","solution":{"status":200,"url":"https://outside.invalid/secret?token=hidden","response":"fixture"}}`)
	}))
	defer solver.Close()
	cases := diagnosticCases(t, `{"cases":[{"name":"solver","transport":"flaresolverr","operation":{"request":{"url":"http://127.0.0.1:1234/page"}},"check":{"status":200,"contains":"fixture"}}]}`, proxyRoutes{})
	run := diagnosticTestRun(t, proxyRoutes{})
	run.solver = solver.URL
	report := run.execute(context.Background(), cases)
	if calls.Load() != 1 || report.Cases[0].ClientStatus != "error" || report.Cases[0].CheckStatus != "not_run" {
		t.Fatalf("%+v calls=%d", report, calls.Load())
	}
	var output bytes.Buffer
	if err := writeDiagnosticReport(&output, report, true); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(output.String(), "outside.invalid") || strings.Contains(output.String(), "hidden") {
		t.Fatal("конечный URL решателя попал в отчёт")
	}
}

func TestDiagnoseBinaryCheckUsesOriginalBytes(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write([]byte{137, 80, 78, 71, 255, 0, 23})
	}))
	defer target.Close()
	cases := diagnosticCases(t, `{"cases":[{"name":"bytes","transport":"plain","operation":{"body_encoding":"base64","request":{"url":"`+target.URL+`"}},"check":{"status":200,"content_type":"image/png","min_bytes":7}}]}`, proxyRoutes{})
	report := diagnosticTestRun(t, proxyRoutes{}).execute(context.Background(), cases)
	if report.Cases[0].CheckStatus != "pass" {
		t.Fatalf("%+v", report)
	}
}
func TestDiagnoseBudgetPreventsLaterCase(t *testing.T) {
	var hits atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { hits.Add(1); <-r.Context().Done() }))
	defer target.Close()
	cases := diagnosticCases(t, `{"cases":[{"name":"first","transport":"plain","operation":{"request":{"url":"`+target.URL+`"}},"check":{"status":200,"contains":"ok"}},{"name":"later","transport":"plain","operation":{"request":{"url":"`+target.URL+`"}},"check":{"status":200,"contains":"ok"}}]}`, proxyRoutes{})
	run := diagnosticTestRun(t, proxyRoutes{})
	run.budget = 40 * time.Millisecond
	report := run.execute(context.Background(), cases)
	if len(report.Cases) != 1 || hits.Load() != 1 || report.StopReason != "budget" {
		t.Fatalf("%+v hits=%d", report, hits.Load())
	}
}
func TestDiagnoseTLSVerificationStaysEnabled(t *testing.T) {
	target := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "fixture") }))
	defer target.Close()
	cases := diagnosticCases(t, `{"cases":[{"name":"tls","transport":"plain","operation":{"request":{"url":"`+target.URL+`"}},"check":{"status":200,"contains":"fixture"}}]}`, proxyRoutes{})
	report := diagnosticTestRun(t, proxyRoutes{}).execute(context.Background(), cases)
	if report.Cases[0].ClientStatus != "error" || report.Cases[0].SourceStatus != 0 || report.Cases[0].Phase != "network" {
		t.Fatalf("%+v", report)
	}
}

func TestDiagnoseJSONCheckKeepsLargeIntegerPrecision(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":9007199254740993}`)
	}))
	defer target.Close()
	cases := diagnosticCases(t, `{"cases":[{"name":"integer","transport":"plain","operation":{"request":{"url":"`+target.URL+`"},"results":{"id":{"type":"json_value","pointer":"/id"}}},"check":{"status":200,"result":"id","equals":9007199254740992}}]}`, proxyRoutes{})
	report := diagnosticTestRun(t, proxyRoutes{}).execute(context.Background(), cases)
	if report.Cases[0].CheckStatus != "fail" {
		t.Fatalf("разные целые приняты равными: %+v", report)
	}
}
func TestDiagnoseCurlSkipsInformationalResponses(t *testing.T) {
	if _, err := exec.LookPath("curl"); err != nil {
		t.Skip("curl недоступен")
	}
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Link", "</style.css>; rel=preload")
		w.WriteHeader(http.StatusEarlyHints)
		w.Header().Set("Content-Type", "text/plain")
		_, _ = io.WriteString(w, "fixture")
	}))
	defer target.Close()
	cases := diagnosticCases(t, `{"cases":[{"name":"hints","transport":"curl","operation":{"request":{"url":"`+target.URL+`"}},"check":{"status":200,"contains":"fixture"}}]}`, proxyRoutes{})
	report := diagnosticTestRun(t, proxyRoutes{}).execute(context.Background(), cases)
	if report.Cases[0].CheckStatus != "pass" || report.Cases[0].SourceStatus != 200 {
		t.Fatalf("%+v", report)
	}
}

func TestDiagnoseCurlKeepsRefusalBeforeBodyTimeout(t *testing.T) {
	if _, err := exec.LookPath("curl"); err != nil {
		t.Skip("curl недоступен")
	}
	var hits atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Length", "100")
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, "denied")
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		<-r.Context().Done()
	}))
	defer target.Close()
	cases := diagnosticCases(t, `{"cases":[{"name":"curl","transport":"curl","operation":{"timeout_ms":100,"request":{"url":"`+target.URL+`"}},"check":{"status":200,"contains":"ok"}},{"name":"later","transport":"plain","operation":{"request":{"url":"`+target.URL+`"}},"check":{"status":200,"contains":"ok"}}]}`, proxyRoutes{})
	report := diagnosticTestRun(t, proxyRoutes{}).execute(context.Background(), cases)
	if hits.Load() != 1 || report.StopReason != "refusal" || len(report.Cases) != 1 || report.Cases[0].SourceStatus != 403 {
		t.Fatalf("hits=%d %+v", hits.Load(), report)
	}
}
func TestDiagnoseCurlDecodesChunkedOnce(t *testing.T) {
	if _, err := exec.LookPath("curl"); err != nil {
		t.Skip("curl недоступен")
	}
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		_, _ = io.WriteString(w, "fixture")
	}))
	defer target.Close()
	cases := diagnosticCases(t, `{"cases":[{"name":"chunked","transport":"curl","operation":{"request":{"url":"`+target.URL+`"}},"check":{"status":200,"contains":"fixture"}}]}`, proxyRoutes{})
	report := diagnosticTestRun(t, proxyRoutes{}).execute(context.Background(), cases)
	if report.Cases[0].CheckStatus != "pass" {
		t.Fatalf("%+v", report)
	}
}

func TestDiagnoseJSONNumberNotation(t *testing.T) {
	for _, tc := range []struct {
		actual, expected string
		pass             bool
	}{
		{`1.00`, `1`, true}, {`-0.0`, `0`, true}, {`10e999999999`, `1e1000000000`, true},
		{`1e1000000000`, `1e1000000001`, false}, {`9007199254740993`, `9007199254740992`, false},
	} {
		result := Result{Status: 200, Results: map[string]json.RawMessage{"number": json.RawMessage(tc.actual)}}
		status, _ := checkDiagnosticResult(diagnosticCheck{Status: 200, Result: "number", Equals: json.RawMessage(tc.expected)}, result)
		if (status == "pass") != tc.pass {
			t.Fatalf("actual=%s expected=%s status=%s", tc.actual, tc.expected, status)
		}
	}
}

func TestDiagnoseCurlKeepsHTTP2Refusal(t *testing.T) {
	version, err := exec.Command("curl", "--version").Output()
	if err != nil || !strings.Contains(string(version), "HTTP2") {
		t.Skip("curl без HTTP/2")
	}
	var hits atomic.Int32
	target := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ProtoMajor != 2 {
			t.Errorf("ожидался HTTP/2: %s", r.Proto)
		}
		hits.Add(1)
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, "denied")
	}))
	target.EnableHTTP2 = true
	target.StartTLS()
	defer target.Close()
	certificate := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: target.Certificate().Raw})
	path := filepath.Join(t.TempDir(), "fixture-ca.pem")
	if err := os.WriteFile(path, certificate, 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CURL_CA_BUNDLE", path)
	cases := diagnosticCases(t, `{"cases":[{"name":"h2","transport":"curl","operation":{"request":{"url":"`+target.URL+`"}},"check":{"status":200,"contains":"ok"}},{"name":"later","transport":"curl","operation":{"request":{"url":"`+target.URL+`"}},"check":{"status":200,"contains":"ok"}}]}`, proxyRoutes{})
	report := diagnosticTestRun(t, proxyRoutes{}).execute(context.Background(), cases)
	if hits.Load() != 1 || len(report.Cases) != 1 || report.StopReason != "refusal" || report.Cases[0].SourceStatus != 403 {
		t.Fatalf("hits=%d %+v", hits.Load(), report)
	}
}
