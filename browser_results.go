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
	text, err := readBrowserNode(ctx, key.selector, "json", maxJSONSource-d.domBytes)
	if err != nil {
		return "", err
	}
	d.domBytes += len(text)
	return text, nil
}

const boundedNodeValue = `function(kind, limit) {
	let value;
	switch (kind) {
	case "text":
		value = this.offsetWidth || this.offsetHeight || this.getClientRects().length ? this.innerText : "";
		break;
	case "json": {
		const walker = document.createTreeWalker(this, NodeFilter.SHOW_TEXT | NodeFilter.SHOW_CDATA_SECTION);
		let units = 0;
		for (let node = walker.nextNode(); node; node = walker.nextNode()) {
			units += node.length;
			if (units > limit) return null;
		}
		value = this.textContent;
		break;
	}
	default:
		value = this.outerHTML;
	}
	if (typeof value !== "string") throw new TypeError("selected element does not provide a string");
	if (value.length > limit || new TextEncoder().encode(value).length > limit) return null;
	return value;
}`

func readBrowserNode(ctx context.Context, selector, kind string, limit int) (string, error) {
	return chromedp.Run(ctx, chromedp.QueryAfter(chromedp.CSS(selector),
		func(ctx context.Context, target *chromedp.Target, nodes []*chromedp.Node) (string, error) {
			if len(nodes) == 0 {
				return "", fmt.Errorf("result element was not found")
			}
			nodes[0].RLock()
			id := nodes[0].NodeID
			nodes[0].RUnlock()
			world, err := browserResultWorld(ctx, target)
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
			text, err := chromedp.CallFunctionOn[*string](boundedNodeValue, func(params *runtime.CallFunctionOnParams) {
				params.ObjectID = object
			}, kind, limit)(ctx, target)
			if err != nil {
				return "", err
			}
			if text == nil || len(*text) > limit {
				if kind == "json" {
					return "", fmt.Errorf("embedded JSON sources exceed %d bytes", maxJSONSource)
				}
				return "", fmt.Errorf("response exceeds %d bytes", limit)
			}
			return *text, nil
		}, chromedp.NodeReady))
}

func browserResultWorld(ctx context.Context, target *chromedp.Target) (runtime.ExecutionContextID, error) {
	tree, err := cdp.Call(ctx, target, page.GetFrameTree, cdp.Empty{})
	if err != nil {
		return 0, err
	}
	world, err := cdp.Call(ctx, target, page.CreateIsolatedWorld, page.CreateIsolatedWorldParams{
		FrameID: tree.FrameTree.Frame.ID, WorldName: "sucker-results",
	})
	if err != nil {
		return 0, err
	}
	return world.ExecutionContextID, nil
}
