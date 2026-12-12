package main

import (
	"context"
	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/target"
	"time"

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
	if err := diagnosticBrowserTargets(ctx, trace); err != nil {
		return err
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

// Pause and close new targets before they execute JavaScript. A popup, worker or
// out-of-process frame cannot inherit the original target's Fetch guard.
func diagnosticBrowserTargets(ctx context.Context, trace *diagnosticTrace) error {
	browser := chromedp.FromContext(ctx).Browser
	existing, err := cdp.Call(ctx, browser, target.GetTargets, target.GetTargetsParams{})
	if err != nil {
		return err
	}
	allowed := map[target.ID]bool{}
	for _, info := range existing.TargetInfos {
		allowed[info.TargetID] = true
	}
	if err := chromedp.ListenBrowser(ctx, func(event any) {
		attached, ok := event.(*target.EventAttachedToTarget)
		if !ok || allowed[attached.TargetInfo.TargetID] {
			return
		}
		trace.mu.Lock()
		trace.childTarget = true
		trace.mu.Unlock()
		go func() {
			_, _ = cdp.Call(ctx, browser, target.CloseTarget, target.CloseTargetParams{TargetID: attached.TargetInfo.TargetID})
		}()
	}); err != nil {
		return err
	}
	flatten := true
	if _, err := cdp.Call(ctx, browser, target.SetAutoAttach, target.SetAutoAttachParams{AutoAttach: true, WaitForDebuggerOnStart: true, Flatten: &flatten}); err != nil {
		return err
	}
	trace.browserCleanup = func() {
		cleanup, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_, _ = cdp.Call(cleanup, browser, target.SetAutoAttach, target.SetAutoAttachParams{AutoAttach: false, WaitForDebuggerOnStart: false, Flatten: &flatten})
	}
	return nil
}

func newDiagnosticBrowserFetcher(executable string) *BrowserFetcher {
	browser := browserWithOptions(executable, false, 1,
		chromedp.Flag("disable-background-networking", true),
		chromedp.Flag("disable-component-update", true),
		chromedp.Flag("disable-domain-reliability", true),
		chromedp.Flag("disable-component-extensions-with-background-pages", true),
		chromedp.Flag("no-pings", true),
		chromedp.Flag("disable-features", "Translate,BlinkGenPropertyTrees,MediaRouter,OptimizationHints,OptimizationHintsFetching,AutofillServerCommunication,CertificateTransparencyComponentUpdater"))
	// CDP auto-attachment creates extra sessions that chromedp does not own.
	// Raw library logs must not disclose URLs/headers; the report owns errors.
	browser.quiet = true
	return browser
}
