package main

import (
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
	if string(result.Results["listing"]) != `{"price":150,"title":"Example"}` || string(result.Results["price"]) != "150" {
		t.Fatalf("unexpected values: %#v", result.Results)
	}
}

func TestBrowserExtractsJSONFromHiddenElement(t *testing.T) {
	executable := browserExecutable(t)
	page := `<!doctype html><script id="page-data" type="application/json">{"items":[{"title":"Example"}],"padding":"` +
		strings.Repeat("x", maxOutput) + `"}</script>`
	donor := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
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
}
