package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestPlainBase64PreservesResponseBytes(t *testing.T) {
	cases := []struct {
		name   string
		body   []byte
		status int
		method string
		chain  bool
	}{
		{"binary", []byte{0xff, 0xd8, 0x00, 0x80, 0xc3, 0x28, 0xfe, 0xff, 0xd9}, 200, "GET", false},
		{"chain final response", []byte{0x89, 'P', 'N', 'G', 0x00, 0xff, 0x81}, 201, "POST", true},
		{"upstream failure", []byte{0xfe, 0x00, 0xc0}, 403, "GET", false},
		{"empty", nil, 200, "GET", false},
		{"no content", nil, 204, "GET", false},
		{"head", nil, 200, "HEAD", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			donor := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/session" {
					http.SetCookie(w, &http.Cookie{Name: "photo", Value: "allowed", Path: "/"})
					_, _ = w.Write([]byte{0x80})
					return
				}
				if r.Method != tc.method {
					t.Errorf("method = %s, want %s", r.Method, tc.method)
				}
				if tc.chain {
					cookie, err := r.Cookie("photo")
					if err != nil || cookie.Value != "allowed" {
						t.Error("chain did not preserve its cookie")
					}
				}
				w.Header().Set("Content-Type", "application/octet-stream")
				w.WriteHeader(tc.status)
				_, _ = w.Write(tc.body)
			}))
			defer donor.Close()
			request := fmt.Sprintf(`"request":{"url":%q,"method":%q}`, donor.URL+"/photo", tc.method)
			if tc.chain {
				request = fmt.Sprintf(`"requests":[{"url":%q},{"url":%q,"method":%q}]`, donor.URL+"/session", donor.URL+"/photo", tc.method)
			}
			result := decodeResult(t, postOperation(t, &FetchHandler{Plain: &PlainFetcher{}},
				`{"body_encoding":"base64",`+request+`}`))
			if result.BodyEncoding != "base64" {
				t.Fatalf("body_encoding = %q, want base64", result.BodyEncoding)
			}
			decoded, err := base64.StdEncoding.Strict().DecodeString(result.Body)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(decoded, tc.body) {
				t.Fatalf("decoded body = %x, want %x", decoded, tc.body)
			}
			if result.Status != tc.status || result.Headers.Get("Content-Type") != "application/octet-stream" {
				t.Fatalf("unexpected upstream metadata: %+v", result)
			}
		})
	}
}

func TestPlainBase64LimitsOriginalBodyBytes(t *testing.T) {
	const limit = 37
	for _, size := range []int{limit, limit + 1} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			body := bytes.Repeat([]byte{0xff}, size)
			donor := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write(body)
			}))
			defer donor.Close()
			response := postOperation(t, &FetchHandler{Plain: &PlainFetcher{Base64Limit: limit}},
				`{"body_encoding":"base64","request":{"url":"`+donor.URL+`"}}`)
			if size > limit {
				if response.Code != http.StatusBadGateway || !strings.Contains(response.Body.String(), "response exceeds") {
					t.Fatalf("HTTP %d: %s", response.Code, response.Body)
				}
				return
			}
			result := decodeResult(t, response)
			decoded, err := base64.StdEncoding.DecodeString(result.Body)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(decoded, body) {
				t.Fatalf("body at the byte limit was not preserved: decoded length %d", len(decoded))
			}
		})
	}
}

func TestPlainWithoutEncodingKeepsLegacyJSON(t *testing.T) {
	donor := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte{'a', 0xff, 0x00})
	}))
	defer donor.Close()
	for _, option := range []string{"", `"body_encoding":"",`} {
		response := postOperation(t, &FetchHandler{Plain: &PlainFetcher{}},
			`{`+option+`"request":{"url":"`+donor.URL+`"}}`)
		result := decodeResult(t, response)
		if result.Body != "a\ufffd\x00" {
			t.Fatalf("legacy body = %q", result.Body)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(response.Body.Bytes(), &fields); err != nil {
			t.Fatal(err)
		}
		if len(fields) != 3 || fields["status"] == nil || fields["headers"] == nil || fields["body"] == nil {
			t.Fatalf("legacy JSON shape changed: %s", response.Body)
		}
	}
}

func TestFetchRejectsInvalidBodyEncoding(t *testing.T) {
	cases := map[string]string{
		"caller limit":     `{"plain_base64_limit":104857601,"request":{"url":"http://127.0.0.1/"}}`,
		"unknown encoding": `{"body_encoding":"hex","request":{"url":"http://127.0.0.1/"}}`,
		"browser":          `{"mode":"browser","body_encoding":"base64","request":{"url":"http://127.0.0.1/"}}`,
		"named results":    `{"body_encoding":"base64","request":{"url":"http://127.0.0.1/"},"results":{"item":{"type":"json_value","pointer":""}}}`,
	}
	for name, payload := range cases {
		t.Run(name, func(t *testing.T) {
			// No fetcher: dispatching an invalid operation would panic.
			response := postOperation(t, &FetchHandler{}, payload)
			if response.Code != http.StatusBadRequest {
				t.Fatalf("HTTP %d, want 400: %s", response.Code, response.Body)
			}
		})
	}
}
