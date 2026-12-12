package main

import (
	"context"
	"errors"
	"net/url"
	"slices"
	"sync"
	"time"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
)

// Only this initial navigation loop may replay. Steps and extraction run later.
func navigateInitially(ctx context.Context, o Operation) (*documentWatcher, Result, error) {
	allowErrors := true
	for attempt := 0; ; attempt++ {
		document, result, err := navigateOnce(ctx, o, attempt > 0)
		if ctx.Err() != nil {
			return nil, Result{}, ctx.Err()
		}
		var failure *initialNavigationError
		errorRetry := allowErrors && errors.As(err, &failure) && failure.retryable
		if result.Status != 0 {
			allowErrors = false
		}
		if (err != nil && !errorRetry) || o.RetryPolicy == nil || attempt+1 >= o.RetryPolicy.Attempts ||
			len(result.Headers.Values("Cf-Mitigated")) != 0 || (!errorRetry && !policyFailure(o, result, nil)) {
			return document, result, err
		}
		delay, allowed := policyDelay(*o.RetryPolicy, result, attempt, time.Now())
		at := time.Now().Add(delay)
		if deadline, ok := ctx.Deadline(); !allowed || (ok && !at.Before(deadline)) {
			return document, result, err
		}
		if err := waitUntil(ctx, at); err != nil {
			return nil, Result{}, err
		}
		if lease, ok := ctx.Value(retryLeaseKey{}).(hostLease); ok {
			deadline, _ := ctx.Deadline()
			admitted, waitErr := lease.waitBefore(ctx, deadline)
			if waitErr != nil {
				return nil, Result{}, waitErr
			}
			if !admitted {
				return document, result, err
			}
		}
	}
}

func navigateOnce(ctx context.Context, o Operation, retry bool) (*documentWatcher, Result, error) {
	document, err := watchDocument(ctx)
	if err != nil {
		return nil, Result{}, err
	}
	// Each attempt owns its listener; cancel it before starting the next one.
	listenContext, stopListener := context.WithCancel(ctx)
	defer stopListener()
	state := &initialNavigationState{frame: document.frame, url: o.Requests[0].URL, stopped: make(chan struct{})}
	if err := chromedp.Listen(listenContext, state.observe); err != nil {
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
		err = navigationContext.Err()
	}
	if err != nil && ctx.Err() == nil && o.RetryPolicy != nil && browserErrorSelected(o.RetryPolicy, err) && state.hasRequest() {
		// A LoadError has already ended the request. A context timeout must
		// explicitly stop loading and observe the request's terminal event.
		stopped := true
		if errors.Is(err, context.DeadlineExceeded) {
			_, stopErr := chromedp.Call(ctx, page.StopLoading, cdp.Empty{})
			stopped = stopErr == nil
		}
		if stopped {
			select {
			case <-state.stopped:
				if state.safe() {
					return nil, Result{}, &initialNavigationError{cause: err, retryable: true}
				}
			case <-ctx.Done():
				return nil, Result{}, ctx.Err()
			}
		}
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

// Only known pre-response failures qualify; arbitrary CDP errors never do.
type initialNavigationError struct {
	cause     error
	retryable bool
}

func (e *initialNavigationError) Error() string { return e.cause.Error() }
func (e *initialNavigationError) Unwrap() error { return e.cause }

func browserErrorSelected(p *RetryPolicy, err error) bool {
	if errors.Is(err, context.Canceled) {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return slices.Contains(p.Errors, "timeout")
	}
	var load *chromedp.LoadError
	if !errors.As(err, &load) {
		return false
	}
	switch load.ErrorText {
	case "net::ERR_TIMED_OUT", "net::ERR_CONNECTION_TIMED_OUT":
		return slices.Contains(p.Errors, "timeout")
	case "net::ERR_CONNECTION_RESET", "net::ERR_CONNECTION_CLOSED", "net::ERR_CONNECTION_REFUSED", "net::ERR_EMPTY_RESPONSE":
		return slices.Contains(p.Errors, "transport")
	}
	return false
}

type initialNavigationState struct {
	mu       sync.Mutex
	frame    cdp.FrameID
	url      string
	request  network.RequestID
	requests int
	unsafe   bool
	stopped  chan struct{}
	stopOnce sync.Once
}

func (s *initialNavigationState) observe(event any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch e := event.(type) {
	case *network.EventRequestWillBeSent:
		if e.FrameID == s.frame && e.Type == network.ResourceTypeDocument {
			s.requests++
			s.request = e.RequestID
			if e.RedirectResponse != nil || e.Request.Method != "GET" || !sameNavigationURL(e.Request.URL, s.url) {
				s.unsafe = true
			}
		}
	case *network.EventResponseReceived:
		if e.FrameID == s.frame && e.Type == network.ResourceTypeDocument {
			s.unsafe = true
		}
	case *network.EventResponseReceivedExtraInfo:
		if s.request != "" && e.RequestID == s.request {
			s.unsafe = true
		}
	case *page.EventFrameNavigated:
		if e.Frame.ID == s.frame && e.Frame.URL != "chrome-error://chromewebdata/" {
			s.unsafe = true
		}
	case *page.EventNavigatedWithinDocument:
		if e.FrameID == s.frame {
			s.unsafe = true
		}
	case *network.EventLoadingFailed:
		if e.RequestID == s.request {
			s.stopOnce.Do(func() { close(s.stopped) })
		}
	case *network.EventLoadingFinished:
		if e.RequestID == s.request {
			s.stopOnce.Do(func() { close(s.stopped) })
		}
	}
}
func (s *initialNavigationState) hasRequest() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.requests > 0
}
func (s *initialNavigationState) safe() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.requests == 1 && !s.unsafe
}
