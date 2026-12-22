package sqlite

import "testing"

func TestMigrationModelChoiceKeepsExistingRows(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := migrateUpTo(t, ctx, "041")
	exec(t, ctx, db,
		`INSERT INTO principals (id, display_name) VALUES ('alice', 'Alice')`,
		`INSERT INTO tasks (id, principal_id, chat_id, request_message_id, title, brief, session_id, status, attempts, created_at, updated_at)
		 VALUES ('0123456789abcdef', 'alice', 101, 5, 'Compare', 'Compare two options', '01234567-89ab-cdef-0123-456789abcdef', 'queued', 0,
		         '2026-10-01T00:00:00Z', '2026-10-01T00:00:00Z')`,
	)

	if err := migrate(ctx, db); err != nil {
		t.Fatal(err)
	}
	store := &Store{db: db}
	if count := countRows(t, store, `SELECT count(*) FROM tasks WHERE id = '0123456789abcdef' AND model IS NULL AND effort IS NULL`); count != 1 {
		t.Fatalf("existing task after migration: %d matching rows", count)
	}
	if count := countRows(t, store, `SELECT count(*) FROM conversation_lane_models`); count != 0 {
		t.Fatalf("lane models after migration = %d", count)
	}
}
