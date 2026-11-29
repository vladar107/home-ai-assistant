package sqlite

import (
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/vladar107/home-ai-assistant/internal/conversation"
	"github.com/vladar107/home-ai-assistant/internal/locale"
)

// A conversation starts in its user's interface language, English without a choice. A tag of
// English or Russian sets both values, any other tag only the tag, and a request finds the language
// of its conversation even once /new closed it.
func TestConversationLanguageStartsFromTheChoiceAndKeepsTheLastFixedOne(t *testing.T) {
	t.Parallel()
	store, ctx := openTestStore(t)
	if err := store.SaveLanguage(ctx, "alice", locale.Russian); err != nil {
		t.Fatal(err)
	}
	alice := conversation.Lane{PrincipalID: "alice"}
	session := tabMessage(t, store, alice, 1)
	want := func(what string, got locale.ConversationLanguage, err error, tag string, fixed locale.Language) {
		t.Helper()
		if err != nil || got.SessionID != session || got.Tag != tag || !got.HasFixed || got.Fixed != fixed {
			t.Fatalf("%s = %+v %v, want %s with fixed %v in %s", what, got, err, tag, fixed, session)
		}
	}
	held, err := store.LaneLanguage(ctx, "alice", 0)
	want("a new conversation", held, err, "ru", locale.Russian)
	if bob := tabMessage(t, store, conversation.Lane{PrincipalID: "bob"}, 2); bob == "" {
		t.Fatal("bob's message joined no conversation")
	}
	if held, err := store.LaneLanguage(ctx, "bob", 0); err != nil || held.Tag != "en" || !held.HasFixed || held.Fixed != locale.English {
		t.Fatalf("a conversation of a user without a choice = %+v %v, want English", held, err)
	}

	for _, step := range []struct {
		tag   string
		fixed locale.Language
	}{
		{"en", locale.English},
		{"nl", locale.English},
		{"ru", locale.Russian},
		{"uk", locale.Russian},
		{"en-GB", locale.English},
	} {
		if err := store.SetSessionLanguage(ctx, "alice", session, step.tag); err != nil {
			t.Fatal(err)
		}
		held, err := store.LaneLanguage(ctx, "alice", 0)
		want("after "+step.tag, held, err, step.tag, step.fixed)
	}
	if err := store.SetSessionLanguage(ctx, "bob", session, "ru"); err == nil {
		t.Fatal("bob set the language of alice's conversation")
	}
	if err := store.SetSessionLanguage(ctx, "alice", session, " "); err == nil {
		t.Fatal("an empty tag was saved")
	}

	request := "00000001-2222-4222-8222-222222222222"
	if _, _, err := store.ResetConversation(ctx, alice); err != nil {
		t.Fatal(err)
	}
	if held, err := store.LaneLanguage(ctx, "alice", 0); err != nil || held != (locale.ConversationLanguage{}) {
		t.Fatalf("the lane after /new = %+v %v, want no conversation", held, err)
	}
	held, err = store.RequestLanguage(ctx, "alice", request)
	want("the closed conversation's request", held, err, "en-GB", locale.English)
	if held, err := store.RequestLanguage(ctx, "bob", request); err != nil || held != (locale.ConversationLanguage{}) {
		t.Fatalf("alice's request read as bob's = %+v %v", held, err)
	}

	if err := store.SaveLanguage(ctx, "alice", locale.English); err != nil {
		t.Fatal(err)
	}
	next := tabMessage(t, store, alice, 3)
	if held, err := store.LaneLanguage(ctx, "alice", 0); err != nil || held.SessionID != next || held.Tag != "en" || held.Fixed != locale.English {
		t.Fatalf("the conversation after /new = %+v %v, want it started from the new choice", held, err)
	}
}

// A conversation started before migration 073 holds no language, so its fixed texts read the
// interface language, and setting a tag on it works.
func TestMigrationConversationLanguageLeavesEarlierConversationsEmpty(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	path, err := filepath.Abs(filepath.Join(t.TempDir(), "assistant.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", dataSourceName(path))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	migrations, err := loadMigrations()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, createMigrationsTable); err != nil {
		t.Fatal(err)
	}
	for _, m := range migrations {
		if m.name >= "073" {
			break
		}
		if _, err := db.ExecContext(ctx, m.sql); err != nil {
			t.Fatalf("apply %s: %v", m.name, err)
		}
		if _, err := db.ExecContext(ctx, `INSERT INTO schema_migrations (version, name, checksum, applied_at) VALUES (?, ?, ?, ?)`, m.version, m.name, m.checksum, "2026-11-01T00:00:00Z"); err != nil {
			t.Fatal(err)
		}
	}
	const (
		sessionID = "11111111-1111-4111-8111-111111111111"
		requestID = "33333333-3333-4333-8333-333333333333"
	)
	for _, statement := range []string{
		`INSERT INTO principals (id, display_name) VALUES ('alice', 'Alice')`,
		`INSERT INTO principal_languages (principal_id, language) VALUES ('alice', 'ru')`,
		`INSERT INTO conversation_sessions (id, principal_id, runtime_session_id) VALUES ('` + sessionID + `', 'alice', 'aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa')`,
		`INSERT INTO conversation_requests (id, bot_user_id, telegram_update_id, telegram_message_id, principal_id, chat_id, session_id, message)
		 VALUES ('` + requestID + `', 999, 7, 1007, 'alice', 101, '` + sessionID + `', 'hello')`,
	} {
		if _, err := db.ExecContext(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	if err := migrate(ctx, db); err != nil {
		t.Fatal(err)
	}
	store := &Store{db: db}

	held, err := store.RequestLanguage(ctx, "alice", requestID)
	if err != nil || held.SessionID != sessionID || held.Tag != "" || held.HasFixed {
		t.Fatalf("an earlier conversation = %+v %v, want it to hold no language", held, err)
	}
	if language, err := locale.FixedLanguage(ctx, store, "alice", held); err != nil || language != locale.Russian {
		t.Fatalf("its fixed language = %v %v, want the Russian choice", language, err)
	}
	if err := store.SetSessionLanguage(ctx, "alice", sessionID, "nl"); err != nil {
		t.Fatal(err)
	}
	if held, err := store.LaneLanguage(ctx, "alice", 0); err != nil || held.Tag != "nl" || held.HasFixed {
		t.Fatalf("after nl = %+v %v, want the tag and still no fixed language", held, err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE conversation_sessions SET fixed_language = 'nl' WHERE id = ?`, sessionID); err == nil {
		t.Fatal("a fixed language outside English and Russian was stored")
	}
}
