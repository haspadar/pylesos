package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// A plan is deliberately a list, never a product of transport/header/route options.
type diagnosticPlan struct {
	HeaderSets map[string]map[string]string `json:"header_sets,omitempty"`
	StepSets   map[string][]Step            `json:"step_sets,omitempty"`
	Cases      []diagnosticCase             `json:"cases"`
}
type diagnosticCase struct {
	Name      string          `json:"name"`
	Transport string          `json:"transport"`
	HeaderSet string          `json:"header_set,omitempty"`
	StepSet   string          `json:"step_set,omitempty"`
	Operation Operation       `json:"operation"`
	Check     diagnosticCheck `json:"check"`
}
type diagnosticCheck struct {
	Status      int             `json:"status"`
	ContentType string          `json:"content_type,omitempty"`
	Contains    string          `json:"contains,omitempty"`
	Result      string          `json:"result,omitempty"`
	Equals      json.RawMessage `json:"equals,omitempty"`
	MinBytes    int             `json:"min_bytes,omitempty"`
}

func readDiagnosticPlan(input io.Reader) (diagnosticPlan, error) {
	data, err := io.ReadAll(io.LimitReader(input, maxInput+1))
	if err != nil || len(data) > maxInput {
		return diagnosticPlan{}, errors.New("не удалось прочитать план до 1 МиБ")
	}
	var plan diagnosticPlan
	if err := decodeDiagnosticJSON(data, &plan); err != nil {
		return plan, errors.New("некорректный JSON плана")
	}
	return plan, nil
}
func decodeDiagnosticJSON(data []byte, target any) error {
	decoder := json.NewDecoder(strings.NewReader(string(data)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return err
	}
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		return errors.New("ожидался один JSON документ")
	}
	return nil
}

