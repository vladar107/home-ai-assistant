package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/vladar107/home-ai-assistant/internal/conversation"
	"github.com/vladar107/home-ai-assistant/internal/thread"
)

// A watch has no title, so the name of a conversation about one is read from its last alert.
var objectTables = map[string]string{
	thread.ObjectTrip:    "trips",
	thread.ObjectProject: "projects",
	thread.ObjectWatch:   "watches",
}

func objectDestinationMatch(column string) (string, []any) {
	kinds := thread.ObjectKinds()
	conditions := make([]string, 0, len(kinds))
	arguments := make([]any, 0, len(kinds))
	for _, kind := range kinds {
		conditions = append(conditions, column+" LIKE ?")
		arguments = append(arguments, thread.ObjectDestination(kind, "%"))
	}
	return "(" + strings.Join(conditions, " OR ") + ")", arguments
}

func (s *Store) AddTab(ctx context.Context, principalID string, threadID int64, name, namedBy string) (bool, error) {
	if s == nil || s.db == nil {
		return false, fmt.Errorf("add tab: SQLite store is not open")
	}
	result, err := s.db.ExecContext(
		ctx,
		`INSERT INTO telegram_tabs (principal_id, thread_id, name, named_by) VALUES (?, ?, ?, ?)
		 ON CONFLICT (principal_id, thread_id) DO NOTHING`,
		principalID,
		threadID,
		name,
		namedBy,
	)
	if err != nil {
		return false, fmt.Errorf("add tab: %w", err)
	}
	added, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("add tab: %w", err)
	}
	return added > 0, nil
}

func (s *Store) RenameTab(ctx context.Context, principalID string, threadID int64, name string) (bool, error) {
	if s == nil || s.db == nil {
		return false, fmt.Errorf("rename tab: SQLite store is not open")
	}
	result, err := s.db.ExecContext(
		ctx,
		`INSERT INTO telegram_tabs (principal_id, thread_id, name, named_by) VALUES (?, ?, ?, 'user')
		 ON CONFLICT (principal_id, thread_id) DO UPDATE
		 SET name = excluded.name, named_by = 'user', updated_at = strftime('%Y-%m-%dT%H:%M:%fZ', 'now')
		 WHERE telegram_tabs.named_by <> 'fixed'
		   AND (telegram_tabs.name <> excluded.name OR telegram_tabs.named_by <> 'user')`,
		principalID,
		threadID,
		name,
	)
	if err != nil {
		return false, fmt.Errorf("rename tab: %w", err)
	}
	renamed, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("rename tab: %w", err)
	}
	return renamed > 0, nil
}

func (s *Store) ConfirmTab(ctx context.Context, principalID string, threadID int64) (bool, error) {
	if s == nil || s.db == nil {
		return false, fmt.Errorf("confirm tab: SQLite store is not open")
	}
	result, err := s.db.ExecContext(
		ctx,
		`UPDATE telegram_tabs
		 SET updated_at = CASE WHEN confirmed_at IS NULL THEN strftime('%Y-%m-%dT%H:%M:%fZ', 'now') ELSE updated_at END,
		     confirmed_at = COALESCE(confirmed_at, strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
		 WHERE principal_id = ? AND thread_id = ?`,
		principalID,
		threadID,
	)
	if err != nil {
		return false, fmt.Errorf("confirm tab: %w", err)
	}
	known, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("confirm tab: %w", err)
	}
	return known > 0, nil
}

func (s *Store) Tab(ctx context.Context, principalID string, threadID int64) (thread.Tab, bool, error) {
	if s == nil || s.db == nil {
		return thread.Tab{}, false, fmt.Errorf("load tab: SQLite store is not open")
	}
	tab := thread.Tab{ThreadID: threadID}
	var created string
	err := s.db.QueryRowContext(
		ctx,
		`SELECT name, named_by, COALESCE(icon_custom_emoji_id, ''), COALESCE(named_session_id, ''), COALESCE(subject, ''), confirmed_at IS NOT NULL, created_at
		 FROM telegram_tabs WHERE principal_id = ? AND thread_id = ?`,
		principalID,
		threadID,
	).Scan(&tab.Name, &tab.NamedBy, &tab.IconCustomEmojiID, &tab.NamedSessionID, &tab.Subject, &tab.Confirmed, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return thread.Tab{}, false, nil
	}
	if err != nil {
		return thread.Tab{}, false, fmt.Errorf("load tab: %w", err)
	}
	if tab.CreatedAt, err = time.Parse(conversationTimeLayout, created); err != nil {
		return thread.Tab{}, false, fmt.Errorf("load tab: invalid creation time")
	}
	return tab, true, nil
}

