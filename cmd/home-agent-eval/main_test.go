package main

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestPiSettingsCarryTheCacheTrialsByProductionsRules(t *testing.T) {
	settings := map[string]string{"HOME_AGENT_PI_CACHE_RETENTION": "24h", "HOME_AGENT_PI_STABLE_CACHE_KEY": "true"}
	options, err := piSettings(func(name string) string { return settings[name] })
	if err != nil || options.CacheRetention != "24h" || !options.StableCacheKey {
		t.Fatalf("options = %+v, %v; want retention 24h and the stable key on", options, err)
	}
	for name, value := range map[string]string{"HOME_AGENT_PI_CACHE_RETENTION": "1h", "HOME_AGENT_PI_STABLE_CACHE_KEY": "sometimes"} {
		if _, err := piSettings(func(setting string) string { return map[string]string{name: value}[setting] }); err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("%s=%s: error = %v, want one naming the setting", name, value, err)
		}
	}
}

func TestExecutablePathResolvesPathsAndLeavesCommandNames(t *testing.T) {
	for setting, want := range map[string]string{"": "", "pi": "pi", "node": "node"} {
		if got, err := executablePath(setting); err != nil || got != want {
			t.Errorf("executablePath(%q) = %q, %v; want %q", setting, got, err, want)
		}
	}
	got, err := executablePath("./bin/pi")
	if err != nil {
		t.Fatal(err)
	}
	if !filepath.IsAbs(got) || filepath.Base(got) != "pi" {
		t.Errorf("executablePath(./bin/pi) = %q, want an absolute path", got)
	}
}
