package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"time"
)

type FetchHandler struct {
	Plain   Fetcher
	Browser Fetcher
}

func (h *FetchHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	if r.URL.Path != "/fetch" {
		writeError(w, http.StatusNotFound, "not found")
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		writeError(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || media != "application/json" {
		writeError(w, http.StatusUnsupportedMediaType, "application/json required")
		return
	}

	operation, err := decodeOperation(http.MaxBytesReader(w, r.Body, maxInput))
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeError(w, http.StatusRequestEntityTooLarge, "request too large")
		} else {
			writeError(w, http.StatusBadRequest, err.Error())
		}
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), operation.timeout())
	defer cancel()
	fetcher := h.Plain
	if operation.Mode == "browser" {
		fetcher = h.Browser
	}
	result, err := fetcher.Fetch(ctx, operation)
	if err != nil {
		writeError(w, fetchErrorStatus(ctx, err), err.Error())
		return
	}
	if result.Results != nil {
		writeJSON(w, struct {
			Status  int                        `json:"status"`
			Headers http.Header                `json:"headers"`
			Results map[string]json.RawMessage `json:"results"`
		}{result.Status, result.Headers, result.Results})
		return
	}
	writeJSON(w, result)
}

func decodeOperation(body io.Reader) (Operation, error) {
	decoder := json.NewDecoder(body)
	decoder.DisallowUnknownFields()
	var operation Operation
	if err := decoder.Decode(&operation); err != nil {
		return Operation{}, fmt.Errorf("invalid JSON document: %w", err)
	}
	var extra any
	switch err := decoder.Decode(&extra); {
	case err == nil:
		return Operation{}, errors.New("expected one JSON document")
	case !errors.Is(err, io.EOF):
		return Operation{}, fmt.Errorf("invalid JSON document: %w", err)
	}
	if err := operation.validate(); err != nil {
		return Operation{}, err
	}
	return operation, nil
}

func fetchErrorStatus(ctx context.Context, err error) int {
	switch {
	case errors.Is(err, errBrowserBusy), errors.Is(err, errHostBusy), errors.Is(err, errCircuitOpen):
		return http.StatusServiceUnavailable
	case errors.Is(ctx.Err(), context.DeadlineExceeded), errors.Is(err, context.DeadlineExceeded):
		return http.StatusGatewayTimeout
	default:
		return http.StatusBadGateway
	}
}

func writeError(w http.ResponseWriter, status int, message string) {
	w.WriteHeader(status)
	writeJSON(w, struct {
		Error string `json:"error"`
	}{message})
}

func writeJSON(w http.ResponseWriter, value any) {
	// A disconnected client cannot receive a second response.
	_ = json.NewEncoder(w).Encode(value)
}

type solverConfig struct {
	baseURL  string
	timeout  time.Duration
	attempts int
	backoff  time.Duration
}

func serve(ctx context.Context, address string, solver solverConfig, headed, allowWildcard bool, hostConcurrency, plainBase64Limit int) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return err
	}
	ip := net.ParseIP(host)
	if host != "localhost" && (ip == nil || (ip.IsUnspecified() && !allowWildcard)) {
		return errors.New("addr must name a loopback or explicit trusted interface IP")
	}
	defaultTransport, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		return errors.New("HTTP transport cannot be cloned")
	}
	transport := defaultTransport.Clone()
	defer transport.CloseIdleConnections()
	browser := NewBrowserFetcher("", headed)
	defer browser.Close()

	policy := &hostPolicy{hosts: make(map[string]*hostState), concurrency: hostConcurrency}
	plainHTTP := &PlainFetcher{Transport: transport, Base64Limit: plainBase64Limit}
	inner := Fetcher(plainHTTP)
	if solver.baseURL != "" {
		solverImpl := newFlareSolverr(solver.baseURL, solver.timeout)
		inner = &cloudflaredFetcher{solver: newCachedPass(newRetryingSolver(solverImpl, solver.attempts, solver.backoff)), next: plainHTTP}
	}
	plain := hostLimitedFetcher{next: retryFetcher{next: inner}, policy: policy}
	handler := &FetchHandler{
		Plain:   plain,
		Browser: hostLimitedFetcher{next: browser, policy: policy},
	}
	server := &http.Server{
		Addr:              address,
		Handler:           handler,
		BaseContext:       func(net.Listener) context.Context { return ctx },
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      305 * time.Second,
		IdleTimeout:       30 * time.Second,
		MaxHeaderBytes:    32 << 10,
	}
	stopped := make(chan error, 1)
	go func() { stopped <- server.ListenAndServe() }()
	select {
	case err := <-stopped:
		return err
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := server.Shutdown(shutdown); err != nil {
			return errors.Join(err, server.Close())
		}
		if err := <-stopped; !errors.Is(err, http.ErrServerClosed) {
			return err
		}
		return nil
	}
}
