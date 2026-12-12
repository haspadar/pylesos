package main

import "encoding/json"

// An explicit idle zero must survive diagnostic exports and subsequent decoding.
func (o Operation) MarshalJSON() ([]byte, error) {
	type operationJSON Operation
	if o.idleTimeoutSet && o.IdleTimeoutMS == 0 {
		return json.Marshal(struct {
			operationJSON
			IdleTimeoutMS int `json:"idle_timeout_ms"`
		}{operationJSON(o), 0})
	}
	return json.Marshal(operationJSON(o))
}
