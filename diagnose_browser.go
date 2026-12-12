package main

import (
	"context"

	"github.com/chromedp/cdproto/fetch"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/chromedp"
)

// Diagnostic instrumentation is opt-in through context, never part of Operation.
func diagnosticBrowser(ctx context.Context) error {
	trace := diagnosticFrom(ctx)
	if trace == nil {
		return nil
	}
	err := chromedp.Listen(ctx, func(event any) {
		switch e := event.(type) {
		case *network.EventRequestWillBeSent:
			if e.Type == network.ResourceTypeDocument && e.RedirectResponse != nil {
				result := browserResponse(e.RedirectResponse)
				trace.response(e.RedirectResponse.URL, result.Status, result.Headers)
			}
		case *network.EventResponseReceived:
			result := browserResponse(e.Response)
			if e.Type == network.ResourceTypeDocument {
				trace.response(e.Response.URL, result.Status, result.Headers)
			} else if result.Status == 401 || result.Status == 403 || result.Headers.Get("Cf-Mitigated") == "challenge" {
				trace.response(e.Response.URL, result.Status, result.Headers)
			}
		case *fetch.EventRequestPaused:
			// CDP listeners must not synchronously call CDP. Work is bounded by the tab
			// context; closeTab cancels outstanding calls before Fetch returns.
			go func() {
				if !safeDiagnosticMethod(e.Request.Method) || trace.stopped() {
					trace.mu.Lock()
					if !safeDiagnosticMethod(e.Request.Method) {
						trace.unsafe = true
					}
					trace.mu.Unlock()
					_, _ = chromedp.Call(ctx, fetch.FailRequest, fetch.FailRequestParams{RequestID: e.RequestID, ErrorReason: network.ErrorReasonBlockedByClient})
				} else {
					_, _ = chromedp.Call(ctx, fetch.ContinueRequest, fetch.ContinueRequestParams{RequestID: e.RequestID})
				}
			}()
		}
	})
	if err != nil {
		return err
	}
	_, err = chromedp.Call(ctx, fetch.Enable, fetch.EnableParams{Patterns: []*fetch.RequestPattern{{URLPattern: "*", RequestStage: fetch.RequestStageRequest}}})
	return err
}

func diagnosticBrowserPage(ctx context.Context, result Result) error {
	trace := diagnosticFrom(ctx)
	if trace == nil {
		return nil
	}
	diagnosticPhase(ctx, "challenge_check")
	page, err := readPage(ctx, result, ResultSelection{})
	if err != nil {
		return err
	}
	if trace.challenge(page.Body) {
		return errDiagnosticRefusal
	}
	if trace.stopped() {
		return errDiagnosticUnsafe
	}
	return nil
}

func diagnosticBrowserContext(work, caller context.Context) context.Context {
	if trace := diagnosticFrom(caller); trace != nil {
		return context.WithValue(work, diagnosticKey{}, trace)
	}
	return work
}
