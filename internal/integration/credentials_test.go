package integration_test

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/vladar107/home-ai-assistant/internal/integration"
)

func newCredentials(t *testing.T) (*integration.Credentials, string) {
	t.Helper()
	root := filepath.Join(t.TempDir(), "integrations")
	credentials, err := integration.NewCredentials(root)
	if err != nil {
		t.Fatal(err)
	}
	return credentials, root
}

func TestOperatorPlacedKeyReadsAsKeyAndNeverAsGrant(t *testing.T) {
	t.Parallel()
	credentials, root := newCredentials(t)
	directory := filepath.Join(root, "alice")
	if err := os.MkdirAll(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, "mcp-board.json"), []byte(`{"token":"operator-key"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if key, found, err := credentials.Read("alice", "mcp-board"); err != nil || !found || key != "operator-key" {
		t.Fatalf("Read = %q %v %v, want the operator's key", key, found, err)
	}
	if grant, found, err := credentials.ReadGrant("alice", "mcp-board"); err != nil || found || grant != (integration.Grant{}) {
		t.Fatalf("ReadGrant = %+v %v %v, want not found", grant, found, err)
	}
}

func TestWrittenKeyReadsAsKeyAndNeverAsGrant(t *testing.T) {
	t.Parallel()
	credentials, _ := newCredentials(t)
	if err := credentials.Write("alice", "notion", "secret-key"); err != nil {
		t.Fatal(err)
	}
	if key, found, err := credentials.Read("alice", "notion"); err != nil || !found || key != "secret-key" {
		t.Fatalf("Read = %q %v %v, want the written key", key, found, err)
	}
	if _, found, err := credentials.ReadGrant("alice", "notion"); err != nil || found {
		t.Fatalf("ReadGrant found %v, error %v; want not found", found, err)
	}
}

func TestGrantRoundTripsPrivatelyAndNeverReadsAsKey(t *testing.T) {
	t.Parallel()
	credentials, root := newCredentials(t)
	grant := integration.Grant{
		RefreshToken: "refresh-1",
		AccessToken:  "access-1",
		AccessExpiry: time.Date(2026, 12, 1, 10, 30, 0, 123, time.UTC),
	}
	if err := credentials.WriteGrant("alice", "mcp-board", grant); err != nil {
		t.Fatal(err)
	}
	got, found, err := credentials.ReadGrant("alice", "mcp-board")
	if err != nil || !found || !got.AccessExpiry.Equal(grant.AccessExpiry) || got.RefreshToken != grant.RefreshToken || got.AccessToken != grant.AccessToken {
		t.Fatalf("ReadGrant = %+v %v %v, want %+v", got, found, err, grant)
	}
	if key, found, err := credentials.Read("alice", "mcp-board"); err != nil || found || key != "" {
		t.Fatalf("Read = %q %v %v, want not found", key, found, err)
	}
	if _, found, _ := credentials.ReadGrant("bob", "mcp-board"); found {
		t.Fatal("bob reads alice's grant")
	}

	file := filepath.Join(root, "alice", "mcp-board.json")
	for _, check := range []struct {
		path string
		mode os.FileMode
	}{{file, 0o600}, {filepath.Dir(file), 0o700}, {root, 0o700}} {
		info, err := os.Stat(check.path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != check.mode {
			t.Errorf("%s mode = %v, want %v", check.path, info.Mode().Perm(), check.mode)
		}
	}
	entries, err := os.ReadDir(filepath.Dir(file))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("directory holds %d entries, want only the grant file", len(entries))
	}
}

func TestGrantWithoutRefreshTokenOrExpiryRoundTrips(t *testing.T) {
	t.Parallel()
	credentials, _ := newCredentials(t)
	if err := credentials.WriteGrant("alice", "mcp-board", integration.Grant{AccessToken: "access-only"}); err != nil {
		t.Fatal(err)
	}
	got, found, err := credentials.ReadGrant("alice", "mcp-board")
	if err != nil || !found || got != (integration.Grant{AccessToken: "access-only"}) {
		t.Fatalf("ReadGrant = %+v %v %v", got, found, err)
	}
	if err := credentials.WriteGrant("alice", "mcp-board", integration.Grant{RefreshToken: "refresh-only"}); err == nil {
		t.Fatal("a grant without an access token was written")
	}
}

func TestSwitchingKindReplacesTheRecord(t *testing.T) {
	t.Parallel()
	credentials, _ := newCredentials(t)
	if err := credentials.Write("alice", "mcp-board", "old-key"); err != nil {
		t.Fatal(err)
	}
	if err := credentials.WriteGrant("alice", "mcp-board", integration.Grant{AccessToken: "access-1"}); err != nil {
		t.Fatal(err)
	}
	if _, found, err := credentials.Read("alice", "mcp-board"); err != nil || found {
		t.Fatalf("the old key still reads: found %v, error %v", found, err)
	}
	if err := credentials.Write("alice", "mcp-board", "new-key"); err != nil {
		t.Fatal(err)
	}
	if _, found, err := credentials.ReadGrant("alice", "mcp-board"); err != nil || found {
		t.Fatalf("the old grant still reads: found %v, error %v", found, err)
	}
}

func TestRecordOfUnknownKindIsAnError(t *testing.T) {
	t.Parallel()
	credentials, root := newCredentials(t)
	directory := filepath.Join(root, "alice")
	if err := os.MkdirAll(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, contents := range []string{
		`{"kind":"cookie","token":"value"}`,
		`{"kind":"grant","refresh_token":"refresh-1"}`,
		`{"kind":"key","access_token":"access-1"}`,
		`not json`,
	} {
		if err := os.WriteFile(filepath.Join(directory, "mcp-board.json"), []byte(contents), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, _, err := credentials.Read("alice", "mcp-board"); err == nil {
			t.Errorf("Read accepted %s", contents)
		}
		if _, _, err := credentials.ReadGrant("alice", "mcp-board"); err == nil {
			t.Errorf("ReadGrant accepted %s", contents)
		}
	}
}
