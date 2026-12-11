package main

import (
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"io"
	"regexp"
	"strconv"
	"strings"
)

var (
	jsonPointerSyntax = regexp.MustCompile(`^(?:/(?:[^/~]|~[01])*)*$`)
	pointerUnescape   = strings.NewReplacer("~1", "/", "~0", "~")
	errMissingPath    = errors.New("JSON pointer does not resolve to a value")
)

func validJSONPointer(pointer string) bool {
	return len(pointer) <= 1024 && jsonPointerSyntax.MatchString(pointer)
}

type jsonDocument struct{ body string }

type contextJSONReader struct {
	ctx context.Context
	*strings.Reader
}

func (r contextJSONReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.Reader.Read(p)
}

func (doc jsonDocument) decoder(ctx context.Context) *jsontext.Decoder {
	return jsontext.NewDecoder(contextJSONReader{ctx, strings.NewReader(doc.body)})
}

func parseJSONDocument(ctx context.Context, body string) (jsonDocument, error) {
	doc := jsonDocument{body: body}
	decoder := doc.decoder(ctx)
	if err := decoder.SkipValue(); err == nil {
		if _, err := decoder.ReadToken(); errors.Is(err, io.EOF) {
			return doc, nil
		}
	}
	if err := ctx.Err(); err != nil {
		return jsonDocument{}, err
	}
	return jsonDocument{}, errors.New("source is not valid JSON")
}

func (d jsonDocument) readPointer(ctx context.Context, pointer string) (json.RawMessage, error) {
	decoder := d.decoder(ctx)
	if pointer != "" {
		for token := range strings.SplitSeq(pointer[1:], "/") {
			if err := seekJSONMember(decoder, pointerUnescape.Replace(token)); err != nil {
				if ctx.Err() != nil {
					return nil, ctx.Err()
				}
				return nil, err
			}
		}
	}
	raw, err := decoder.ReadValue()
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errMissingPath
	}
	// Marshal the raw value to apply the same escaping as the response encoder.
	value, err := json.Marshal(json.RawMessage(raw))
	if err != nil {
		return nil, err
	}
	if len(value) > maxOutput {
		return nil, errors.New("JSON value exceeds the result size limit")
	}
	return value, nil
}

func seekJSONMember(decoder *jsontext.Decoder, name string) error {
	token, err := decoder.ReadToken()
	if err != nil {
		return errMissingPath
	}
	switch token.Kind() {
	case '{':
		for decoder.PeekKind() == '"' {
			key, err := decoder.ReadToken()
			if err != nil {
				return errMissingPath
			}
			if key.String() == name {
				return nil
			}
			if err := decoder.SkipValue(); err != nil {
				return errMissingPath
			}
		}
	case '[':
		index, err := strconv.Atoi(name)
		if err != nil || index < 0 || strconv.Itoa(index) != name {
			return errMissingPath
		}
		for offset := 0; decoder.PeekKind() != ']'; offset++ {
			if offset == index {
				return nil
			}
			if err := decoder.SkipValue(); err != nil {
				return errMissingPath
			}
		}
	}
	return errMissingPath
}
