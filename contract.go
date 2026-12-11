package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"golang.org/x/net/http/httpguts"
)

const (
	maxInput    = 1 << 20
	maxOutput   = 4 << 20
	maxRequests = 8
	maxSteps    = 16
)

type Operation struct {
	Mode      string          `json:"mode"`
	Request   *Request        `json:"request,omitempty"`
	Requests  []Request       `json:"requests,omitempty"`
	Steps     []Step          `json:"steps,omitempty"`
	Result    ResultSelection `json:"result,omitempty"`
	TimeoutMS int             `json:"timeout_ms,omitempty"`
}
type Request struct {
	Method     string            `json:"method,omitempty"`
	URL        string            `json:"url"`
	Headers    map[string]string `json:"headers,omitempty"`
	Body       json.RawMessage   `json:"body,omitempty"`
	Cloudflare bool              `json:"cloudflare,omitempty"`
}
type Step struct {
	Action          string         `json:"action"`
	Selector        string         `json:"selector"`
	WaitForResponse *ResponseMatch `json:"wait_for_response,omitempty"`
}
type ResponseMatch struct {
	Method string `json:"method"`
	URL    string `json:"url"`
	SaveAs string `json:"save_as"`
}
type ResultSelection struct {
	Type     string `json:"type,omitempty"`
	Selector string `json:"selector,omitempty"`
	From     string `json:"from,omitempty"`
}
type Result struct {
	Status      int         `json:"status"`
	Headers     http.Header `json:"headers"`
	Body        string      `json:"body"`
	upstreamURL string
}
type Fetcher interface {
	Fetch(context.Context, Operation) (Result, error)
}

func validURL(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Hostname() != "" && u.User == nil
}
func validMethod(method string) bool {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut,
		http.MethodPatch, http.MethodDelete, http.MethodOptions:
		return true
	}
	return false
}
func (r *Request) validate() error {
	if r.Method == "" {
		r.Method = http.MethodGet
	}
	if !validMethod(r.Method) || !validURL(r.URL) {
		return fmt.Errorf("invalid method or http(s) URL")
	}
	for name, value := range r.Headers {
		if !httpguts.ValidHeaderFieldName(name) || !httpguts.ValidHeaderFieldValue(value) {
			return fmt.Errorf("invalid header")
		}
	}
	return nil
}
func (o *Operation) validate() error {
	if o.Mode == "" {
		o.Mode = "plain"
	}
	if o.TimeoutMS == 0 {
		o.TimeoutMS = 10000
	}
	if o.TimeoutMS < 1 || o.TimeoutMS > 300000 {
		return fmt.Errorf("timeout_ms must be 1..300000")
	}
	if (o.Request == nil) == (o.Requests == nil) {
		return fmt.Errorf("provide request or requests")
	}
	if o.Request != nil {
		o.Requests = []Request{*o.Request}
	}
	if len(o.Requests) == 0 || len(o.Requests) > maxRequests {
		return fmt.Errorf("requests must contain 1..8 entries")
	}
	for i := range o.Requests {
		if err := o.Requests[i].validate(); err != nil {
			return err
		}
	}
	switch o.Mode {
	case "plain":
		if len(o.Steps) > 0 || o.Result != (ResultSelection{}) {
			return fmt.Errorf("plain does not accept steps or result")
		}
	case "browser":
		return o.validateBrowser()
	default:
		return fmt.Errorf("unknown mode")
	}
	return nil
}
func (o Operation) validateBrowser() error {
	if o.Request == nil || len(o.Requests) != 1 || o.Requests[0].Method != "GET" || len(o.Requests[0].Body) > 0 {
		return fmt.Errorf("browser requires a single GET request without body")
	}
	if o.Requests[0].Cloudflare {
		return fmt.Errorf("cloudflare is not supported in browser mode")
	}
	if len(o.Steps) > maxSteps {
		return fmt.Errorf("too many steps")
	}
	for name := range o.Requests[0].Headers {
		switch http.CanonicalHeaderKey(name) {
		case "Accept", "Accept-Language", "User-Agent":
		default:
			return fmt.Errorf("unsupported browser header %q", name)
		}
	}
	names := map[string]bool{}
	for _, step := range o.Steps {
		if step.Selector == "" || len(step.Selector) > 1024 {
			return fmt.Errorf("invalid selector")
		}
		if step.Action != "click" && step.Action != "wait_for" {
			return fmt.Errorf("unknown action")
		}
		if m := step.WaitForResponse; m != nil {
			if step.Action != "click" || !validMethod(m.Method) || !validURL(m.URL) || m.SaveAs == "" || len(m.SaveAs) > 64 || names[m.SaveAs] {
				return fmt.Errorf("invalid wait_for_response")
			}
			names[m.SaveAs] = true
		}
	}
	switch o.Result.Type {
	case "", "html":
		if o.Result.Selector != "" || o.Result.From != "" {
			return fmt.Errorf("html does not accept selector or from")
		}
	case "text":
		if o.Result.Selector == "" || len(o.Result.Selector) > 1024 || o.Result.From != "" {
			return fmt.Errorf("text requires selector")
		}
	case "response_body":
		if !names[o.Result.From] || o.Result.Selector != "" {
			return fmt.Errorf("response_body requires a saved response")
		}
	default:
		return fmt.Errorf("unknown result type")
	}
	return nil
}
func (o Operation) timeout() time.Duration { return time.Duration(o.TimeoutMS) * time.Millisecond }
func (r Request) body() []byte {
	var s string
	if json.Unmarshal(r.Body, &s) == nil {
		return []byte(s)
	}
	return r.Body
}
