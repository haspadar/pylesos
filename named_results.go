package main

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
)

func readNamedResults(ctx context.Context, document Result, selections map[string]ResultSelection, read func(ResultSelection) (json.RawMessage, error)) (Result, error) {
	values := make(map[string]json.RawMessage, len(selections))
	size := 0
	for _, name := range slices.Sorted(maps.Keys(selections)) {
		if err := ctx.Err(); err != nil {
			return Result{}, err
		}
		value, err := read(selections[name])
		if err != nil {
			return Result{}, fmt.Errorf("result %q: %w", name, err)
		}
		size += len(value)
		if size > maxOutput {
			return Result{}, fmt.Errorf("named result values exceed %d bytes", maxOutput)
		}
		values[name] = value
	}
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	document.Results = values
	return document, nil
}
