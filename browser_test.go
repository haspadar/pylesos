package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestBrowserRunsClickAndReturnsAjaxBody(t *testing.T) {
	executable := browserExecutable(t)
	donor := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/catalog" && r.Method == http.MethodGet:
			if _, err := r.Cookie("catalog"); err == nil {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			w.Header().Set("Content-Type", "text/html")
			_, _ = io.WriteString(w, `<!doctype html><button id="more">More</button><script>
document.querySelector('#more').onclick = async function () {
  const response = await fetch('/items', {method: 'POST'});
  const data = await response.json();
  const result = document.createElement('p');
  result.id = 'details';
  result.textContent = data.label;
  document.body.append(result);
};
</script>`)
		case r.URL.Path == "/items" && r.Method == http.MethodPost:
			http.SetCookie(w, &http.Cookie{Name: "catalog", Value: "seen", Path: "/"})
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, `{"label":"Second page"}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer donor.Close()

	browser := NewBrowserFetcher(executable, false)
	defer browser.Close()
	handler := &FetchHandler{Browser: browser}
	operation := `{"mode":"browser","timeout_ms":30000,"request":{"url":"` + donor.URL + `/catalog"},`
	ajax := decodeResult(t, postOperation(t, handler, operation+
		`"steps":[{"action":"click","selector":"#more","wait_for_response":{"method":"POST","url":"`+donor.URL+
		`/items","save_as":"items"}}],"result":{"type":"response_body","from":"items"}}`))
	if ajax.Status != http.StatusCreated || ajax.Body != `{"label":"Second page"}` {
		t.Fatalf("unexpected AJAX result: %+v", ajax)
	}
	text := decodeResult(t, postOperation(t, handler, operation+
		`"steps":[{"action":"click","selector":"#more"},{"action":"wait_for","selector":"#details"}],`+
		`"result":{"type":"text","selector":"#details"}}`))
	if text.Status != http.StatusOK || text.Body != "Second page" {
		t.Fatalf("unexpected text result in new browser context: %+v", text)
	}
	t.Run("HTML and JSON from one operation", func(t *testing.T) {
		steps := `"steps":[{"action":"click","selector":"#more","wait_for_response":{"method":"POST","url":"` + donor.URL +
			`/items","save_as":"items"}},{"action":"wait_for","selector":"#details"}],`
		response := postOperation(t, handler, operation+steps+
			`"results":{"content":{"type":"html"},"label":{"type":"json_value","from":"items","pointer":"/label"}}}`)
		result := decodeResult(t, response)
		if result.Status != http.StatusOK || string(result.Results["label"]) != `"Second page"` {
			t.Fatalf("unexpected named result: %s", response.Body)
		}
		var content string
		if err := json.Unmarshal(result.Results["content"], &content); err != nil || !strings.Contains(content, `<p id="details">Second page</p>`) {
			t.Fatalf("content=%q, error=%v", content, err)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(response.Body.Bytes(), &fields); err != nil {
			t.Fatal(err)
		}
		if _, legacy := fields["body"]; legacy {
			t.Fatalf("named response contains legacy body: %s", response.Body)
		}

		missing := postOperation(t, handler, operation+steps+
			`"results":{"phone":{"type":"json_value","from":"items","pointer":"/phone"}}}`)
		if missing.Code != http.StatusBadGateway || !strings.Contains(missing.Body.String(), "does not resolve") ||
			!strings.Contains(missing.Body.String(), "phone") {
			t.Fatalf("HTTP %d: %s", missing.Code, missing.Body)
		}
	})

}

func TestBrowserReportsTheDocumentAfterNavigation(t *testing.T) {
	for _, waitUntil := range []string{"load", "domcontentloaded"} {
		t.Run(waitUntil, func(t *testing.T) { testBrowserReportsTheDocumentAfterNavigation(t, waitUntil) })
	}
}

func testBrowserReportsTheDocumentAfterNavigation(t *testing.T, waitUntil string) {
	executable := browserExecutable(t)
	donor := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Page", r.URL.Path)
		w.Header().Set("Content-Type", "text/html")
		switch r.URL.Path {
		case "/catalog":
			_, _ = io.WriteString(w, `<a id="open" href="/missing">Open item</a><a id="empty" href="/empty">Empty</a>`)
		case "/missing":
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `<p id="details">Missing</p>`)
		default:
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	defer donor.Close()
	browser := NewBrowserFetcher(executable, false)
	defer browser.Close()
	handler := &FetchHandler{Browser: browser}
	// A cold Chrome start on a shared runner can exceed the normal request timeout.
	operation := `{"mode":"browser","wait_until":"` + waitUntil + `","timeout_ms":30000,"request":{"url":"` + donor.URL
	result := decodeResult(t, postOperation(t, handler, operation+
		`/catalog"},"steps":[{"action":"click","selector":"#open"},{"action":"wait_for","selector":"#details"}],`+
		`"result":{"type":"text","selector":"#details"}}`))
	if result.Status != http.StatusNotFound || result.Headers.Get("X-Page") != "/missing" || result.Body != "Missing" {
		t.Fatalf("unexpected result after navigation: %+v", result)
	}
	empty := decodeResult(t, postOperation(t, handler, operation+`/empty"}}`))
	if empty.Status != http.StatusNoContent || empty.Headers.Get("X-Page") != "/empty" || empty.Body != "" {
		t.Fatalf("unexpected empty navigation response: %+v", empty)
	}
	clicked := decodeResult(t, postOperation(t, handler, operation+
		`/catalog"},"steps":[{"action":"click","selector":"#empty","wait_for_response":{`+
		`"method":"GET","url":"`+donor.URL+`/empty","save_as":"empty"}}],`+
		`"result":{"type":"response_body","from":"empty"}}`))
	if clicked.Status != http.StatusNoContent || clicked.Headers.Get("X-Page") != "/empty" || clicked.Body != "" {
		t.Fatalf("unexpected empty response after click: %+v", clicked)
	}
}

func browserExecutable(t *testing.T) string {
	t.Helper()
	for _, name := range []string{"google-chrome", "chromium", "chromium-browser"} {
		if path, err := exec.LookPath(name); err == nil {
			return path
		}
	}
	const macPath = "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome"
	if _, err := os.Stat(macPath); err == nil {
		return macPath
	}
	if os.Getenv("HOBOT_REQUIRE_CHROME") == "1" {
		t.Fatal("Chromium executable required but unavailable")
	}
	t.Skip("Chromium executable unavailable")
	return ""
}

func TestBrowserLaunchConfiguration(t *testing.T) {
	for _, headed := range []bool{false, true} {
		name := "headless"
		if headed {
			name = "headed"
		}
		t.Run(name, func(t *testing.T) {
			directory := t.TempDir()
			arguments := filepath.Join(directory, "arguments")
			executable := filepath.Join(directory, "capture-browser")
			t.Setenv("HOBOT_TEST_ARGUMENTS", arguments)
			if err := os.WriteFile(executable, []byte("#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$HOBOT_TEST_ARGUMENTS\"\nexit 1\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			browser := NewBrowserFetcher(executable, headed)
			defer browser.Close()
			if _, err := os.Stat(arguments); !os.IsNotExist(err) {
				t.Fatalf("browser started before Fetch: %v", err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if _, err := browser.Fetch(ctx, Operation{}); err == nil {
				t.Fatal("expected capture executable to fail browser startup")
			}
			data, err := os.ReadFile(arguments)
			if err != nil {
				t.Fatal(err)
			}
			flags := strings.Split(strings.TrimSpace(string(data)), "\n")
			headless := false
			profile := ""
			for _, flag := range flags {
				if flag == "--headless" {
					headless = true
				}
				if strings.HasPrefix(flag, "--user-data-dir=") {
					profile = strings.TrimPrefix(flag, "--user-data-dir=")
				}
			}
			if headless == headed {
				t.Fatalf("headed=%v, arguments=%q", headed, flags)
			}
			if !strings.HasPrefix(filepath.Base(profile), "chromedp-runner") {
				t.Fatalf("expected isolated temporary profile, got %q", profile)
			}
		})
	}
}

func TestBrowserRejectsOversizedPageResults(t *testing.T) {
	executable := browserExecutable(t)
	page := `<!doctype html><meta charset="utf-8"><p id="details">` +
		strings.Repeat("ж", maxOutput/2+1) + `</p>`
	donor := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, page)
	}))
	defer donor.Close()
	browser := NewBrowserFetcher(executable, false)
	defer browser.Close()
	handler := &FetchHandler{Browser: browser}
	operation := `{"mode":"browser","timeout_ms":30000,"request":{"url":"` + donor.URL + `"},`
	for _, result := range []string{`{"type":"html"}`, `{"type":"text","selector":"#details"}`} {
		t.Run(result, func(t *testing.T) {
			response := postOperation(t, handler, operation+`"result":`+result+`}`)
			if response.Code != http.StatusBadGateway || !strings.Contains(response.Body.String(), "response exceeds 4194304 bytes") {
				t.Fatalf("HTTP %d: %s", response.Code, response.Body)
			}
		})
	}
}
