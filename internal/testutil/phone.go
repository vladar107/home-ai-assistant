package testutil

import "regexp"

// The last eight digits of the sample number +44 20 7946 0958, which is reserved for fiction. Logs
// write a no-break space as \u00a0.
var samplePhone = regexp.MustCompile(`7` + phoneGap + `9` + phoneGap + `4` + phoneGap + `6` + phoneGap + `0` + phoneGap + `9` + phoneGap + `5` + phoneGap + `8`)

const phoneGap = `(?:\\u[0-9a-f]{4}|\D){0,3}`

func HoldsSamplePhone(text string) bool { return samplePhone.MatchString(text) }
