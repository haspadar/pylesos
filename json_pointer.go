package main

import (
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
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

type jsonDocument struct{ root any }

func parseJSONDocument(body string) (jsonDocument, error) {
	if !jsontext.Value(body).IsValid() {
		return jsonDocument{}, errors.New("source is not valid JSON")
	}
	decoder := json.NewDecoder(strings.NewReader(body))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return jsonDocument{}, errors.New("source is not valid JSON")
	}
	return jsonDocument{root: value}, nil
}

func (d jsonDocument) readPointer(pointer string) (json.RawMessage, error) {
	value := d.root
	if pointer != "" {
		for token := range strings.SplitSeq(pointer[1:], "/") {
			var found bool
			value, found = pointerMember(value, pointerUnescape.Replace(token))
			if !found {
				return nil, errMissingPath
			}
		}
	}
	return json.Marshal(value)
}

func pointerMember(value any, token string) (any, bool) {
	switch node := value.(type) {
	case map[string]any:
		item, found := node[token]
		return item, found
	case []any:
		if token == "" || token[0] < '0' || token[0] > '9' || (token[0] == '0' && len(token) > 1) {
			return nil, false
		}
		index, err := strconv.Atoi(token)
		if err == nil && index < len(node) {
			return node[index], true
		}
	}
	return nil, false
}
