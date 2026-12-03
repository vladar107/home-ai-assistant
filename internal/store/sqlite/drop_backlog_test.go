package sqlite

import "testing"

// Migration 077 drops the backlog's table and index with the rows in it, and the principal they
// belonged to stays.
func TestMigrationDropBacklogRemovesTheTable(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := migrateUpTo(t, ctx, "077")
	exec(t, ctx, db,
		`INSERT INTO principals (id, display_name) VALUES ('alice', 'Alice')`,
		`INSERT INTO backlog_items (id, principal_id, title, details, status, created_at, updated_at)
		 VALUES ('aaaaaaa1', 'alice', 'Chart the weather', '', 'open', '2026-10-01T00:00:00.000Z', '2026-10-01T00:00:00.000Z')`,
	)

	if err := migrate(ctx, db); err != nil {
		t.Fatal(err)
	}
	var left int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE name IN ('backlog_items', 'backlog_items_principal_idx')`).Scan(&left); err != nil || left != 0 {
		t.Fatalf("backlog schema objects after migration = %d %v", left, err)
	}
	var principals int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM principals WHERE id = 'alice'`).Scan(&principals); err != nil || principals != 1 {
		t.Fatalf("principals after migration = %d %v", principals, err)
	}
	foreignKeysHold(t, ctx, db)
}
