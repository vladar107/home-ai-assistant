package tools

import (
	"bytes"
	"encoding/json"
	"errors"
)

// The text is written for the model.
var errArgumentsMismatch = errors.New("the arguments do not match the tool's schema")

// An undeclared field is rejected because every tool schema forbids additional properties and a
// dropped field would be a silent misunderstanding.
func DecodeArguments(raw json.RawMessage, into any) error {
	if len(bytes.TrimSpace(raw)) == 0 {
		raw = json.RawMessage(`{}`)
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(into); err != nil {
		return errArgumentsMismatch
	}
	return nil
}
