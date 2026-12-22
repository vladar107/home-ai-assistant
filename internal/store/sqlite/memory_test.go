package sqlite

import (
	"slices"
	"testing"
	"time"

	"github.com/vladar107/home-ai-assistant/internal/memory"
)

func TestMigrationLearnedMemoryKeepsExistingRows(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := migrateUpTo(t, ctx, "026")
	exec(t, ctx, db,
		`INSERT INTO principals (id, display_name) VALUES ('alice', 'Alice'), ('bob', 'Bob')`,
		`INSERT INTO memory_entries (id, principal_id, kind, text, source, created_at, updated_at)
		 VALUES ('cccccccc', 'alice', 'fact', 'Has a garden.', 'model', '2026-09-01T10:00:00.000Z', '2026-09-01T10:00:00.000Z'),
		        ('aaaaaaaa', 'alice', 'fact', 'Has a bicycle.', 'confirmed', '2026-09-01T10:00:00.000Z', '2026-09-02T10:00:00.000Z'),
		        ('bbbbbbbb', 'bob', 'instruction', 'Answer briefly.', 'confirmed', '2026-09-03T10:00:00.000Z', '2026-09-03T10:00:00.000Z')`,
		`INSERT INTO memory_settings (principal_id, enabled) VALUES ('alice', 0), ('bob', 1)`,
	)

	if err := migrate(ctx, db); err != nil {
		t.Fatal(err)
	}
	store := &Store{db: db}
	at := time.Date(2026, 9, 1, 10, 0, 0, 0, time.UTC)
	for principal, want := range map[string][]memory.Entry{
		"alice": {
			{ID: "cccccccc", PrincipalID: "alice", Kind: memory.KindFact, Text: "Has a garden.", Source: memory.SourceModel, CreatedAt: at, UpdatedAt: at},
			{ID: "aaaaaaaa", PrincipalID: "alice", Kind: memory.KindFact, Text: "Has a bicycle.", Source: memory.SourceConfirmed, CreatedAt: at, UpdatedAt: at.Add(24 * time.Hour)},
		},
		"bob": {
			{ID: "bbbbbbbb", PrincipalID: "bob", Kind: memory.KindInstruction, Text: "Answer briefly.", Source: memory.SourceConfirmed, CreatedAt: at.Add(48 * time.Hour), UpdatedAt: at.Add(48 * time.Hour)},
		},
	} {
		if entries, err := store.ListMemory(ctx, principal); err != nil || !slices.Equal(entries, want) {
			t.Fatalf("%s's memory after migration = %+v %v, want %+v", principal, entries, err, want)
		}
		if enabled, err := store.MemoryEnabled(ctx, principal); err != nil || enabled != (principal == "bob") {
			t.Fatalf("%s's memory switch after migration = %v %v", principal, enabled, err)
		}
		if learn, err := store.LearnFromFeedback(ctx, principal); err != nil || !learn {
			t.Fatalf("%s's learning switch after migration = %v %v, want on", principal, learn, err)
		}
	}
	learned := memory.Entry{ID: "dddddddd", PrincipalID: "alice", Kind: memory.KindInstruction, Text: "Use short lists.", Source: memory.SourceLearned, CreatedAt: at, UpdatedAt: at}
	if err := store.AddMemory(ctx, learned); err != nil {
		t.Fatalf("learned instruction after migration: %v", err)
	}
	foreignKeysHold(t, ctx, db)
}
