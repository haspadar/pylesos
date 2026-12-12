package main

import (
	"context"
	"errors"
	"sync"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
)

func initialResponse(ctx context.Context, o Operation, reload bool) (*network.Response, error) {
	if o.WaitUntil != "domcontentloaded" {
		if reload {
			return chromedp.RunResponse(ctx, chromedp.Reload())
		}
		return chromedp.RunResponse(ctx, chromedp.Navigate(o.Requests[0].URL))
	}
	return domContentResponse(ctx, o.Requests[0].URL, reload)
}

// Register before sending the command. Events may precede the command reply.
func domContentResponse(ctx context.Context, address string, reload bool) (*network.Response, error) {
	tree, err := chromedp.Call(ctx, page.GetFrameTree, cdp.Empty{})
	if err != nil {
		return nil, err
	}
	frame := tree.FrameTree.Frame
	w := &readinessWatcher{frame: frame.ID, previous: frame.LoaderID, done: make(chan struct{})}
	listen, cancel := context.WithCancel(ctx)
	defer cancel()
	if err := chromedp.Listen(listen, w.observe); err != nil {
		return nil, err
	}
	if reload {
		_, err = chromedp.Call(ctx, page.Reload, page.ReloadParams{LoaderID: frame.LoaderID})
	} else {
		var reply page.NavigateResult
		reply, err = chromedp.Call(ctx, page.Navigate, page.NavigateParams{URL: address})
		if err == nil && reply.ErrorText != "" {
			err = &chromedp.LoadError{ErrorText: reply.ErrorText}
		}
		if err == nil && reply.LoaderID == "" {
			return nil, nil // Same-document retry is handled by the caller.
		}
		if err == nil {
			err = w.selectLoader(reply.LoaderID)
		}
	}
	if err != nil {
		return nil, err
	}
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-w.done:
		w.mu.Lock()
		defer w.mu.Unlock()
		return w.response, w.err
	}
}

// Track only main-frame documents, never subresources or a previous loader.
// For reload the first new document request supplies the loader ID; Navigate
// additionally confirms it with the command reply before returning a result.
type readinessWatcher struct {
	mu       sync.Mutex
	frame    cdp.FrameID
	previous cdp.LoaderID
	loader   cdp.LoaderID
	request  network.RequestID
	response *network.Response
	ready    bool
	err      error
	done     chan struct{}
	finished bool
}

func (w *readinessWatcher) selectLoader(loader cdp.LoaderID) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.loader != "" && w.loader != loader {
		return errors.New("initial navigation loader changed")
	}
	w.loader = loader
	return nil
}

func (w *readinessWatcher) observe(event any) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.finished {
		return
	}
	switch e := event.(type) {
	case *network.EventRequestWillBeSent:
		if e.FrameID == w.frame && e.Type == network.ResourceTypeDocument && e.LoaderID != w.previous {
			if w.loader == "" {
				w.loader = e.LoaderID
			}
			if e.LoaderID == w.loader {
				w.request = e.RequestID
			}
		}
	case *network.EventResponseReceived:
		if e.FrameID == w.frame && e.Type == network.ResourceTypeDocument && e.LoaderID == w.loader && w.loader != "" {
			w.response = e.Response
		}
	case *page.EventLifecycleEvent:
		if e.FrameID == w.frame && e.LoaderID == w.loader && w.loader != "" && e.Name == "DOMContentLoaded" {
			w.ready = true
		}
	case *network.EventLoadingFailed:
		if w.request != "" && e.RequestID == w.request {
			w.err = &chromedp.LoadError{ErrorText: e.ErrorText}
		}
	}
	if w.err != nil || (w.ready && w.response != nil) {
		w.finished = true
		close(w.done)
	}
}
