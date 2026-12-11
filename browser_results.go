package main

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/chromedp/chromedp"
)

type browserJSONSource struct{ selector, from string }

type browserJSONDocuments struct {
	captured map[string]Result
	parsed   map[browserJSONSource]jsonDocument
	domBytes int
}

func readBrowserNamedResults(ctx context.Context, document Result, selections namedSelections, sources map[string]Result) (Result, error) {
	documents := browserJSONDocuments{captured: sources, parsed: make(map[browserJSONSource]jsonDocument)}
	return readNamedResults(ctx, document, selections, func(selection ResultSelection) (json.RawMessage, error) {
		switch selection.Type {
		case "json_value":
			return documents.read(ctx, selection)
		case "response_body":
			return json.Marshal(sources[selection.From].Body)
		default:
			result, err := readPage(ctx, document, selection)
			if err != nil {
				return nil, err
			}
			return json.Marshal(result.Body)
		}
	})
}

func (d *browserJSONDocuments) read(ctx context.Context, selection ResultSelection) (json.RawMessage, error) {
	key := browserJSONSource{selector: selection.Selector, from: selection.From}
	document, found := d.parsed[key]
	if !found {
		body, err := d.source(ctx, key)
		if err != nil {
			return nil, err
		}
		document, err = parseJSONDocument(body)
		if err != nil {
			return nil, err
		}
		d.parsed[key] = document
	}
	return document.readPointer(*selection.Pointer)
}

func (d *browserJSONDocuments) source(ctx context.Context, key browserJSONSource) (string, error) {
	if key.from != "" {
		return d.captured[key.from].Body, nil
	}
	text, err := chromedp.Run(ctx, chromedp.TextContent(chromedp.CSS(key.selector), chromedp.NodeReady))
	if err != nil {
		return "", err
	}
	d.domBytes += len(text)
	if d.domBytes > maxJSONSource {
		return "", fmt.Errorf("embedded JSON sources exceed %d bytes", maxJSONSource)
	}
	return text, nil
}
