package main

import (
	"context"
	"errors"
	"net/url"
	"time"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
)

// Only this initial navigation loop may replay. Steps and extraction run later.
func navigateInitially(ctx context.Context, o Operation) (*documentWatcher, Result, error) {
	for attempt := 0; ; attempt++ {
		document, result, err := navigateOnce(ctx, o, attempt > 0)
		if err != nil || o.RetryPolicy == nil || attempt+1 >= o.RetryPolicy.Attempts ||
			len(result.Headers.Values("Cf-Mitigated")) != 0 || !policyFailure(o, result, nil) {
			return document, result, err
		}
		delay, allowed := policyDelay(*o.RetryPolicy, result, attempt, time.Now())
		at := time.Now().Add(delay)
		if deadline, ok := ctx.Deadline(); !allowed || (ok && !at.Before(deadline)) {
			return document, result, nil
		}
		if err := waitUntil(ctx, at); err != nil {
			return nil, Result{}, err
		}
		if lease, ok := ctx.Value(retryLeaseKey{}).(hostLease); ok {
			deadline, _ := ctx.Deadline()
			admitted, err := lease.waitBefore(ctx, deadline)
			if err != nil {
				return nil, Result{}, err
			}
			if !admitted {
				return document, result, nil
			}
		}
	}
}

func navigateOnce(ctx context.Context, o Operation, retry bool) (*documentWatcher, Result, error) {
	document, err := watchDocument(ctx)
	if err != nil {
		return nil, Result{}, err
	}
	navigationContext := ctx
	if o.AttemptTimeoutMS > 0 {
		var cancel context.CancelFunc
		navigationContext, cancel = context.WithTimeout(ctx, time.Duration(o.AttemptTimeoutMS)*time.Millisecond)
		defer cancel()
	}
	navigation, err := chromedp.RunResponse(navigationContext, chromedp.Navigate(o.Requests[0].URL))
	if err == nil && navigation == nil && retry {
		// A URL with a fragment may yield a same-document transition, without
		// an HTTP request. Reload it without stripping the original fragment.
		tree, treeErr := chromedp.Call(navigationContext, page.GetFrameTree, cdp.Empty{})
		if treeErr != nil {
			return nil, Result{}, treeErr
		}
		frame := tree.FrameTree.Frame
		if !sameNavigationURL(frame.URL+frame.URLFragment, o.Requests[0].URL) {
			return nil, Result{}, errors.New("initial navigation changed URL before retry")
		}
		navigation, err = chromedp.RunResponse(navigationContext, chromedp.Reload())
	}
	if navigationContext.Err() != nil {
		return nil, Result{}, navigationContext.Err()
	}
	if err != nil {
		// Chromium aborts a navigation whose response has no content.
		if result := document.emptyResult(); result.Status != 0 {
			return document, result, nil
		}
		return nil, Result{}, err
	}
	if navigation == nil {
		return nil, Result{}, errors.New("navigation returned no HTTP response")
	}
	return document, browserResponse(navigation), nil
}

func sameNavigationURL(actual, expected string) bool {
	left, leftErr := url.Parse(actual)
	right, rightErr := url.Parse(expected)
	if leftErr != nil || rightErr != nil {
		return false
	}
	if left.Path == "" {
		left.Path = "/"
	}
	if right.Path == "" {
		right.Path = "/"
	}
	return left.String() == right.String()
}
