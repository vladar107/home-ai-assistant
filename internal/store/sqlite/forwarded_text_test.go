package sqlite

import (
	"context"
	"testing"

	"github.com/vladar107/home-ai-assistant/internal/conversation"
)

func TestForwardedTextIsClearedWithTheMessage(t *testing.T) {
	t.Parallel()
	alice := conversation.Lane{PrincipalID: "alice"}
	const requestID = "33333333-3333-4333-8333-333333333333"
	for _, tc := range []struct {
		name   string
		claim  bool
		finish func(ctx context.Context, store *Store) error
	}{
		{"response saved", true, func(ctx context.Context, store *Store) error {
			_, err := store.SaveConversationResponse(ctx, requestID, "answer", "")
			return err
		}},
		{"interrupted by a restart", true, func(ctx context.Context, store *Store) error {
			_, err := store.RecoverConversations(ctx)
			return err
		}},
		{"cancelled", false, func(ctx context.Context, store *Store) error {
			_, err := store.CancelPendingConversation(ctx, alice)
			return err
		}},
		{"cancelled for the user", false, func(ctx context.Context, store *Store) error {
			_, err := store.CancelPrincipalConversations(ctx, "alice")
			return err
		}},
		{"reset", false, func(ctx context.Context, store *Store) error {
			_, _, err := store.ResetConversation(ctx, alice)
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			store, ctx := openTestStore(t)
			if _, err := store.EnqueueConversation(ctx, conversation.EnqueueInput{
				BotUserID: 999, TelegramUpdateID: 1, TelegramMessageID: 1001, PrincipalID: "alice", ChatID: 101,
				Message: "is this true?", ForwardedText: "The museum is free on Sunday.", Forwarded: true,
			}, conversation.Session{
				ID: "11111111-1111-4111-8111-111111111111", PrincipalID: "alice", RuntimeSessionID: "22222222-2222-4222-8222-222222222222",
			}, requestID, nil); err != nil {
				t.Fatal(err)
			}
			waiting, found, err := store.NextConversationRequest(ctx, alice)
			if err != nil || !found || waiting.Message != "is this true?" || waiting.ForwardedText != "The museum is free on Sunday." || !waiting.Forwarded {
				t.Fatalf("waiting request = %+v %v %v, want both texts apart", waiting, found, err)
			}
			if tc.claim {
				if claimed, err := store.ClaimConversationRequest(ctx, requestID); err != nil || !claimed {
					t.Fatalf("claim = %v %v", claimed, err)
				}
			}
			if err := tc.finish(ctx, store); err != nil {
				t.Fatal(err)
			}
			if kept := countRows(t, store, `SELECT count(*) FROM conversation_requests WHERE message <> '' OR forwarded_text <> ''`); kept != 0 {
				t.Fatal("the request kept a text of the user or a forwarded one")
			}
		})
	}
}

func TestMigrationForwardedTextMovesTheTextOfWaitingForwards(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := migrateUpTo(t, ctx, "085")
	const sessionID = "11111111-1111-4111-8111-111111111111"
	exec(t, ctx, db,
		`INSERT INTO principals (id, display_name) VALUES ('alice', 'Alice')`,
		`INSERT INTO conversation_sessions (id, principal_id, runtime_session_id) VALUES ('`+sessionID+`', 'alice', 'aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa')`,
		`INSERT INTO conversation_requests (id, bot_user_id, telegram_update_id, principal_id, chat_id, session_id, message, forwarded, state, started_at, finished_at) VALUES
		 ('00000000-0000-4000-8000-000000000001', 999, 1, 'alice', 101, '`+sessionID+`', 'a waiting forward', 1, 'queued', NULL, NULL),
		 ('00000000-0000-4000-8000-000000000002', 999, 2, 'alice', 101, '`+sessionID+`', 'a running forward', 1, 'running', '2026-12-01T00:00:00.000Z', NULL),
		 ('00000000-0000-4000-8000-000000000003', 999, 3, 'alice', 101, '`+sessionID+`', 'an own question', 0, 'queued', NULL, NULL),
		 ('00000000-0000-4000-8000-000000000004', 999, 4, 'alice', 101, '`+sessionID+`', '', 1, 'delivered', '2026-12-01T00:00:00.000Z', '2026-12-01T00:00:01.000Z')`,
	)
	if err := migrate(ctx, db); err != nil {
		t.Fatal(err)
	}
	for updateID, want := range map[int64][2]string{
		1: {"", "a waiting forward"},
		2: {"", "a running forward"},
		3: {"an own question", ""},
		4: {"", ""},
	} {
		request, found, err := loadConversationByUpdate(ctx, db, 999, updateID)
		if err != nil || !found || [2]string{request.Message, request.ForwardedText} != want || request.Forwarded != (updateID != 3) {
			t.Errorf("request %d after migration = %+v %v %v, want message and forwarded text %q", updateID, request, found, err, want)
		}
	}
	foreignKeysHold(t, ctx, db)
}
