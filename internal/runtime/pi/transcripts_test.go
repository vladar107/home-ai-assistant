package pi_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	agentruntime "github.com/vladar107/home-ai-assistant/internal/runtime"
	"github.com/vladar107/home-ai-assistant/internal/runtime/pi"
)

const pictureText = "synthetic picture bytes"

var encodedPicture = base64.StdEncoding.EncodeToString([]byte(pictureText))

func sessionFile(t *testing.T, cfg pi.Config, session string) string {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(sessionDir(cfg, testPrincipal), "*_"+session+".jsonl"))
	if err != nil || len(paths) != 1 {
		t.Fatalf("session files = %v, %v", paths, err)
	}
	return paths[0]
}

// Pi 1.12.0 takes the session's ID and working directory from this line.
func assertNewSession(t *testing.T, cfg pi.Config, path, session string) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("session file: info=%v err=%v, want mode 0600", info, err)
	}
	contents := readFile(t, path)
	if count := strings.Count(contents, `"type":"session"`); count != 1 {
		t.Errorf("session file holds %d headers, want one: %s", count, contents)
	}
	first, _, _ := strings.Cut(contents, "\n")
	var header struct {
		Type      string
		Version   int
		ID        string
		Timestamp time.Time
		CWD       string
	}
	if err := json.Unmarshal([]byte(first), &header); err != nil {
		t.Fatalf("session header %q: %v", first, err)
	}
	if header.Type != "session" || header.Version != 3 || header.ID != session {
		t.Errorf("session header = %s, want a version 3 session %s", first, session)
	}
	if age := time.Since(header.Timestamp); age < -time.Second || age > time.Minute {
		t.Errorf("session header timestamp = %v, want the time of the turn", header.Timestamp)
	}
	if want := filepath.Join(agentDir(cfg, testPrincipal), "workspace"); header.CWD != want {
		t.Errorf("session header cwd = %q, want %q", header.CWD, want)
	}
	stamp := strings.TrimSuffix(filepath.Base(path), "_"+session+".jsonl")
	if named, err := time.Parse("2006-01-02T15-04-05", stamp[:min(len(stamp), 19)]); err != nil || !named.Equal(header.Timestamp.UTC().Truncate(time.Second)) {
		t.Errorf("session file %s is not named after its time %v", filepath.Base(path), header.Timestamp)
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// The format is the one Pi 1.12.0 writes.
func writeSessionFile(t *testing.T, cfg pi.Config, session string, modified time.Time) string {
	t.Helper()
	directory := sessionDir(cfg, testPrincipal)
	if err := os.MkdirAll(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(directory, "2026-01-01T00-00-00-000Z_"+session+".jsonl")
	lines := `{"type":"session","version":3,"id":"` + session + `","timestamp":"2026-01-01T00:00:00Z","cwd":"/workspace"}` + "\n" +
		`{"type":"message","id":"u1","parentId":null,"timestamp":"2026-01-01T00:00:01Z","message":{"role":"user","content":[{"type":"text","text":"what is on this label?"},{"type":"image","data":"` + encodedPicture + `","mimeType":"image/png"}],"timestamp":1767225601000}}` + "\n" +
		`{"type":"message","id":"a1","parentId":"u1","timestamp":"2026-01-01T00:00:02Z","message":{"role":"assistant","content":[{"type":"text","text":"a <b>label</b> & more"}],"stopReason":"stop"}}` + "\n"
	if err := os.WriteFile(path, []byte(lines), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, modified, modified); err != nil {
		t.Fatal(err)
	}
	return path
}

func assertStripped(t *testing.T, path string) {
	t.Helper()
	contents := readFile(t, path)
	if strings.Contains(contents, encodedPicture) || strings.Contains(contents, `"type":"image"`) {
		t.Fatalf("session file still holds the photo: %s", contents)
	}
	if !strings.Contains(contents, "what is on this label?") || !strings.Contains(contents, "deleted when the conversation ended") {
		t.Fatalf("session file lost its text: %s", contents)
	}
}

func TestForgetImagesKeepsTheConversationResumable(t *testing.T) {
	t.Parallel()
	cfg := config(t)
	r := newRuntime(t, cfg)
	run := request("photo-session", "what is on this label?")
	run.Images = []agentruntime.Image{{Name: "photo.png", MimeType: "image/png", Data: []byte(pictureText)}}
	if _, err := r.Run(context.Background(), run, &eventSink{}); err != nil {
		t.Fatal(err)
	}
	path := sessionFile(t, cfg, "photo-session")
	if !strings.Contains(readFile(t, path), encodedPicture) {
		t.Fatal("the fixture did not record the photo the way Pi does")
	}
	modified := time.Now().Add(-48 * time.Hour).Truncate(time.Second)
	if err := os.Chtimes(path, modified, modified); err != nil {
		t.Fatal(err)
	}

	if err := r.ForgetImages(context.Background(), testPrincipal, "photo-session"); err != nil {
		t.Fatal(err)
	}
	assertStripped(t, path)
	info, err := os.Stat(path)
	if err != nil || !info.ModTime().Equal(modified) || info.Mode().Perm() != 0o600 {
		t.Fatalf("rewritten file = %v, %v; want the old time and mode 0600", info, err)
	}

	result, err := r.Run(context.Background(), request("photo-session", "and now?"), &eventSink{})
	if err != nil || result.Response != "reply: and now?" {
		t.Fatalf("resumed turn = %q, %v", result.Response, err)
	}
	if sessionFile(t, cfg, "photo-session") != path {
		t.Fatal("the resumed turn did not continue the stripped file")
	}
}

func TestSessionFileThatPiCannotResumeIsLeftAlone(t *testing.T) {
	t.Parallel()
	const session = "unresumable"
	header := func(id, cwd string) string {
		return `{"type":"session","version":3,"id":"` + id + `","timestamp":"2026-01-01T00:00:00Z","cwd":"` + cwd + `"}`
	}
	const message = `{"type":"message","id":"u1","parentId":null,"timestamp":"2026-01-01T00:00:01Z","message":{"role":"user","content":"earlier"}}` + "\n"
	for _, tc := range []struct {
		name     string
		contents func(t *testing.T, workspace string) string
	}{
		{"another working directory", func(t *testing.T, _ string) string { return header(session, t.TempDir()) + "\n" + message }},
		{"missing working directory", func(t *testing.T, _ string) string {
			return header(session, filepath.Join(t.TempDir(), "gone")) + "\n" + message
		}},
		{"no working directory", func(*testing.T, string) string { return header(session, "") + "\n" + message }},
		{"another ID", func(_ *testing.T, workspace string) string { return header("other", workspace) + "\n" + message }},
		{"no header", func(*testing.T, string) string { return message }},
		{"malformed header", func(*testing.T, string) string { return `{"type":"session","ver` + "\n" + message }},
		{"header with a message on its line", func(_ *testing.T, workspace string) string { return header(session, workspace) + message }},
		{"empty", func(*testing.T, string) string { return "" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cfg := config(t)
			r := newRuntime(t, cfg)
			// The first turn of another session creates the principal's directories.
			if _, err := r.Run(context.Background(), request("neighbour", "hello"), &eventSink{}); err != nil {
				t.Fatal(err)
			}
			contents := tc.contents(t, filepath.Join(agentDir(cfg, testPrincipal), "workspace"))
			old := filepath.Join(sessionDir(cfg, testPrincipal), "2026-01-01T00-00-00-000Z_"+session+".jsonl")
			if err := os.WriteFile(old, []byte(contents), 0o600); err != nil {
				t.Fatal(err)
			}
			var opened string
			for i, text := range []string{"remember amber", "recall"} {
				if _, err := r.Run(context.Background(), request(session, text), &eventSink{}); err != nil {
					t.Fatal(err)
				}
				path := flagValue(t, readReport(t, cfg, testPrincipal, session).Args, "--session")
				if path == old {
					t.Fatalf("turn %d resumed the unusable file", i+1)
				}
				if i > 0 && path != opened {
					t.Errorf("turn %d opened %s, want the session's new file %s", i+1, path, opened)
				}
				opened = path
			}
			assertNewSession(t, cfg, opened, session)
			recorded := readFile(t, opened)
			for _, text := range []string{"remember amber", "recall"} {
				if strings.Count(recorded, `"content":"`+text+`"`) != 1 {
					t.Errorf("new session file does not hold %q once: %s", text, recorded)
				}
			}
			if after := readFile(t, old); after != contents {
				t.Errorf("old session file changed from %q to %q", contents, after)
			}
			paths, err := filepath.Glob(filepath.Join(sessionDir(cfg, testPrincipal), "*_"+session+".jsonl"))
			if err != nil || len(paths) != 2 {
				t.Errorf("session files = %v, %v, want the old and one new", paths, err)
			}
		})
	}
}

func TestForgetImagesWaitsForTheRunningTurn(t *testing.T) {
	t.Parallel()
	cfg := config(t)
	r := newRuntime(t, cfg)
	path := writeSessionFile(t, cfg, "busy-session", time.Now().Add(-time.Hour))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	finished := make(chan error, 1)
	go func() {
		_, err := r.Run(ctx, request("busy-session", "fixture:hold"), &eventSink{})
		finished <- err
	}()
	readReport(t, cfg, testPrincipal, "busy-session")

	if err := r.ForgetImages(context.Background(), testPrincipal, "busy-session"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(readFile(t, path), encodedPicture) {
		t.Fatal("the file was rewritten while a turn was using it")
	}
	cancel()
	select {
	case <-finished:
	case <-time.After(8 * time.Second):
		t.Fatal("the turn did not stop")
	}
	assertStripped(t, path)
}

type sessionReferences struct {
	referenced   map[string]bool
	closedBefore time.Time
}

func (r *sessionReferences) ReferencedSessions(context.Context) (map[string]bool, error) {
	return r.referenced, nil
}

func (r *sessionReferences) DeleteClosedConversations(_ context.Context, closedBefore time.Time) error {
	r.closedBefore = closedBefore
	return nil
}

func TestPrunerKeepsConversationsWithoutPhotosAndRemovesOldUnreferencedFiles(t *testing.T) {
	t.Parallel()
	cfg := config(t)
	r := newRuntime(t, cfg)
	cutoff := time.Now().Add(-30 * 24 * time.Hour)
	old := cutoff.Add(-time.Hour).Truncate(time.Second)
	active := writeSessionFile(t, cfg, "active-chat", old)
	closed := writeSessionFile(t, cfg, "closed-chat", old)
	oldRun := writeSessionFile(t, cfg, "old-run", old)
	recentRun := writeSessionFile(t, cfg, "recent-run", cutoff.Add(time.Hour))
	references := &sessionReferences{referenced: map[string]bool{"active-chat": false, "closed-chat": true}}
	pruner := r.SessionPruner(references)

	if err := pruner.PruneSessions(context.Background(), cutoff); err != nil {
		t.Fatal(err)
	}
	if retention := time.Since(references.closedBefore); retention < 90*24*time.Hour || retention > 90*24*time.Hour+time.Minute {
		t.Errorf("closed conversations deleted before %v, want 90 days ago", references.closedBefore)
	}
	if !strings.Contains(readFile(t, active), encodedPicture) {
		t.Error("an active conversation lost its photo")
	}
	assertStripped(t, closed)
	if info, err := os.Stat(closed); err != nil || !info.ModTime().Equal(old) {
		t.Errorf("stripping changed the closed conversation's time: %v, %v", info, err)
	}
	if _, err := os.Stat(oldRun); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("old unreferenced file kept: %v", err)
	}
	if _, err := os.Stat(recentRun); err != nil {
		t.Errorf("recent unreferenced file removed: %v", err)
	}

	appended, err := os.OpenFile(closed, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := appended.WriteString(`{"type":"message","id":"u2","parentId":"a1","timestamp":"2026-01-02T00:00:01Z","message":{"role":"user","content":[{"type":"text","text":"another"},{"type":"image","data":"` + encodedPicture + `","mimeType":"image/png"}]}}` + "\n"); err != nil {
		t.Fatal(err)
	}
	if err := appended.Close(); err != nil {
		t.Fatal(err)
	}
	if err := pruner.PruneSessions(context.Background(), cutoff); err != nil {
		t.Fatal(err)
	}
	assertStripped(t, closed)
	if !strings.Contains(readFile(t, closed), `"text":"a <b>label</b> & more"`) {
		t.Errorf("rewriting changed an untouched line: %s", readFile(t, closed))
	}
}
