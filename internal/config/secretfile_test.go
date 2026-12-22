package config

import (
	"os"
	"path/filepath"
	"testing"
)

// A NAS operating system update can reset mounted secret files to mode 0777 under an access
// control list that still admits only their owner, so their mode bits must not stop the start.
func TestSecretFilesLoadWhateverTheirModeBits(t *testing.T) {
	readers := map[string]func(string) (string, error){
		"NS API key":           secretReader("HOME_AGENT_NS_API_KEY_FILE", "key"),
		"Home Assistant token": secretReader("HOME_AGENT_HA_TOKEN_FILE", "token"),
		"Grafana token":        secretReader("HOME_AGENT_GRAFANA_TOKEN_FILE", "token"),
		"TypeSafe key":         secretReader("HOME_AGENT_TYPESAFEAI_KEY_FILE", "key"),
		"assistant mailbox secret": func(path string) (string, error) {
			return readAssistantMailSecretFile("HOME_AGENT_ASSISTANT_MAIL_REFRESH_TOKEN_FILE", path)
		},
	}
	for name, read := range readers {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "secret")
			if err := os.WriteFile(path, []byte("value-1\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(path, 0o777); err != nil {
				t.Fatal(err)
			}
			got, err := read(path)
			if err != nil || got != "value-1" {
				t.Fatalf("read = %q, %v; want the file's value", got, err)
			}
		})
	}
}

func secretReader(name, kind string) func(string) (string, error) {
	return func(path string) (string, error) { return readSecretFile(name, kind, path) }
}