func (s *Store) ClaimTabName(ctx context.Context, principalID string, threadID int64, sessionID string) (bool, error) {
	if s == nil || s.db == nil {
		return false, fmt.Errorf("claim tab name: SQLite store is not open")
	}
	result, err := s.db.ExecContext(
		ctx,
		`UPDATE telegram_tabs SET named_session_id = ?, updated_at = strftime('%Y-%m-%dT%H:%M:%fZ', 'now')
		 WHERE principal_id = ? AND thread_id = ? AND named_by = 'bot' AND named_session_id IS NOT ?`,
		sessionID,
		principalID,
		threadID,
		sessionID,
	)
	if err != nil {
		return false, fmt.Errorf("claim tab name: %w", err)
	}
	claimed, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("claim tab name: %w", err)
	}
	return claimed > 0, nil
}

// An empty icon keeps the tab's icon, as Telegram does.
func (s *Store) NameBotTab(ctx context.Context, principalID string, threadID int64, sessionID, name, iconCustomEmojiID string) (bool, error) {
	if s == nil || s.db == nil {
		return false, fmt.Errorf("name tab: SQLite store is not open")
	}
	result, err := s.db.ExecContext(
		ctx,
		`UPDATE telegram_tabs
		 SET name = ?, icon_custom_emoji_id = COALESCE(NULLIF(?, ''), icon_custom_emoji_id),
		     updated_at = strftime('%Y-%m-%dT%H:%M:%fZ', 'now')
		 WHERE principal_id = ? AND thread_id = ? AND named_by = 'bot' AND named_session_id = ?`,
		name,
		iconCustomEmojiID,
		principalID,
		threadID,
		sessionID,
	)
	if err != nil {
		return false, fmt.Errorf("name tab: %w", err)
	}
	named, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("name tab: %w", err)
	}
	return named > 0, nil
}

// The object's summary message was in the tab, so it is forgotten with it.
func (s *Store) DeleteTab(ctx context.Context, principalID string, threadID int64) error {
	if s == nil || s.db == nil {
		return fmt.Errorf("delete tab: SQLite store is not open")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin tab delete: %w", err)
	}
	defer tx.Rollback()
	var subject sql.NullString
	err = tx.QueryRowContext(
		ctx,
		`DELETE FROM telegram_tabs WHERE principal_id = ? AND thread_id = ? RETURNING subject`,
		principalID,
		threadID,
	).Scan(&subject)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("delete tab: %w", err)
	}
	if kind, id, isObject := thread.ObjectOf(subject.String); isObject {
		if _, err := tx.ExecContext(
			ctx,
			`UPDATE `+objectTables[kind]+` SET summary_message_id = NULL WHERE principal_id = ? AND id = ?`,
			principalID,
			id,
		); err != nil {
			return fmt.Errorf("forget %s summary: %w", kind, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit tab delete: %w", err)
	}
	return nil
}

// Both tabs count as named by the user from then on, except a taken tab the bot made for the object
// it served before, whose fixed name follows the new object's title. Summaries are forgotten
// because their messages were in the tabs the objects left.
func (s *Store) TakeTab(ctx context.Context, principalID string, threadID int64, subject, holder string) (bool, error) {
	if s == nil || s.db == nil {
		return false, fmt.Errorf("take tab: SQLite store is not open")
	}
	kind, id, isObject := thread.ObjectOf(subject)
	if !isObject || subject == holder {
		return false, fmt.Errorf("take tab: invalid subject")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("begin tab take: %w", err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(
		ctx,
		`UPDATE telegram_tabs SET subject = NULL, named_by = 'user', updated_at = strftime('%Y-%m-%dT%H:%M:%fZ', 'now')
		 WHERE principal_id = ? AND subject = ?`,
		principalID,
		subject,
	); err != nil {
		return false, fmt.Errorf("leave %s tab: %w", kind, err)
	}
	result, err := tx.ExecContext(
		ctx,
		`UPDATE telegram_tabs
		 SET subject = ?, named_by = CASE WHEN named_by = 'fixed' THEN 'fixed' ELSE 'user' END,
		     updated_at = strftime('%Y-%m-%dT%H:%M:%fZ', 'now')
		 WHERE principal_id = ? AND thread_id = ? AND COALESCE(subject, '') = ?`,
		subject,
		principalID,
		threadID,
		holder,
	)
	if err != nil {
		return false, fmt.Errorf("take tab: %w", err)
	}
	taken, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("take tab: %w", err)
	}
	if taken == 0 {
		return false, nil
	}
	if _, err := tx.ExecContext(
		ctx,
		`UPDATE `+objectTables[kind]+` SET summary_message_id = NULL WHERE principal_id = ? AND id = ?`,
		principalID,
		id,
	); err != nil {
		return false, fmt.Errorf("forget %s summary: %w", kind, err)
	}
	if heldKind, heldID, held := thread.ObjectOf(holder); held {
		if _, err := tx.ExecContext(
			ctx,
			`UPDATE `+objectTables[heldKind]+` SET summary_message_id = NULL WHERE principal_id = ? AND id = ?`,
			principalID,
			heldID,
		); err != nil {
			return false, fmt.Errorf("forget %s summary: %w", heldKind, err)
		}
	}
	if err := moveSubjectConversations(ctx, tx, conversation.Lane{PrincipalID: principalID, ThreadID: threadID}, subject, holder); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("commit tab take: %w", err)
	}
	return true, nil
}

func (s *Store) LaneLastRequest(ctx context.Context, lane conversation.Lane) (time.Time, bool, error) {
	if s == nil || s.db == nil {
		return time.Time{}, false, fmt.Errorf("load last lane request: SQLite store is not open")
	}
	var last sql.NullString
	if err := s.db.QueryRowContext(
		ctx,
		`SELECT MAX(created_at) FROM conversation_requests WHERE principal_id = ? AND thread_id = ?`,
		lane.PrincipalID,
		lane.ThreadID,
	).Scan(&last); err != nil {
		return time.Time{}, false, fmt.Errorf("load last lane request: %w", err)
	}
	if !last.Valid {
		return time.Time{}, false, nil
	}
	at, err := time.Parse(conversationTimeLayout, last.String)
	if err != nil {
		return time.Time{}, false, fmt.Errorf("load last lane request: invalid creation time")
	}
	return at, true, nil
}

func (s *Store) SubjectTab(ctx context.Context, principalID, subject string) (int64, bool, error) {
	if s == nil || s.db == nil {
		return 0, false, fmt.Errorf("load subject tab: SQLite store is not open")
	}
	var threadID int64
	err := s.db.QueryRowContext(
		ctx,
		`SELECT thread_id FROM telegram_tabs WHERE principal_id = ? AND subject = ?`,
		principalID,
		subject,
	).Scan(&threadID)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, fmt.Errorf("load subject tab: %w", err)
	}
	return threadID, true, nil
}

