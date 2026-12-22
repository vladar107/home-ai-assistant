package tools

import (
	"encoding/json"
	"net/url"
	"strconv"
	"strings"
	"unicode"

	"github.com/vladar107/home-ai-assistant/internal/clip"
)

const MaximumLabelRunes = 120

// A label is kept in its owner's database and never logged or exported. It may be private, so it
// holds no more than a reader needs to recognise the source.
type SourceLabel func(arguments json.RawMessage, result Result) string

func CleanLabel(label string) string {
	label = strings.Join(strings.FieldsFunc(label, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r)
	}), " ")
	return clip.Runes(label, MaximumLabelRunes)
}

func ArgumentLabel(keys ...string) SourceLabel {
	return joinedArguments(", ", keys)
}

func RouteLabel(keys ...string) SourceLabel {
	return joinedArguments(" → ", keys)
}

func joinedArguments(separator string, keys []string) SourceLabel {
	return func(arguments json.RawMessage, _ Result) string {
		values := argumentValues(arguments)
		var parts []string
		for _, key := range keys {
			if value := values[key]; value != "" {
				parts = append(parts, value)
			}
		}
		return strings.Join(parts, separator)
	}
}

// The query is left out because it can carry tokens.
func URLLabel(key string) SourceLabel {
	return func(arguments json.RawMessage, _ Result) string {
		address := argumentValues(arguments)[key]
		parsed, err := url.Parse(strings.TrimSpace(address))
		if err != nil || parsed.Host == "" {
			return ""
		}
		return parsed.Host + strings.TrimSuffix(parsed.EscapedPath(), "/")
	}
}

func ResultLineLabel(prefixes ...string) SourceLabel {
	return func(_ json.RawMessage, result Result) string {
		lines := strings.Split(result.Text, "\n")
		var parts []string
		for _, prefix := range prefixes {
			for _, line := range lines {
				if value, found := strings.CutPrefix(strings.TrimSpace(line), prefix); found {
					if value = strings.TrimSpace(value); value != "" {
						parts = append(parts, value)
					}
					break
				}
			}
		}
		return strings.Join(parts, " — ")
	}
}

func FirstLabel(labels ...SourceLabel) SourceLabel {
	return func(arguments json.RawMessage, result Result) string {
		for _, label := range labels {
			if text := label(arguments, result); text != "" {
				return text
			}
		}
		return ""
	}
}

func argumentValues(arguments json.RawMessage) map[string]string {
	var decoded map[string]any
	if err := json.Unmarshal(arguments, &decoded); err != nil {
		return nil
	}
	values := make(map[string]string, len(decoded))
	for key, value := range decoded {
		switch typed := value.(type) {
		case string:
			values[key] = strings.TrimSpace(typed)
		case float64:
			values[key] = strconv.FormatFloat(typed, 'f', -1, 64)
		}
	}
	return values
}
