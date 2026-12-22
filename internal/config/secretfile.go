package config

import (
	"fmt"
	"os"
	"strings"
)

const secretFileSizeLimit = 4096

// readSecretFile ignores the mode bits: a NAS update can reset mounted secrets to 0777 under an
// access control list that still admits only their owner.
func readSecretFile(name, kind, path string) (string, error) {
	info, err := os.Stat(path)
	if err != nil {
		return "", fmt.Errorf("%s: metadata could not be read", name)
	}
	if !info.Mode().IsRegular() || info.Size() > secretFileSizeLimit {
		return "", fmt.Errorf("%s: must be a small regular file", name)
	}
	contents, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("%s: could not be read", name)
	}
	secret := strings.TrimSpace(string(contents))
	if secret == "" {
		return "", fmt.Errorf("%s: does not contain a %s", name, kind)
	}
	return secret, nil
}
