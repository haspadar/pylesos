package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

type diagnosticCurlTransport struct{ proxy *url.URL }

// Curl is only an HTTP exchange implementation: PlainFetcher still owns redirects,
// the operation cookie jar, size limits and JSON extraction.
func (t diagnosticCurlTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	var config strings.Builder
	option := func(key, value string) { config.WriteString(key + " = " + strconv.Quote(value) + "\n") }
	option("url", req.URL.String())
	option("request", req.Method)
	option("proxy", "")
	option("noproxy", "")
	if t.proxy != nil {
		option("proxy", t.proxy.String())
	}
	if req.Method == "HEAD" {
		config.WriteString("head\n")
	}
	for name, values := range req.Header {
		for _, value := range values {
			option("header", name+": "+value)
		}
	}
	command := exec.CommandContext(req.Context(), "curl", "--disable", "--silent", "--suppress-connect-headers", "--dump-header", "-", "--config", "-")
	command.Stdin = strings.NewReader(config.String())
	buffer := &diagnosticBuffer{limit: defaultPlainBase64Limit + (64 << 10)}
	command.Stdout = buffer
	command.Stderr = io.Discard
	if err := command.Run(); err != nil {
		return nil, errors.New("эталонный curl не завершил обмен")
	}
	reader := bufio.NewReader(bytes.NewReader(buffer.data))
	response, err := http.ReadResponse(reader, req)
	if err != nil {
		return nil, errors.New("некорректный HTTP-ответ curl")
	}
	// HEAD has no payload even though ReadResponse already honours req.Method.
	return response, nil
}

type diagnosticBuffer struct {
	data  []byte
	limit int
}

func (b *diagnosticBuffer) Write(p []byte) (int, error) {
	if len(p) > b.limit-len(b.data) {
		return 0, errors.New("ответ превышает лимит")
	}
	b.data = append(b.data, p...)
	return len(p), nil
}

func diagnosticSolverFetch(ctx context.Context, endpoint string, o Operation, trace *diagnosticTrace) (Result, error) {
	diagnosticPhase(ctx, "solver")
	timeout := o.timeout()
	if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) < timeout {
		timeout = time.Until(deadline)
	}
	data, err := json.Marshal(solverRequest{Cmd: "request.get", URL: o.Request.URL, MaxTimeout: max(1, int(timeout/time.Millisecond))})
	if err != nil {
		return Result{}, err
	}
	request, err := http.NewRequestWithContext(ctx, "POST", strings.TrimRight(endpoint, "/")+"/v1", bytes.NewReader(data))
	if err != nil {
		return Result{}, err
	}
	request.Header.Set("Content-Type", "application/json")
	defaultTransport, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		return Result{}, errors.New("стандартный HTTP-транспорт недоступен")
	}
	transport := defaultTransport.Clone()
	transport.Proxy = nil
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	response, err := client.Do(request)
	if err != nil {
		return Result{}, err
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != 200 {
		return Result{}, fmt.Errorf("решатель вернул HTTP %d", response.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(response.Body, maxSolverResponse+1))
	if err != nil || len(raw) > maxSolverResponse {
		return Result{}, errors.New("ответ решателя превышает лимит или не прочитан")
	}
	var answer struct {
		Status   string `json:"status"`
		Solution struct {
			Status    int               `json:"status"`
			URL       string            `json:"url"`
			Response  string            `json:"response"`
			UserAgent string            `json:"userAgent"`
			Headers   map[string]string `json:"headers"`
		} `json:"solution"`
	}
	if err := json.Unmarshal(raw, &answer); err != nil || answer.Status != "ok" || answer.Solution.Status < 200 || answer.Solution.Status > 599 {
		return Result{}, errors.New("некорректный ответ решателя")
	}
	headers := make(http.Header)
	for name, value := range answer.Solution.Headers {
		headers.Set(name, value)
	}
	trace.response(o.Request.URL, answer.Solution.Status, headers)
	trace.challenge(answer.Solution.Response)
	if answer.Solution.URL != "" && !diagnosticLoopback(answer.Solution.URL) {
		return Result{}, errors.New("решатель вернул внешний конечный URL контрольного стенда")
	}
	// The solver's actual UA is deliberately not reused or exported. It may return
	// cookies and a rendered document rather than the original response bytes.
	return Result{Status: answer.Solution.Status, Headers: headers, Body: answer.Solution.Response}, nil
}
