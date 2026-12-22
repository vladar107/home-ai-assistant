package sqlite

import (
	"testing"

	"github.com/vladar107/home-ai-assistant/internal/approval"
)

func TestMigrationApprovalLanguageFlagsExistingWarnedRecords(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := migrateUpTo(t, ctx, "062")
	hash := "0000000000000000000000000000000000000000000000000000000000000000"
	if _, err := db.ExecContext(ctx, `INSERT INTO principals (id, display_name) VALUES ('alice', 'Alice')`); err != nil {
		t.Fatal(err)
	}
	summaries := map[string]string{
		"aaaaaaaaaaaaaaaa": approval.IntentWarning + "\n\nRename the note",
		"bbbbbbbbbbbbbbbb": approval.DirectIntentWarning + "\n\nRename the note",
		"cccccccccccccccc": "Rename the note",
		"dddddddddddddddd": "Rename the note\n\n" + approval.IntentWarning,
	}
	for id, summary := range summaries {
		if _, err := db.ExecContext(ctx,
			`INSERT INTO approvals (id, bundle_id, position, principal_id, tool, arguments, arguments_hash, summary, status, created_at, expires_at)
			 VALUES (?, ?, 0, 'alice', 'note_write', '{}', ?, ?, 'pending', '2026-09-01T10:00:00.000Z', '2099-09-01T10:10:00.000Z')`,
			id, id, hash, summary); err != nil {
			t.Fatal(err)
		}
	}
	if err := migrate(ctx, db); err != nil {
		t.Fatal(err)
	}
	store := &Store{db: db}
	for id, want := range map[string]bool{"aaaaaaaaaaaaaaaa": true, "bbbbbbbbbbbbbbbb": true, "cccccccccccccccc": false, "dddddddddddddddd": false} {
		record, found, err := store.LoadApproval(ctx, id)
		if err != nil || !found || record.Warned != want || record.UserOutcome != "" {
			t.Fatalf("%s after migration = %+v %v %v, want warned %v", id, record, found, err, want)
		}
	}
}
