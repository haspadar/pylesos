package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/cdproto/target"
	"github.com/chromedp/chromedp"
)

var errBrowserBusy = errors.New("browser is busy")

type BrowserFetcher struct {
	quiet     bool
	allocator context.Context
	close     context.CancelFunc
	slot      chan struct{}
	startup   chan struct{}
	browser   context.Context
	stop      context.CancelFunc
}

func NewBrowserFetcher(executable string, headed bool) *BrowserFetcher {
	return newBrowserFetcher(executable, headed, 1)
}

func newBrowserFetcher(executable string, headed bool, concurrency int) *BrowserFetcher {
	return browserWithOptions(executable, headed, concurrency)
}

func browserWithOptions(executable string, headed bool, concurrency int, extra ...chromedp.ExecAllocatorOption) *BrowserFetcher {
	options := append([]chromedp.ExecAllocatorOption(nil), chromedp.DefaultExecAllocatorOptions[:]...)
	if headed {
		options = append(options, chromedp.Flag("headless", false))
	}
	if executable != "" {
		options = append(options, chromedp.ExecPath(executable))
	}
	options = append(options, extra...)
	allocator, closeAllocator := chromedp.NewExecAllocator(context.Background(), options...)
	return &BrowserFetcher{allocator: allocator, close: closeAllocator, slot: make(chan struct{}, concurrency), startup: make(chan struct{}, 1)}
}

func (f *BrowserFetcher) Close() {
	f.close()
}

func (f *BrowserFetcher) Fetch(ctx context.Context, operation Operation) (Result, error) {
	return f.fetch(ctx, operation, "")
}

func (f *BrowserFetcher) fetch(ctx context.Context, operation Operation, proxy string) (Result, error) {
	select {
	case f.slot <- struct{}{}:
		defer func() { <-f.slot }()
	default:
		return Result{}, errBrowserBusy
	}
	browser, err := f.browserContext(ctx)
	if err != nil {
		return Result{}, err
	}

	tab, closeTab := chromedp.NewContext(browser, chromedp.WithNewBrowserContext(func(params *target.CreateBrowserContextParams) {
		if proxy != "" {
			params.ProxyServer = proxy
			params.ProxyBypassList = "<-loopback>"
		}
	}))
	defer closeTab()
	work, cancel := context.WithCancel(tab)
	defer cancel()
	stopCancellation := context.AfterFunc(ctx, cancel)
	defer stopCancellation()

	return browse(diagnosticBrowserContext(work, ctx), operation)
}

