package flightnumber

import (
	"regexp"
	"strings"
	"unicode"
)

var designator = regexp.MustCompile(`^([A-Z0-9]{2}|[A-Z]{3})([0-9]{1,4})([A-Z]?)$`)

// An airline code of two characters may hold one digit, as in Z0 or 0Z, but not two.
func Normalize(text string) (string, bool) {
	text = strings.ToUpper(strings.Join(strings.Fields(text), ""))
	parts := designator.FindStringSubmatch(text)
	if parts == nil {
		return "", false
	}
	airline, number := parts[1], strings.TrimLeft(parts[2], "0")
	if number == "" || len(airline) == 2 && !strings.ContainsFunc(airline, unicode.IsLetter) {
		return "", false
	}
	return airline + number + parts[3], true
}
