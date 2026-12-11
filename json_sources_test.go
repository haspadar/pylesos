package main

import (
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestPlainExtractsFromLargeJSONResponse(t *testing.T) {
	body := `{"listing":{"title":"Example","price":150},"padding":"` + strings.Repeat("x", maxOutput) + `"}`
	donor := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, body)
	}))
	defer donor.Close()
	handler := &FetchHandler{Plain: &PlainFetcher{}}
	result := decodeResult(t, postOperation(t, handler, `{"request":{"url":"`+donor.URL+
		`"},"results":{"listing":{"type":"json_value","pointer":"/listing"},"price":{"type":"json_value","pointer":"/listing/price"}}}`))
	if string(result.Results["listing"]) != `{"title":"Example","price":150}` || string(result.Results["price"]) != "150" {
		t.Fatalf("unexpected values: %#v", result.Results)
	}
}

func TestBrowserExtractsJSONFromHiddenElement(t *testing.T) {
	executable := browserExecutable(t)
	page := `<!doctype html><script id="page-data" type="application/json">{"items":[{"title":"Example"}],"padding":"` +
		strings.Repeat("x", maxOutput) + `"}</script><script>window.TextEncoder = function () { throw new Error("page"); };</script>`
	donor := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		if request.URL.Path == "/oversized" {
			_, _ = io.WriteString(w, `<script id="page-data" type="application/json">"`+
				strings.Repeat("x", maxJSONSource)+`"</script>`)
			return
		}
		_, _ = io.WriteString(w, page)
	}))
	defer donor.Close()
	browser := NewBrowserFetcher(executable, false)
	defer browser.Close()
	handler := &FetchHandler{Browser: browser}
	result := decodeResult(t, postOperation(t, handler, `{"mode":"browser","timeout_ms":30000,"request":{"url":"`+donor.URL+
		`"},"results":{"item":{"type":"json_value","selector":"script#page-data","pointer":"/items/0"},"title":{"type":"json_value","selector":"script#page-data","pointer":"/items/0/title"}}}`))
	if string(result.Results["item"]) != `{"title":"Example"}` || string(result.Results["title"]) != `"Example"` {
		t.Fatalf("unexpected values: %#v", result.Results)
	}
	oversized := postOperation(t, handler, `{"mode":"browser","timeout_ms":30000,"request":{"url":"`+donor.URL+
		`/oversized"},"results":{"item":{"type":"json_value","selector":"script#page-data","pointer":""}}}`)
	if oversized.Code != http.StatusBadGateway || !strings.Contains(oversized.Body.String(), "embedded JSON sources exceed") {
		t.Fatalf("HTTP %d: %s", oversized.Code, oversized.Body)
	}

}

func TestPlainExtractsFromExplicitGzipResponse(t *testing.T) {
	donor := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Encoding", "gzip")
		writer := gzip.NewWriter(w)
		_, _ = io.WriteString(writer, `{"total":42}`)
		_ = writer.Close()
	}))
	defer donor.Close()
	handler := &FetchHandler{Plain: &PlainFetcher{}}
	result := decodeResult(t, postOperation(t, handler, `{"request":{"url":"`+donor.URL+
		`","headers":{"Accept-Encoding":"gzip"}},"results":{"total":{"type":"json_value","pointer":"/total"}}}`))
	if string(result.Results["total"]) != "42" {
		t.Fatalf("unexpected values: %#v", result.Results)
	}
}

func TestInvalidJSONDoesNotCountAsUpstreamFailure(t *testing.T) {
	donor := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "not JSON")
	}))
	defer donor.Close()
	pointer := "/total"
	operation := Operation{
		Requests: []Request{{Method: http.MethodGet, URL: donor.URL}},
		Results:  namedSelections{"total": {Type: "json_value", Pointer: &pointer}},
	}
	result, err := (&PlainFetcher{}).Fetch(t.Context(), operation)
	if err == nil || failureOutcome(t.Context(), operation, result, err) != upstreamAnswered {
		t.Fatalf("status=%d error=%v", result.Status, err)
	}
}
