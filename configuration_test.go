package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func configFile(t *testing.T, data string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}
func parsedServeConfig(t *testing.T, args ...string) (configuration, error) {
	t.Helper()
	c := shippedConfiguration()
	flags := flag.NewFlagSet("serve", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	options := addConfigurationFlags(flags)
	addServeFlags(flags, &c)
	err := parseConfiguration(flags, args, &c, options)
	return c, err
}
func TestConfigurationPrecedence(t *testing.T) {
	t.Setenv("HOBOT_HOST_CONCURRENCY", "")
	t.Setenv("HOBOT_PLAIN_BASE64_LIMIT", "")
	path := configFile(t, `{"serve":{"host_concurrency":7,"max_concurrency":4,"headed":true,"flare_solverr":"http://localhost:8191"},"request_defaults":{"timeout_ms":17000}}`)
	for _, tc := range []struct {
		name         string
		args         []string
		host, global int
		headed       bool
		solver       string
	}{
		{"file", []string{"--config", path}, 7, 4, true, "http://localhost:8191"},
		{"flags", []string{"--host-concurrency=9", "--config", path, "--max-concurrency=0", "--headed=false", "--flare-solverr="}, 9, 0, false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, err := parsedServeConfig(t, tc.args...)
			if err != nil {
				t.Fatal(err)
			}
			if c.Serve.HostConcurrency != tc.host || c.Serve.MaxConcurrency != tc.global || c.Serve.Headed != tc.headed || c.Serve.FlareSolverr != tc.solver || c.RequestDefaults.TimeoutMS != 17000 || c.Serve.PlainBase64Limit != shippedConfiguration().Serve.PlainBase64Limit {
				t.Fatalf("unexpected effective config: %+v", c)
			}
		})
	}
}
func TestConfigurationLegacyAndCompose(t *testing.T) {
	t.Setenv("HOBOT_HOST_CONCURRENCY", "6")
	t.Setenv("HOBOT_PLAIN_BASE64_LIMIT", "8192")
	path := configFile(t, `{"browser_concurrency":2,"max_concurrency":3,"proxies":{"west":"http://127.0.0.1:8080"},"pools":{"outbound":["west"]}}`)
	c, err := parsedServeConfig(t, "--proxy-config", path, "--max-concurrency=0", "--host-concurrency=8")
	if err != nil {
		t.Fatal(err)
	}
	if c.Serve.BrowserConcurrency != 2 || c.Serve.MaxConcurrency != 0 || c.Serve.HostConcurrency != 8 || c.Serve.PlainBase64Limit != 8192 || c.Proxies["west"] == "" {
		t.Fatalf("legacy/environment precedence lost: %+v", c)
	}
}
func TestConfigurationRejectsInvalidOverrides(t *testing.T) {
	for _, data := range []string{`null`, `[]`, `{} {}`, `{"serve":null}`, `{"request_defaults":{"idle_timeout_ms":null}}`, `{"serve":{"headed":true,"HEADED":false}}`, `{"serve":{"host_concurrency":"secret"}}`, `{"unexpected":1}`, `{"serve":{"browser_concurrency":0}}`, `{"request_defaults":{"timeout_ms":0}}`, `{"request_defaults":{"idle_timeout_ms":-1}}`, `{"diagnose":{"max_attempts":0}}`, `{"fetch":{"timeout_ms":0}}`, `{"proxies":{"bad":"http://user:secret@"}}`} {
		t.Run(data, func(t *testing.T) {
			_, err := parsedServeConfig(t, "--config", configFile(t, data))
			if err == nil {
				t.Fatal("invalid override accepted")
			}
			if strings.Contains(err.Error(), "secret") {
				t.Fatal("config error disclosed value")
			}
		})
	}
	if _, err := parsedServeConfig(t, "--config", "new.json", "--proxy-config", "old.json"); err == nil {
		t.Fatal("two administrative files accepted")
	}
}
func TestConfigurationCopiesAreIndependent(t *testing.T) {
	first := shippedConfiguration()
	first.Proxies["modified"] = "http://127.0.0.1:1"
	if len(shippedConfiguration().Proxies) != 0 {
		t.Fatal("shipped configuration mutated")
	}
}
func TestConfigurationRedactsEndpoints(t *testing.T) {
	c := shippedConfiguration()
	c.Proxies["edge"] = "http://user:proxy-secret@127.0.0.1:8080"
	c.Serve.FlareSolverr = "http://user:solver-secret@localhost/token?key=hidden"
	var out bytes.Buffer
	if err := printConfiguration(&out, c); err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"proxy-secret", "solver-secret", "hidden", "127.0.0.1:8080"} {
		if strings.Contains(out.String(), secret) {
			t.Fatalf("disclosed endpoint %q", secret)
		}
	}
	if !strings.Contains(out.String(), `"edge": "[configured]"`) {
		t.Fatal("redaction lost route name")
	}
	if c.Proxies["edge"] == "[configured]" {
		t.Fatal("redaction changed operational config")
	}
}

