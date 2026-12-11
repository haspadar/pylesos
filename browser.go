package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
)

var errBrowserBusy = errors.New("browser is busy")

type BrowserFetcher struct {
	allocator context.Context
	close     context.CancelFunc
	slot      chan struct{}
	browser   context.Context
	stop      context.CancelFunc
}

func NewBrowserFetcher(executable string, headed bool) *BrowserFetcher {
	options := append([]chromedp.ExecAllocatorOption(nil), chromedp.DefaultExecAllocatorOptions[:]...)
	if headed {
		options = append(options, chromedp.Flag("headless", false))
	}
	if executable != "" {
		options = append(options, chromedp.ExecPath(executable))
	}
	allocator, closeAllocator := chromedp.NewExecAllocator(context.Background(), options...)
	return &BrowserFetcher{allocator: allocator, close: closeAllocator, slot: make(chan struct{}, 1)}
}

func (f *BrowserFetcher) Close() {
	f.close()
}

func (f *BrowserFetcher) Fetch(ctx context.Context, operation Operation) (Result, error) {
	select {
	case f.slot <- struct{}{}:
		defer func() { <-f.slot }()
	default:
		return Result{}, errBrowserBusy
	}
	if err := f.start(ctx); err != nil {
		return Result{}, err
	}

	tab, closeTab := chromedp.NewContext(f.browser, chromedp.WithNewBrowserContext())
	defer closeTab()
	work, cancel := context.WithCancel(tab)
	defer cancel()
	stopCancellation := context.AfterFunc(ctx, cancel)
	defer stopCancellation()

	return browse(work, operation)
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

	browser, stop := chromedp.NewContext(f.allocator)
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

	selected, err := runBrowserSteps(ctx, operation.Steps, operation.Result.From)
	if err != nil {
		return Result{}, err
	}
	if operation.Result.Type == "response_body" {
		return selected, nil
	}
	return readPage(ctx, document.latest(result), operation.Result)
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
	if emptyDocumentStatus(int(received.Response.Status)) {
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

func emptyDocumentStatus(status int) bool {
	return status == http.StatusNoContent || status == http.StatusResetContent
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
		extra[name] = value
	}
	_, err = chromedp.Call(ctx, network.SetExtraHTTPHeaders, network.SetExtraHTTPHeadersParams{Headers: extra})
	return err
}

func runBrowserSteps(ctx context.Context, steps []Step, from string) (Result, error) {
	var selected Result
	for index, step := range steps {
		result, err := runBrowserStep(ctx, step, from)
		if err != nil {
			return Result{}, fmt.Errorf("step %d (%s): %w", index+1, step.Action, err)
		}
		if step.WaitForResponse != nil && step.WaitForResponse.SaveAs == from {
			selected = result
		}
	}
	return selected, nil
}

func runBrowserStep(ctx context.Context, step Step, from string) (Result, error) {
	selector := chromedp.CSS(step.Selector)
	if step.Action == "wait_for" {
		return Result{}, chromedp.Do(ctx, chromedp.WaitVisible(selector))
	}
	if step.WaitForResponse == nil {
		return Result{}, chromedp.Do(ctx, chromedp.Click(selector))
	}
	return clickAndWait(ctx, selector, *step.WaitForResponse, step.WaitForResponse.SaveAs == from)
}

func readPage(ctx context.Context, result Result, selection ResultSelection) (Result, error) {
	var err error
	if selection.Type == "text" {
		result.Body, err = chromedp.Run(ctx, chromedp.Text(chromedp.CSS(selection.Selector)))
	} else {
		result.Body, err = chromedp.Run(ctx, chromedp.OuterHTML(chromedp.CSS("html")))
	}
	if err != nil {
		return Result{}, err
	}
	if len(result.Body) > maxOutput {
		return Result{}, fmt.Errorf("response exceeds %d bytes", maxOutput)
	}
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
