package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/vladar107/home-ai-assistant/internal/research"
)

var _ research.Repository = (*Store)(nil)

func (s *Store) LoadResearchNotes(ctx context.Context, principalID string) (research.Notes, bool, error) {
	if s == nil || s.db == nil {
		return research.Notes{}, false, fmt.Errorf("load research notes: SQLite store is not open")
	}
	var notes research.Notes
	var outside, private int
	var updatedAt string
	err := s.db.QueryRowContext(ctx, `SELECT notes, outside, private, updated_at FROM research_notes WHERE principal_id = ?`, principalID).
		Scan(&notes.Text, &outside, &private, &updatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return research.Notes{}, false, nil
	}
	if err != nil {
		return research.Notes{}, false, fmt.Errorf("load research notes: %w", err)
	}
	notes.Outside, notes.Private = outside == 1, private == 1
	if notes.UpdatedAt, err = time.Parse(time.RFC3339Nano, updatedAt); err != nil {
		return research.Notes{}, false, fmt.Errorf("parse research notes time: %w", err)
	}
	return notes, true, nil
}

// SaveResearchNotes keeps the outside and private marks in the statement that replaces the notes,
// so they cannot be lost between a read and the write.
func (s *Store) SaveResearchNotes(ctx context.Context, principalID string, notes research.Notes) error {
	if s == nil || s.db == nil {
		return fmt.Errorf("save research notes: SQLite store is not open")
	}
	if _, err := s.db.ExecContext(ctx,
		`INSERT INTO research_notes (principal_id, notes, outside, private, updated_at) VALUES (?, ?, ?, ?, ?)
		 ON CONFLICT (principal_id) DO UPDATE SET notes = excluded.notes, outside = max(outside, excluded.outside),
		 private = max(private, excluded.private), updated_at = excluded.updated_at`,
		principalID, notes.Text, boolInt(notes.Outside), boolInt(notes.Private), formatTime(notes.UpdatedAt)); err != nil {
		return fmt.Errorf("save research notes: %w", err)
	}
	return nil
}

func (s *Store) DeleteResearchNotes(ctx context.Context, principalID string) error {
	if s == nil || s.db == nil {
		return fmt.Errorf("delete research notes: SQLite store is not open")
	}
	if _, err := s.db.ExecContext(ctx, `DELETE FROM research_notes WHERE principal_id = ?`, principalID); err != nil {
		return fmt.Errorf("delete research notes: %w", err)
	}
	return nil
}

func (s *Store) CreateResearchFind(ctx context.Context, principalID string, find research.Find) error {
	if s == nil || s.db == nil {
		return fmt.Errorf("create research find: SQLite store is not open")
	}
	if _, err := s.db.ExecContext(ctx,
		`INSERT INTO research_finds (principal_id, id, text, outside, private, sent_at) VALUES (?, ?, ?, ?, ?, ?)
		 ON CONFLICT (principal_id, id) DO NOTHING`,
		principalID, find.ID, find.Text, boolInt(find.Outside), boolInt(find.Private), formatTime(find.SentAt)); err != nil {
		return fmt.Errorf("create research find: %w", err)
	}
	return nil
}

func (s *Store) ListResearchFinds(ctx context.Context, principalID string, since time.Time) ([]research.Find, error) {
	if s == nil || s.db == nil {
		return nil, fmt.Errorf("list research finds: SQLite store is not open")
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, text, outside, private, sent_at, reaction_class, reaction_emoji, reacted_at FROM research_finds
		 WHERE principal_id = ? AND sent_at >= ? ORDER BY sent_at DESC, rowid DESC`, principalID, formatTime(since))
	if err != nil {
		return nil, fmt.Errorf("list research finds: %w", err)
	}
	defer rows.Close()
	var finds []research.Find
	for rows.Next() {
		var find research.Find
		var outside, private int
		var sentAt string
		var reactedAt sql.NullString
		if err := rows.Scan(&find.ID, &find.Text, &outside, &private, &sentAt, &find.Reaction, &find.Emoji, &reactedAt); err != nil {
			return nil, fmt.Errorf("scan research find: %w", err)
		}
		find.Outside, find.Private = outside == 1, private == 1
		if find.SentAt, err = time.Parse(time.RFC3339Nano, sentAt); err != nil {
			return nil, fmt.Errorf("parse research find time: %w", err)
		}
		if reactedAt.Valid {
			if find.ReactedAt, err = time.Parse(time.RFC3339Nano, reactedAt.String); err != nil {
				return nil, fmt.Errorf("parse research reaction time: %w", err)
			}
		}
		finds = append(finds, find)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list research finds: %w", err)
	}
	return finds, nil
}

func (s *Store) CountResearchFinds(ctx context.Context, principalID string, from, until time.Time) (int, error) {
	if s == nil || s.db == nil {
		return 0, fmt.Errorf("count research finds: SQLite store is not open")
	}
	var count int
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM research_finds WHERE principal_id = ? AND sent_at >= ? AND sent_at < ?`,
		principalID, formatTime(from), formatTime(until)).Scan(&count); err != nil {
		return 0, fmt.Errorf("count research finds: %w", err)
	}
	return count, nil
}

func (s *Store) ReactResearchFind(ctx context.Context, principalID, id, class, emoji string, at time.Time) (bool, error) {
	if s == nil || s.db == nil {
		return false, fmt.Errorf("react to research find: SQLite store is not open")
	}
	var reactedAt any
	if class != "" {
		reactedAt = formatTime(at)
	}
	return s.execOne(ctx, "react to research find",
		`UPDATE research_finds SET reaction_class = ?, reaction_emoji = ?, reacted_at = ? WHERE principal_id = ? AND id = ?`,
		class, emoji, reactedAt, principalID, id)
}

func (s *Store) PruneResearchFinds(ctx context.Context, before time.Time) (int, error) {
	if s == nil || s.db == nil {
		return 0, fmt.Errorf("prune research finds: SQLite store is not open")
	}
	return s.execCount(ctx, "prune research finds", `DELETE FROM research_finds WHERE sent_at < ?`, formatTime(before))
}

func (s *Store) ForgetResearch(ctx context.Context, principalID string) error {
	if s == nil || s.db == nil {
		return fmt.Errorf("forget research: SQLite store is not open")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin forget research: %w", err)
	}
	defer tx.Rollback()
	for _, table := range []string{"research_notes", "research_finds"} {
		if _, err := tx.ExecContext(ctx, `DELETE FROM `+table+` WHERE principal_id = ?`, principalID); err != nil {
			return fmt.Errorf("forget research: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit forget research: %w", err)
	}
	return nil
}