// The notice of the tab's creation may have recorded it first, as a tab the bot named, so that row
// is taken over.
func (s *Store) AddSubjectTab(ctx context.Context, principalID string, threadID int64, name, subject string) error {
	if s == nil || s.db == nil {
		return fmt.Errorf("add subject tab: SQLite store is not open")
	}
	result, err := s.db.ExecContext(
		ctx,
		`INSERT INTO telegram_tabs (principal_id, thread_id, name, named_by, subject) VALUES (?, ?, ?, 'fixed', ?)
		 ON CONFLICT (principal_id, thread_id) DO UPDATE
		 SET name = excluded.name, named_by = 'fixed', subject = excluded.subject,
		     updated_at = strftime('%Y-%m-%dT%H:%M:%fZ', 'now')
		 WHERE telegram_tabs.subject IS NULL AND telegram_tabs.named_by <> 'user'`,
		principalID,
		threadID,
		name,
		subject,
	)
	if err != nil {
		return fmt.Errorf("add subject tab: %w", err)
	}
	recorded, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("add subject tab: %w", err)
	}
	if recorded == 0 {
		return fmt.Errorf("add subject tab: the tab is already recorded")
	}
	return nil
}

func (s *Store) SetFixedTabName(ctx context.Context, principalID string, threadID int64, name string) error {
	if s == nil || s.db == nil {
		return fmt.Errorf("set tab name: SQLite store is not open")
	}
	if _, err := s.db.ExecContext(
		ctx,
		`UPDATE telegram_tabs
		 SET name = ?, updated_at = strftime('%Y-%m-%dT%H:%M:%fZ', 'now')
		 WHERE principal_id = ? AND thread_id = ? AND named_by = 'fixed'`,
		name,
		principalID,
		threadID,
	); err != nil {
		return fmt.Errorf("set tab name: %w", err)
	}
	return nil
}

func (s *Store) SetFixedTabIcon(ctx context.Context, principalID string, threadID int64, iconCustomEmojiID string) error {
	if s == nil || s.db == nil {
		return fmt.Errorf("set tab icon: SQLite store is not open")
	}
	if _, err := s.db.ExecContext(
		ctx,
		`UPDATE telegram_tabs
		 SET icon_custom_emoji_id = ?, updated_at = strftime('%Y-%m-%dT%H:%M:%fZ', 'now')
		 WHERE principal_id = ? AND thread_id = ? AND named_by = 'fixed'`,
		iconCustomEmojiID,
		principalID,
		threadID,
	); err != nil {
		return fmt.Errorf("set tab icon: %w", err)
	}
	return nil
}
