// Imports no domain package; callers pass in what the text needs.
package prompt

import (
	"strings"
	"unicode"
)

// Starts every line the application adds to a turn's message, so history can tell those lines from
// what the user wrote.
const Marker = "[system]"

// Never sent: a turn replies with this when nothing is left to say.
const NothingToAdd = "[nothing-to-add]"

// Models sometimes change the sentinel's case or wrap it in spaces or punctuation, and such a reply
// would otherwise reach the user as text.
func Silent(reply string) bool {
	text := strings.ToLower(reply)
	if strings.Contains(text, NothingToAdd) && strings.TrimSpace(strings.ReplaceAll(text, NothingToAdd, "")) == "" {
		return true
	}
	word := strings.Join(strings.Fields(text), "")
	word = strings.TrimFunc(word, func(r rune) bool { return unicode.IsPunct(r) || unicode.IsSymbol(r) })
	return word == strings.Trim(NothingToAdd, "[]")
}

func Prepend(line, message string) string {
	if line == "" {
		return message
	}
	return line + "\n\n" + message
}
