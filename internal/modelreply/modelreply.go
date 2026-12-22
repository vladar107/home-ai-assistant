package modelreply

import (
	"encoding/json"
	"io"
	"strings"
)

func Unfence(text string) string {
	text = strings.TrimSpace(text)
	fenced, found := strings.CutPrefix(text, "```")
	if !found {
		return text
	}
	fenced = strings.TrimPrefix(fenced, "json")
	return strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(fenced), "```"))
}

func Decode[T any](text string, maximumBytes int) (T, bool) {
	var reply, none T
	text = Unfence(text)
	if text == "" || len(text) > maximumBytes {
		return none, false
	}
	decoder := json.NewDecoder(strings.NewReader(text))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&reply); err != nil {
		return none, false
	}
	if _, err := decoder.Token(); err != io.EOF {
		return none, false
	}
	return reply, true
}