func TestEffectiveOperationDefaults(t *testing.T) {
	defaults := requestDefaults{TimeoutMS: 21000, IdleTimeoutMS: 700}
	for _, tc := range []struct {
		name, fields  string
		timeout, idle int
		fail          bool
	}{
		{"omitted", "", 21000, 700, false},
		{"legacy zero", `"timeout_ms":0,`, 21000, 700, false},
		{"legacy null", `"timeout_ms":null,"idle_timeout_ms":null,`, 21000, 700, false},
		{"idle off", `"idle_timeout_ms":0,`, 21000, 0, false},
		{"profile", `"timeout_ms":19000,"idle_timeout_ms":600,`, 19000, 600, false},
		{"browser", `"mode":"browser",`, 21000, 0, false},
		{"browser rejects idle", `"mode":"browser","idle_timeout_ms":1,`, 0, 0, true},
		{"retry false", `"retry":false,`, 21000, 700, false},
		{"retry null", `"retry":null,`, 0, 0, true},
		{"policy", `"retry_policy":{"attempts":1,"backoff_ms":1},"overall_timeout_ms":350000,`, 21000, 700, false},
		{"explicit zero conflicts", `"timeout_ms":0,"retry_policy":{"attempts":1,"backoff_ms":1},"overall_timeout_ms":350000,`, 0, 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o, err := decodeOperationWithDefaults(strings.NewReader(`{`+tc.fields+`"request":{"url":"http://example.invalid"}}`), &defaults)
			if tc.fail {
				if err == nil {
					t.Fatal("invalid operation accepted")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if o.TimeoutMS != tc.timeout || o.IdleTimeoutMS != tc.idle {
				t.Fatalf("timeout=%d idle=%d", o.TimeoutMS, o.IdleTimeoutMS)
			}
			if tc.name == "retry false" && (!o.Retry.set || o.Retry.value) {
				t.Fatal("explicit false lost")
			}
		})
	}
}

type defaultsSpy struct{ operation Operation }

func (f *defaultsSpy) Fetch(_ context.Context, o Operation) (Result, error) {
	f.operation = o
	return Result{Status: 200, Body: "fixture"}, nil
}
func TestHandlerUsesEffectiveDefaults(t *testing.T) {
	fetcher := &defaultsSpy{}
	defaults := requestDefaults{TimeoutMS: 13000, IdleTimeoutMS: 400}
	r := postOperation(t, &FetchHandler{Plain: fetcher, defaults: &defaults}, `{"request":{"url":"http://example.invalid"}}`)
	if r.Code != 200 || fetcher.operation.TimeoutMS != 13000 || fetcher.operation.IdleTimeoutMS != 400 {
		t.Fatalf("HTTP=%d operation=%+v", r.Code, fetcher.operation)
	}
}
func TestDiagnoseAndServeShareDefaultsAndExplicitIdleZero(t *testing.T) {
	fixture := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "local proof") }))
	defer fixture.Close()
	for _, idle := range []string{"", `"idle_timeout_ms":0,`} {
		t.Run(idle, func(t *testing.T) {
			operation := fmt.Sprintf(`{%s"request":{"url":%q}}`, idle, fixture.URL)
			defaults := requestDefaults{TimeoutMS: 12000, IdleTimeoutMS: 900}
			var o Operation
			if err := json.Unmarshal([]byte(operation), &o); err != nil {
				t.Fatal(err)
			}
			routes, _ := proxyConfig{}.routes()
			plan := diagnosticPlan{Cases: []diagnosticCase{{Name: "local", Transport: "plain", Operation: o, Check: diagnosticCheck{Status: 200, Contains: "proof"}}}}
			cases, err := plan.prepareWithDefaults(routes, defaults)
			if err != nil {
				t.Fatal(err)
			}
			report := (diagnosticRun{routes: routes, budget: shippedConfiguration().Diagnose.Budget.Duration, attempts: 1}).execute(t.Context(), cases)
			path := filepath.Join(t.TempDir(), "operation.json")
			if err := exportDiagnostic(cases, report, "local", path); err != nil {
				t.Fatal(err)
			}
			exported, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			prepared, err := decodeOperationWithDefaults(bytes.NewReader(exported), &defaults)
			if err != nil {
				t.Fatalf("export invalid: %v: %s", err, exported)
			}
			expected, err := decodeOperationWithDefaults(strings.NewReader(operation), &defaults)
			if err != nil {
				t.Fatal(err)
			}
			if prepared.TimeoutMS != expected.TimeoutMS || prepared.IdleTimeoutMS != expected.IdleTimeoutMS {
				t.Fatalf("export changed defaults: %s", exported)
			}
			if idle != "" && !bytes.Contains(exported, []byte(`"idle_timeout_ms": 0`)) {
				t.Fatal("export lost explicit idle zero")
			}
		})
	}
}
func TestDiagnoseRejectsInheritedSolverIdle(t *testing.T) {
	var o Operation
	if err := json.Unmarshal([]byte(`{"request":{"url":"http://127.0.0.1/page"}}`), &o); err != nil {
		t.Fatal(err)
	}
	routes, _ := proxyConfig{}.routes()
	plan := diagnosticPlan{Cases: []diagnosticCase{{Name: "solver", Transport: "flaresolverr", Operation: o, Check: diagnosticCheck{Status: 200, Contains: "ready"}}}}
	if _, err := plan.prepareWithDefaults(routes, requestDefaults{TimeoutMS: 10000, IdleTimeoutMS: 100}); err == nil || !strings.Contains(err.Error(), "idle") {
		t.Fatalf("incompatible effective idle accepted: %v", err)
	}
}
func TestFetchConfigAndPrintDoNotUseServerDefaults(t *testing.T) {
	path := configFile(t, `{"fetch":{"timeout_ms":3000},"request_defaults":{"timeout_ms":11000,"idle_timeout_ms":600}}`)
	var out bytes.Buffer
	if err := fetchCommand([]string{"--config", path, "--timeout-ms=7000", "--print-config"}, &out); err != nil {
		t.Fatal(err)
	}
	var got configuration
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got.Fetch, fetchConfiguration{TimeoutMS: 7000}) || got.RequestDefaults.TimeoutMS != 11000 {
		t.Fatalf("command scopes conflated: %s", out.String())
	}
}

func TestDiagnoseRejectsInheritedCurlIdle(t *testing.T) {
	config := configFile(t, `{"request_defaults":{"idle_timeout_ms":75}}`)
	plan := configFile(t, `{"cases":[{"name":"curl","transport":"curl","operation":{"request":{"url":"http://127.0.0.1:1"}},"check":{"status":200,"contains":"local"}}]}`)
	var out, stderr bytes.Buffer
	err := diagnoseCommand([]string{"--config", config, "--plan", plan, "--enable-curl"}, &out, &stderr)
	if err == nil || !strings.Contains(err.Error(), "idle_timeout_ms") {
		t.Fatalf("inherited idle was not rejected before reference fetch: %v", err)
	}
}
