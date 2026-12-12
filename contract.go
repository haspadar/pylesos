package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"golang.org/x/net/http/httpguts"
)

const (
	maxInput      = 1 << 20
	maxOutput     = 4 << 20
	maxRequests   = 8
	maxSteps      = 16
	maxResults    = 8
	maxJSONSource = 16 << 20
)

type Operation struct {
	RetryPolicy      *RetryPolicy `json:"retry_policy,omitempty"`
	OverallTimeoutMS int          `json:"overall_timeout_ms,omitempty"`
	AttemptTimeoutMS int          `json:"attempt_timeout_ms,omitempty"`
	timeoutSet       bool
	idleTimeoutSet   bool
	Retry            optionalBool     `json:"retry,omitzero"`
	Proxy            string           `json:"proxy,omitempty"`
	Mode             string           `json:"mode"`
	WaitUntil        string           `json:"wait_until,omitempty"`
	BodyEncoding     string           `json:"body_encoding,omitempty"`
	Request          *Request         `json:"request,omitempty"`
	Requests         []Request        `json:"requests,omitempty"`
	Steps            []Step           `json:"steps,omitempty"`
	Result           *ResultSelection `json:"result,omitempty"`
	Results          namedSelections  `json:"results,omitempty"`
	TimeoutMS        int              `json:"timeout_ms,omitempty"`
	IdleTimeoutMS    int              `json:"idle_timeout_ms,omitempty"`
}

// optionalBool distinguishes an omitted option from an explicit boolean.
type optionalBool struct {
	value bool
	set   bool
}

func (b *optionalBool) UnmarshalJSON(data []byte) error {
	if !bytes.Equal(data, []byte("true")) && !bytes.Equal(data, []byte("false")) {
		return fmt.Errorf("retry must be a boolean")
	}
	b.value = bytes.Equal(data, []byte("true"))
	b.set = true
	return nil
}

func (b optionalBool) MarshalJSON() ([]byte, error) {
	return json.Marshal(b.value)
}

type namedSelections map[string]ResultSelection

func (s *namedSelections) UnmarshalJSON(data []byte) error {
	if bytes.Equal(data, []byte("null")) {
		return fmt.Errorf("results must be an object")
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	return decoder.Decode((*map[string]ResultSelection)(s))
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
	Type     string  `json:"type,omitempty"`
	Selector string  `json:"selector,omitempty"`
	From     string  `json:"from,omitempty"`
	Pointer  *string `json:"pointer,omitempty"`
}
type Result struct {
	Status       int                        `json:"status"`
	Headers      http.Header                `json:"headers"`
	Body         string                     `json:"body"`
	BodyEncoding string                     `json:"body_encoding,omitempty"`
	Results      map[string]json.RawMessage `json:"results,omitempty"`
	upstreamURL  string
	recovery     map[string]fetchOutcome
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
	if o.WaitUntil != "" && (o.Mode != "browser" || (o.WaitUntil != "load" && o.WaitUntil != "domcontentloaded")) {
		return fmt.Errorf("wait_until requires browser mode and load or domcontentloaded")
	}
	if o.Retry.set && o.Mode != "plain" {
		return fmt.Errorf("retry requires plain mode")
	}
	if o.BodyEncoding != "" {
		if o.BodyEncoding != "base64" {
			return fmt.Errorf("body_encoding must be base64")
		}
		if o.Mode != "plain" || o.Results != nil {
			return fmt.Errorf("body_encoding requires a single-result plain operation")
		}
	}
	if o.TimeoutMS == 0 {
		o.TimeoutMS = shippedConfiguration().RequestDefaults.TimeoutMS
	}
	if o.TimeoutMS < 1 || o.TimeoutMS > 300000 {
		return fmt.Errorf("timeout_ms must be 1..300000")
	}
	if o.IdleTimeoutMS < 0 || o.IdleTimeoutMS > 300000 {
		return fmt.Errorf("idle_timeout_ms must be 0..300000")
	}
	if o.IdleTimeoutMS > 0 && o.Mode != "plain" {
		return fmt.Errorf("idle_timeout_ms requires plain mode")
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
	if err := o.validateRetryPolicy(); err != nil {
		return err
	}
	switch o.Mode {
	case "plain":
		if len(o.Steps) > 0 || (o.Result != nil && *o.Result != (ResultSelection{})) {
			return fmt.Errorf("plain does not accept steps or result")
		}
		if o.Results != nil {
			return o.validateSelections(nil)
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
	headers := make(map[string]bool, len(o.Requests[0].Headers))
	for name := range o.Requests[0].Headers {
		canonical := http.CanonicalHeaderKey(name)
		if headers[canonical] {
			return fmt.Errorf("duplicate browser header %q", name)
		}
		headers[canonical] = true
		switch canonical {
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
	return o.validateSelections(names)
}

func (o Operation) validateSelections(sources map[string]bool) error {
	if o.Results == nil {
		return o.singleResult().validate(sources, false, o.Mode)
	}
	if o.Result != nil {
		return fmt.Errorf("provide result or results, not both")
	}
	if len(o.Results) == 0 || len(o.Results) > maxResults {
		return fmt.Errorf("results must contain 1..%d entries", maxResults)
	}
	for name, selection := range o.Results {
		if name == "" || len(name) > 64 {
			return fmt.Errorf("invalid result name")
		}
		if err := selection.validate(sources, true, o.Mode); err != nil {
			return fmt.Errorf("result %q: %w", name, err)
		}
	}
	return nil
}

func (o Operation) singleResult() ResultSelection {
	if o.Result == nil {
		return ResultSelection{}
	}
	return *o.Result
}

func (s ResultSelection) validate(sources map[string]bool, named bool, mode string) error {
	if mode == "plain" && s.Type != "json_value" {
		return fmt.Errorf("plain results only accept json_value")
	}
	if s.Type == "" && named {
		return fmt.Errorf("result type is required")
	}
	if s.Type != "json_value" && s.Pointer != nil {
		return fmt.Errorf("pointer requires json_value")
	}
	switch s.Type {
	case "", "html":
		if s.Selector != "" || s.From != "" {
			return fmt.Errorf("html does not accept selector or from")
		}
	case "text":
		if s.Selector == "" || len(s.Selector) > 1024 || s.From != "" {
			return fmt.Errorf("text requires selector")
		}
	case "response_body":
		if !sources[s.From] || s.Selector != "" {
			return fmt.Errorf("response_body requires a saved response")
		}
	case "json_value":
		if !named || s.Pointer == nil || !validJSONPointer(*s.Pointer) {
			return fmt.Errorf("json_value requires a named result and a valid pointer")
		}
		if mode == "plain" {
			if s.Selector != "" || s.From != "" {
				return fmt.Errorf("plain json_value uses the final response body")
			}
		} else if (s.Selector == "") == (s.From == "") || len(s.Selector) > 1024 ||
			(s.From != "" && !sources[s.From]) {
			return fmt.Errorf("browser json_value requires a selector or a saved response")
		}
	default:
		return fmt.Errorf("unknown result type")
	}
	return nil
}
func (o Operation) timeout() time.Duration {
	if o.OverallTimeoutMS > 0 {
		return time.Duration(o.OverallTimeoutMS) * time.Millisecond
	}
	return time.Duration(o.TimeoutMS) * time.Millisecond
}
func (r Request) body() []byte {
	var s string
	if json.Unmarshal(r.Body, &s) == nil {
		return []byte(s)
	}
	return r.Body
}

func emptyResponseStatus(status int) bool {
	return status == http.StatusNoContent || status == http.StatusResetContent
}