func (p diagnosticPlan) prepare(routes proxyRoutes) ([]diagnosticCase, error) {
	return p.prepareWithDefaults(routes, shippedConfiguration().RequestDefaults)
}
func (p diagnosticPlan) prepareWithDefaults(routes proxyRoutes, defaults requestDefaults) ([]diagnosticCase, error) {
	if len(p.Cases) < 1 || len(p.Cases) > 16 {
		return nil, errors.New("план должен содержать 1..16 случаев")
	}
	names := map[string]bool{}
	cases := make([]diagnosticCase, 0, len(p.Cases))
	var address string
	for _, c := range p.Cases {
		if !validRouteName(c.Name) || names[c.Name] {
			return nil, errors.New("имена случаев должны быть уникальными: 1..64 букв, цифр, _ или -")
		}
		names[c.Name] = true
		prepared, err := p.prepareCase(c, routes, defaults)
		if err != nil {
			return nil, fmt.Errorf("случай %s: %w", c.Name, err)
		}
		target := prepared.Operation.Request.URL
		if address != "" && address != target {
			return nil, errors.New("все случаи плана должны проверять один URL")
		}
		address = target
		cases = append(cases, prepared)
	}
	return cases, nil
}
func (p diagnosticPlan) prepareCase(c diagnosticCase, routes proxyRoutes, defaults requestDefaults) (diagnosticCase, error) {
	// Round trip makes preparation independent from shared maps in the input plan.
	data, err := json.Marshal(c.Operation)
	if err != nil {
		return c, errors.New("некорректная операция")
	}
	var o Operation
	if err = json.Unmarshal(data, &o); err != nil {
		return c, errors.New("некорректная операция")
	}
	if o.Request == nil || o.Requests != nil {
		return c, errors.New("диагностика требует один request")
	}
	if c.HeaderSet != "" {
		headers, ok := p.HeaderSets[c.HeaderSet]
		if !ok {
			return c, errors.New("неизвестный header_set")
		}
		if len(o.Request.Headers) > 0 {
			return c, errors.New("header_set конфликтует с request.headers")
		}
		o.Request.Headers = headers
	}
	if c.StepSet != "" {
		steps, ok := p.StepSets[c.StepSet]
		if !ok {
			return c, errors.New("неизвестный step_set")
		}
		if len(o.Steps) > 0 {
			return c, errors.New("step_set конфликтует со steps")
		}
		o.Steps = steps
	}
	defaults.apply(&o)
	if err := o.validate(); err != nil {
		return c, errors.New("операция отклонена общей валидацией Operation")
	}
	if len(o.Request.Body) > 0 || o.Request.Cloudflare || o.RetryPolicy != nil || o.Retry.set && o.Retry.value {
		return c, errors.New("body, cloudflare и повторы запрещены")
	}
	if !safeDiagnosticMethod(o.Requests[0].Method) {
		return c, errors.New("разрешены только GET и HEAD")
	}
	for _, step := range o.Steps {
		if step.WaitForResponse != nil && !safeDiagnosticMethod(step.WaitForResponse.Method) {
			return c, errors.New("ожидание ответа требует GET или HEAD")
		}
	}
	// Only ordinary negotiation headers can be shared or exported. No credentials.
	seenHeaders := map[string]bool{}
	for name := range o.Request.Headers {
		canonical := http.CanonicalHeaderKey(name)
		if seenHeaders[canonical] {
			return c, errors.New("повторное имя заголовка")
		}
		seenHeaders[canonical] = true
		switch http.CanonicalHeaderKey(name) {
		case "Accept", "Accept-Language", "User-Agent":
		default:
			return c, errors.New("разрешены только Accept, Accept-Language и User-Agent")
		}
	}
	if sensitiveDiagnosticURL(o.Request.URL) {
		return c, errors.New("URL с credentials или секретными параметрами запрещён")
	}
	for _, s := range o.Steps {
		if s.WaitForResponse != nil && sensitiveDiagnosticURL(s.WaitForResponse.URL) {
			return c, errors.New("секретный URL ответа запрещён")
		}
	}
	if o.Proxy != "" && routes.endpoints[o.Proxy] == nil {
		return c, errors.New("proxy должен ссылаться на конкретный именованный выход, не пул")
	}
	switch c.Transport {
	case "plain", "curl":
		if o.Mode != "plain" {
			return c, errors.New("транспорт требует mode plain")
		}
	case "browser":
		if o.Mode != "browser" {
			return c, errors.New("транспорт требует mode browser")
		}
		if endpoint := routes.endpoints[o.Proxy]; endpoint != nil && endpoint.User != nil {
			return c, errors.New("браузер не поддерживает proxy credentials")
		}
	case "flaresolverr":
		if o.Mode != "plain" || o.Requests[0].Method != "GET" || o.Proxy != "" || len(o.Request.Headers) > 0 || o.Results != nil || o.BodyEncoding != "" || o.IdleTimeoutMS != 0 {
			return c, errors.New("решатель поддерживает только GET HTML на собственном маршруте без headers/results/encoding/idle")
		}
	default:
		return c, errors.New("неизвестный transport: plain, browser, curl или flaresolverr")
	}
	if c.Check.Status < 200 || c.Check.Status > 599 || c.Check.MinBytes < 0 {
		return c, errors.New("check требует status 200..599 и неотрицательный min_bytes")
	}
	if c.Check.Contains == "" && c.Check.ContentType == "" && c.Check.MinBytes == 0 && len(c.Check.Equals) == 0 {
		return c, errors.New("check требует проверку содержимого помимо status")
	}
	if len(c.Check.Equals) > 0 && (c.Check.Result == "" || o.Results[c.Check.Result].Type == "") {
		return c, errors.New("equals требует имя извлекаемого result")
	}
	if c.Check.Result != "" && len(c.Check.Equals) == 0 {
		return c, errors.New("result требует equals")
	}
	if o.Results != nil && (c.Check.Contains != "" || c.Check.MinBytes > 0) {
		return c, errors.New("для named results используйте equals, не проверку body")
	}
	o.Request.Method = o.Requests[0].Method
	if o.Mode == "plain" {
		o.Retry = optionalBool{set: true, value: false}
	}
	// Keep the wire shape valid: validate populated Requests internally.
	o.Requests = nil
	c.Operation = o
	return c, nil
}
func safeDiagnosticMethod(method string) bool { return method == "GET" || method == "HEAD" }
func sensitiveDiagnosticURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.User != nil {
		return true
	}
	for name := range u.Query() {
		lower := strings.ToLower(name)
		for _, part := range []string{"token", "secret", "password", "cookie", "session", "signature", "authorization", "api_key", "apikey", "access_key", "credential"} {
			if strings.Contains(lower, part) {
				return true
			}
		}
	}
	return false
}
func diagnosticURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	u.User = nil
	u.RawQuery = ""
	u.ForceQuery = false
	u.Fragment = ""
	u.RawFragment = ""
	return u.String()
}
