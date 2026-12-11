package main

import (
	"context"
	"errors"
	"fmt"

	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/chromedp"
)

type completedResponse struct {
	id       network.RequestID
	response *network.Response
	err      error
}

func clickAndWait(ctx context.Context, selector chromedp.CSS, match ResponseMatch, capture bool) (Result, error) {
	listenerContext, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan completedResponse, 1)
	watch := responseWatcher{match: match, done: done}
	if err := chromedp.Listen(listenerContext, watch.observe); err != nil {
		return Result{}, err
	}
	if err := chromedp.Do(ctx, chromedp.Click(selector)); err != nil {
		return Result{}, err
	}
	select {
	case <-ctx.Done():
		return Result{}, ctx.Err()
	case finished := <-done:
		if finished.err != nil {
			return Result{}, finished.err
		}
		result := browserResponse(finished.response)
		if capture && !emptyResponseStatus(result.Status) {
			body, err := readBrowserBody(ctx, finished.id)
			if err != nil {
				return Result{}, err
			}
			result.Body = body
		}
		return result, nil
	}
}

// Chromedp invokes observe serially on the target event loop.
type responseWatcher struct {
	match    ResponseMatch
	done     chan<- completedResponse
	id       network.RequestID
	response *network.Response
	finished bool
}

func (w *responseWatcher) observe(event any) {
	if w.finished {
		return
	}
	switch event := event.(type) {
	case *network.EventRequestWillBeSent:
		if w.id == "" && event.Request.Method == w.match.Method && event.Request.URL == w.match.URL {
			w.id = event.RequestID
		} else if w.id == event.RequestID && event.RedirectResponse != nil {
			w.finish(errors.New("matched request was redirected"))
		}
	case *network.EventResponseReceived:
		if w.id != "" && event.RequestID == w.id {
			w.response = event.Response
		}
	case *network.EventLoadingFinished:
		if w.id != "" && event.RequestID == w.id {
			if w.response == nil {
				w.finish(errors.New("matched request returned no HTTP response"))
			} else {
				w.finish(nil)
			}
		}
	case *network.EventLoadingFailed:
		if w.id != "" && event.RequestID == w.id {
			if event.ErrorText == "net::ERR_ABORTED" && w.response != nil && emptyResponseStatus(int(w.response.Status)) {
				w.finish(nil)
				return
			}
			w.finish(fmt.Errorf("matched request failed: %s", event.ErrorText))
		}
	}
}

func (w *responseWatcher) finish(err error) {
	w.finished = true
	w.done <- completedResponse{id: w.id, response: w.response, err: err}
}

func readBrowserBody(ctx context.Context, id network.RequestID) (string, error) {
	reply, err := chromedp.Call(ctx, network.GetResponseBody, network.GetResponseBodyParams{RequestID: id})
	if err != nil {
		return "", err
	}
	if len(reply.Body) > maxOutput {
		return "", fmt.Errorf("response exceeds %d bytes", maxOutput)
	}
	return string(reply.Body), nil
}
