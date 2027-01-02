// A person cannot see Unicode tag characters, but a model can read them as letters, so text from
// outside can hide instructions in them.
package tagchars

import (
	"regexp"
	"strings"
)

// The first alternative is a flag emoji of a part of a country, such as Scotland's.
var pattern = regexp.MustCompile(`\x{1F3F4}[\x{E0030}-\x{E0039}\x{E0061}-\x{E007A}]{3,6}\x{E007F}|[\x{E0000}-\x{E007F}]+`)

// Other invisible characters stay: Persian, Hindi, and many emoji need the zero-width joiners.
func Strip(text string) string {
	return pattern.ReplaceAllStringFunc(text, func(match string) string {
		if strings.HasPrefix(match, "\U0001F3F4") {
			return match
		}
		return ""
	})
}
