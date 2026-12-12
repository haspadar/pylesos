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
	command := exec.CommandContext(req.Context(), "curl", "--disable", "--silent", "--raw", "--suppress-connect-headers", "--dump-header", "-", "--config", "-")
	command.Stdin = strings.NewReader(config.String())
	pipe, err := command.StdoutPipe()
	if err != nil {
		return nil, errors.New("не удалось открыть вывод curl")
	}
	if err := command.Start(); err != nil {
		_ = pipe.Close()
		return nil, errors.New("эталонный curl не запущен")
	}
	reader := bufio.NewReader(io.LimitReader(pipe, int64(defaultPlainBase64Limit)+(64<<10)))
	for i := 0; i < 16; i++ {
		// curl's HTTP/2 and HTTP/3 dump uses "HTTP/2" / "HTTP/3".
		// net/http's HTTP message parser requires the equivalent dotted version.
		line, readErr := reader.ReadString('\n')
		if readErr != nil {
			_ = pipe.Close()
			_ = command.Process.Kill()
			_ = command.Wait()
			return nil, errors.New("заголовки curl не прочитаны")
		}
		if strings.HasPrefix(line, "HTTP/2 ") {
			line = "HTTP/2.0 " + strings.TrimPrefix(line, "HTTP/2 ")
		}
		if strings.HasPrefix(line, "HTTP/3 ") {
			line = "HTTP/3.0 " + strings.TrimPrefix(line, "HTTP/3 ")
		}
		reader = bufio.NewReader(io.MultiReader(strings.NewReader(line), reader))
		response, err := http.ReadResponse(reader, req)
		if err != nil {
			_ = pipe.Close()
			_ = command.Process.Kill()
			_ = command.Wait()
			return nil, errors.New("некорректный HTTP-ответ curl")
		}
		if response.StatusCode >= 100 && response.StatusCode < 200 {
			_ = response.Body.Close()
			continue
		}
		response.Body = &diagnosticCurlBody{ReadCloser: response.Body, pipe: pipe, command: command}
		return response, nil
	}
	_ = pipe.Close()
	_ = command.Process.Kill()
	_ = command.Wait()
	return nil, errors.New("слишком много промежуточных ответов curl")
}

type diagnosticCurlBody struct {
	io.ReadCloser
	pipe    io.ReadCloser
	command *exec.Cmd
	eof     bool
}

func (b *diagnosticCurlBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if errors.Is(err, io.EOF) {
		b.eof = true
	}
	return n, err
}
func (b *diagnosticCurlBody) Close() error {
	closeErr := b.ReadCloser.Close()
	_ = b.pipe.Close()
	if !b.eof {
		_ = b.command.Process.Kill()
	}
	waitErr := b.command.Wait()
	if closeErr != nil {
		return closeErr
	}
	if b.eof && waitErr != nil {
		return errors.New("эталонный curl не завершил обмен")
	}
	return nil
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
