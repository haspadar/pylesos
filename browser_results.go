package main

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/dom"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/cdproto/runtime"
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
		document, err = parseJSONDocument(ctx, body)
		if err != nil {
			return nil, err
		}
		d.parsed[key] = document
	}
	return document.readPointer(ctx, *selection.Pointer)
}

func (d *browserJSONDocuments) source(ctx context.Context, key browserJSONSource) (string, error) {
	if key.from != "" {
		return d.captured[key.from].Body, nil
	}
	text, err := readEmbeddedJSON(ctx, key.selector, maxJSONSource-d.domBytes)
	if err != nil {
		return "", err
	}
	d.domBytes += len(text)
	return text, nil
}

const boundedTextContent = `function(limit) {
	const text = this.textContent;
	if (typeof text !== "string" || text.length > limit || new TextEncoder().encode(text).length > limit) return null;
	return text;
}`

func readEmbeddedJSON(ctx context.Context, selector string, limit int) (string, error) {
	return chromedp.Run(ctx, chromedp.QueryAfter(chromedp.CSS(selector),
		func(ctx context.Context, target *chromedp.Target, nodes []*chromedp.Node) (string, error) {
			if len(nodes) == 0 {
				return "", fmt.Errorf("JSON source element was not found")
			}
			nodes[0].RLock()
			id := nodes[0].NodeID
			nodes[0].RUnlock()
			world, err := embeddedJSONWorld(ctx, target)
			if err != nil {
				return "", err
			}
			node, err := cdp.Call(ctx, target, dom.ResolveNode, dom.ResolveNodeParams{NodeID: id, ExecutionContextID: world})
			if err != nil {
				return "", err
			}
			object := node.Object.ObjectID
			defer func() {
				_, _ = cdp.Call(ctx, target, runtime.ReleaseObject, runtime.ReleaseObjectParams{ObjectID: object})
			}()
			text, err := chromedp.CallFunctionOn[*string](boundedTextContent, func(params *runtime.CallFunctionOnParams) {
				params.ObjectID = object
			}, limit)(ctx, target)
			if err != nil {
				return "", err
			}
			if text == nil || len(*text) > limit {
				return "", fmt.Errorf("embedded JSON sources exceed %d bytes", maxJSONSource)
			}
			return *text, nil
		}, chromedp.NodeReady))
}

func embeddedJSONWorld(ctx context.Context, target *chromedp.Target) (runtime.ExecutionContextID, error) {
	tree, err := cdp.Call(ctx, target, page.GetFrameTree, cdp.Empty{})
	if err != nil {
		return 0, err
	}
	world, err := cdp.Call(ctx, target, page.CreateIsolatedWorld, page.CreateIsolatedWorldParams{
		FrameID: tree.FrameTree.Frame.ID, WorldName: "sucker-json",
	})
	if err != nil {
		return 0, err
	}
	return world.ExecutionContextID, nil
}