func (f *BrowserFetcher) browserContext(ctx context.Context) (context.Context, error) {
	select {
	case f.startup <- struct{}{}:
		defer func() { <-f.startup }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if err := f.start(ctx); err != nil {
		return nil, err
	}
	return f.browser, nil
}

type browserProxyFetcher struct {
	browser *BrowserFetcher
	proxy   string
}

func (f browserProxyFetcher) Fetch(ctx context.Context, operation Operation) (Result, error) {
	return f.browser.fetch(ctx, operation, f.proxy)
}

func (f *BrowserFetcher) start(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if f.browser != nil {
		select {
		case <-chromedp.FromContext(f.browser).Browser.LostConnection:
			f.stop()
			f.browser = nil
		default:
			return nil
		}
	}

	var options []chromedp.ContextOption
	if f.quiet {
		options = append(options, chromedp.WithErrorf(func(string, ...any) {}), chromedp.WithLogf(func(string, ...any) {}))
	}
	browser, stop := chromedp.NewContext(f.allocator, options...)
	cancelStart := context.AfterFunc(ctx, stop)
	err := chromedp.Do(browser)
	cancelStart()
	if err != nil {
		stop()
		return fmt.Errorf("start browser: %w", err)
	}
	if err := ctx.Err(); err != nil {
		stop()
		return err
	}
	f.browser, f.stop = browser, stop
	return nil
}

func browse(ctx context.Context, operation Operation) (Result, error) {
	request := operation.Requests[0]
	if err := enableNetwork(ctx, request.Headers); err != nil {
		return Result{}, err
	}
	if err := diagnosticBrowser(ctx); err != nil {
		return Result{}, err
	}
	diagnosticPhase(ctx, "navigation")
	document, err := watchDocument(ctx)
	if err != nil {
		return Result{}, err
	}
	navigation, err := chromedp.RunResponse(ctx, chromedp.Navigate(request.URL))
	if err != nil {
		// Chromium aborts the new document when a navigation has no content.
		result := document.emptyResult()
		if result.Status != 0 {
			return result, nil
		}
		return Result{}, err
	}
	if navigation == nil {
		return Result{}, errors.New("navigation returned no HTTP response")
	}
	result := browserResponse(navigation)
	if result.Status >= http.StatusBadRequest || result.Headers.Get("Cf-Mitigated") == "challenge" {
		return readPage(ctx, result, ResultSelection{})
	}

	if err := diagnosticBrowserPage(ctx, result); err != nil {
		return result, err
	}
	diagnosticPhase(ctx, "steps")
	selection := operation.singleResult()
	sources := make(map[string]Result)
	if selection.From != "" {
		sources[selection.From] = Result{}
	}
	for _, named := range operation.Results {
		if named.From != "" {
			sources[named.From] = Result{}
		}
	}
	if err := runBrowserSteps(ctx, operation.Steps, sources); err != nil {
		return Result{}, err
	}
	if selection.Type == "response_body" {
		diagnosticPhase(ctx, "extraction")
		return sources[selection.From], nil
	}
	diagnosticPhase(ctx, "extraction")
	result = document.latest(result)
	if operation.Results != nil {
		return readBrowserNamedResults(ctx, result, operation.Results, sources)
	}
	return readPage(ctx, result, selection)
}

type documentWatcher struct {
	frame    cdp.FrameID
	mu       sync.Mutex
	response *network.Response
	empty    *network.Response
}

func watchDocument(ctx context.Context) (*documentWatcher, error) {
	frameTree, err := chromedp.Call(ctx, page.GetFrameTree, cdp.Empty{})
	if err != nil {
		return nil, err
	}
	watcher := &documentWatcher{frame: frameTree.FrameTree.Frame.ID}
	return watcher, chromedp.Listen(ctx, watcher.observe)
}

func (w *documentWatcher) observe(event any) {
	received, ok := event.(*network.EventResponseReceived)
	if !ok || received.FrameID != w.frame || received.Type != network.ResourceTypeDocument {
		return
	}
	w.mu.Lock()
	if emptyResponseStatus(int(received.Response.Status)) {
		w.empty = received.Response
	} else {
		w.response = received.Response
		w.empty = nil
	}
	w.mu.Unlock()
}

func (w *documentWatcher) emptyResult() Result {
	w.mu.Lock()
	response := w.empty
	w.mu.Unlock()
	if response == nil {
		return Result{}
	}
	return browserResponse(response)
}

func (w *documentWatcher) latest(fallback Result) Result {
	w.mu.Lock()
	response := w.response
	w.mu.Unlock()
	if response == nil {
		return fallback
	}
	return browserResponse(response)
}

func enableNetwork(ctx context.Context, headers map[string]string) error {
	buffer := int64(maxOutput)
	totalBuffer := buffer * 2
	_, err := chromedp.Call(ctx, network.Enable, network.EnableParams{
		MaxResourceBufferSize: &buffer,
		MaxTotalBufferSize:    &totalBuffer,
	})
	if err != nil || len(headers) == 0 {
		return err
	}
	extra := make(network.Headers, len(headers))
	for name, value := range headers {
		if strings.EqualFold(name, "User-Agent") {
			if _, err := chromedp.Call(ctx, emulation.SetUserAgentOverride, emulation.SetUserAgentOverrideParams{UserAgent: value}); err != nil {
				return err
			}
			continue
		}
		extra[name] = value
	}
	_, err = chromedp.Call(ctx, network.SetExtraHTTPHeaders, network.SetExtraHTTPHeadersParams{Headers: extra})
	return err
}

func runBrowserSteps(ctx context.Context, steps []Step, sources map[string]Result) error {
	capturedBytes := 0
	for index, step := range steps {
		result, err := runBrowserStep(ctx, step, sources)
		if err != nil {
			return fmt.Errorf("step %d (%s): %w", index+1, step.Action, err)
		}
		if step.WaitForResponse != nil {
			name := step.WaitForResponse.SaveAs
			if _, selected := sources[name]; selected {
				capturedBytes += len(result.Body)
				if capturedBytes > maxOutput {
					return fmt.Errorf("captured responses exceed %d bytes", maxOutput)
				}
				sources[name] = result
			}
		}
	}
	return nil
}

func runBrowserStep(ctx context.Context, step Step, sources map[string]Result) (Result, error) {
	selector := chromedp.CSS(step.Selector)
	if step.Action == "wait_for" {
		return Result{}, chromedp.Do(ctx, chromedp.WaitVisible(selector))
	}
	if step.WaitForResponse == nil {
		return Result{}, chromedp.Do(ctx, chromedp.Click(selector))
	}
	_, selected := sources[step.WaitForResponse.SaveAs]
	return clickAndWait(ctx, selector, *step.WaitForResponse, selected)
}

func readPage(ctx context.Context, result Result, selection ResultSelection) (Result, error) {
	selector := "html"
	if selection.Type == "text" {
		selector = selection.Selector
	}
	body, err := readBrowserNode(ctx, selector, selection.Type, maxOutput)
	if err != nil {
		return Result{}, err
	}
	result.Body = body
	return result, nil
}

func browserResponse(response *network.Response) Result {
	headers := make(http.Header, len(response.Headers))
	for name, value := range response.Headers {
		for item := range strings.SplitSeq(fmt.Sprint(value), "\n") {
			headers.Add(name, item)
		}
	}
	return Result{Status: int(response.Status), Headers: headers, upstreamURL: response.URL}
}
