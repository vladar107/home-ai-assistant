package integration

import "regexp"

var integrationNamePattern = regexp.MustCompile(`^[a-z][a-z0-9-]{0,63}$`)

func ValidName(name string) bool { return integrationNamePattern.MatchString(name) }
