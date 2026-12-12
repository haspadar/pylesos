package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestPlainHeadersAcrossRedirects(t *testing.T) {
	headers := map[string]string{"User-Agent": "CatalogClient/1.0", "Accept": "application/json", "X-Trace-Id": "catalog", "Authorization": "Bearer fixture", "Cookie": "session=fixture"}
	echo := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewEncoder(w).Encode(r.Header); err != nil {
			t.Error(err)
		}
	}))
	defer echo.Close()
	for _, crossOrigin := range []bool{false, true} {
		t.Run(fmt.Sprintf("crossOrigin=%v", crossOrigin), func(t *testing.T) {
			donor := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/start" {
					target := "/echo"
					if crossOrigin {
						target = echo.URL
					}
					http.Redirect(w, r, target, http.StatusFound)
					return
				}
				if err := json.NewEncoder(w).Encode(r.Header); err != nil {
					t.Error(err)
				}
			}))
			defer donor.Close()
			encoded, err := json.Marshal(headers)
			if err != nil {
				t.Fatal(err)
			}
			result := decodeResult(t, postOperation(t, &FetchHandler{Plain: &PlainFetcher{}},
				`{"mode":"plain","request":{"url":"`+donor.URL+`/start","headers":`+string(encoded)+`}}`))
			var received http.Header
			if err := json.Unmarshal([]byte(result.Body), &received); err != nil {
				t.Fatal(err)
			}
			for name, value := range headers {
				if crossOrigin {
					if got := received.Get(name); got == value || (name != "User-Agent" && got != "") {
						t.Errorf("cross-origin %s = %q", name, got)
					}
				} else if got := received.Get(name); got != value {
					t.Errorf("%s = %q, want %q", name, got, value)
				}
			}
		})
	}
}

func TestBrowserUserAgentMatchesNetworkAndPage(t *testing.T) {
	donor := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/echo" {
			w.Header().Set("Content-Type", "application/json")
			if err := json.NewEncoder(w).Encode(r.Header); err != nil {
				t.Error(err)
			}
			return
		}
		encoded, err := json.Marshal(r.Header)
		if err != nil {
			t.Error(err)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		_, _ = fmt.Fprintf(w, `<!doctype html><body><script>
fetch('/echo').then(r => r.json()).then(headers => {
const result = document.createElement('pre');
result.id = 'observed';
result.textContent = JSON.stringify({navigation: %s, fetch: headers, agent: navigator.userAgent});
document.body.appendChild(result);
});</script></body>`, encoded)
	}))
	defer donor.Close()
	browser := NewBrowserFetcher(browserExecutable(t), false)
	defer browser.Close()
	handler := &FetchHandler{Browser: browser}
	for _, tc := range []struct {
		name   string
		header string
		agent  string
	}{
		{"custom", `,"user-agent":"ArchiveReader/2.0"`, "ArchiveReader/2.0"},
		{"omitted", "", ""},
		{"empty", `,"User-Agent":""`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			agent := tc.agent
			headers := `{"Accept":"text/html","Accept-Language":"it-IT"` + tc.header + `}`
			result := decodeResult(t, postOperation(t, handler, `{"mode":"browser","timeout_ms":30000,"request":{"url":"`+donor.URL+`","headers":`+headers+`},"steps":[{"action":"wait_for","selector":"#observed"}],"result":{"type":"text","selector":"#observed"}}`))
			var observed struct {
				Navigation http.Header
				Fetch      http.Header
				Agent      string
			}
			if err := json.Unmarshal([]byte(result.Body), &observed); err != nil {
				t.Fatal(err)
			}
			if agent == "" {
				if !strings.Contains(observed.Agent, "Chrome/") {
					t.Fatalf("default browser agent = %q", observed.Agent)
				}
				agent = observed.Agent
			}
			if observed.Agent != agent {
				t.Errorf("navigator.userAgent = %q, want %q", observed.Agent, agent)
			}
			for name, received := range map[string]http.Header{"navigation": observed.Navigation, "fetch": observed.Fetch} {
				for header, want := range map[string]string{"User-Agent": agent, "Accept": "text/html", "Accept-Language": "it-IT"} {
					if name == "navigation" && header == "Accept" {
						// Chromium supplies its own navigation Accept; page fetch uses the extra header.
						if !strings.Contains(received.Get(header), "text/html") {
							t.Errorf("navigation Accept = %q", received.Get(header))
						}
						continue
					}
					if got := received.Get(header); got != want {
						t.Errorf("%s %s = %q, want %q", name, header, got, want)
					}
				}
			}
		})
	}
}

func TestBrowserRejectsUnsupportedHeaders(t *testing.T) {
	for _, header := range []string{"Authorization", "Cookie", "X-Trace-Id"} {
		t.Run(header, func(t *testing.T) {
			response := postOperation(t, &FetchHandler{}, `{"mode":"browser","request":{"url":"https://example.invalid","headers":{"`+header+`":"fixture"}}}`)
			if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), "unsupported browser header") {
				t.Fatalf("HTTP %d: %s", response.Code, response.Body)
			}
		})
	}
}

func TestBrowserRejectsDuplicateHeadersIgnoringCase(t *testing.T) {
	for _, headers := range []string{
		`{"User-Agent":"Archive/1.0","user-agent":"Catalog/2.0"}`,
		`{"Accept":"text/html","accept":"application/json"}`,
		`{"Accept-Language":"it","accept-language":"en"}`,
	} {
		t.Run(headers, func(t *testing.T) {
			response := postOperation(t, &FetchHandler{}, `{"mode":"browser","request":{"url":"https://example.invalid","headers":`+headers+`}}`)
			if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), "duplicate browser header") {
				t.Fatalf("HTTP %d: %s", response.Code, response.Body)
			}
		})
	}
}
