package main

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
)

func readNamedResults(ctx context.Context, document Result, selections map[string]ResultSelection, sources map[string]Result) (Result, error) {
	values := make(map[string]json.RawMessage, len(selections))
	size := 0
	for _, name := range slices.Sorted(maps.Keys(selections)) {
		value, err := readNamedValue(ctx, document, selections[name], sources)
		if err != nil {
			return Result{}, fmt.Errorf("result %q: %w", name, err)
		}
		size += len(value)
		if size > maxOutput {
			return Result{}, fmt.Errorf("named result values exceed %d bytes", maxOutput)
		}
		values[name] = value
	}
	document.Results = values
	return document, nil
}

func readNamedValue(ctx context.Context, document Result, selection ResultSelection, sources map[string]Result) (json.RawMessage, error) {
	switch selection.Type {
	case "json_value":
		return readJSONPointer(sources[selection.From].Body, *selection.Pointer)
	case "response_body":
		return json.Marshal(sources[selection.From].Body)
	default:
		result, err := readPage(ctx, document, selection)
		if err != nil {
			return nil, err
		}
		return json.Marshal(result.Body)
	}
}
