package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/vladar107/home-ai-assistant/internal/memory"
)

var _ memory.DailyNotes = (*Store)(nil)

func (s *Store) SaveDailyNote(ctx context.Context, principalID string, note memory.DailyNote) (bool, error) {
	if s == nil || s.db == nil {
		return false, fmt.Errorf("save daily note: SQLite store is not open")
	}
	return s.execOne(ctx, "save daily note",
		`INSERT INTO memory_daily_notes (principal_id, day, note, left_out, created_at) VALUES (?, ?, ?, ?, ?)
		 ON CONFLICT (principal_id, day) DO NOTHING`,
		principalID, note.Day, note.Note, note.LeftOut, formatTime(note.CreatedAt))
}

func (s *Store) ListDailyNotes(ctx context.Context, principalID, from, until string) ([]memory.DailyNote, error) {
	if s == nil || s.db == nil {
		return nil, fmt.Errorf("list daily notes: SQLite store is not open")
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT day, note, left_out, created_at FROM memory_daily_notes
		 WHERE principal_id = ? AND day >= ? AND day <= ? ORDER BY day DESC`, principalID, from, until)
	if err != nil {
		return nil, fmt.Errorf("list daily notes: %w", err)
	}
	defer rows.Close()
	var notes []memory.DailyNote
	for rows.Next() {
		var note memory.DailyNote
		var createdAt string
		if err := rows.Scan(&note.Day, &note.Note, &note.LeftOut, &createdAt); err != nil {
			return nil, fmt.Errorf("scan daily note: %w", err)
		}
		if note.CreatedAt, err = time.Parse(time.RFC3339Nano, createdAt); err != nil {
			return nil, fmt.Errorf("parse daily note time: %w", err)
		}
		notes = append(notes, note)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list daily notes: %w", err)
	}
	return notes, nil
}

func (s *Store) DailyNoteDays(ctx context.Context, principalID, from, until string) (map[string]bool, error) {
	if s == nil || s.db == nil {
		return nil, fmt.Errorf("list daily note days: SQLite store is not open")
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT day FROM memory_daily_notes WHERE principal_id = ? AND day >= ? AND day <= ?`, principalID, from, until)
	if err != nil {
		return nil, fmt.Errorf("list daily note days: %w", err)
	}
	defer rows.Close()
	days := map[string]bool{}
	for rows.Next() {
		var day string
		if err := rows.Scan(&day); err != nil {
			return nil, fmt.Errorf("scan daily note day: %w", err)
		}
		days[day] = true
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list daily note days: %w", err)
	}
	return days, nil
}

func (s *Store) HasDailyNotes(ctx context.Context, principalID string) (bool, error) {
	if s == nil || s.db == nil {
		return false, fmt.Errorf("check daily notes: SQLite store is not open")
	}
	var found bool
	if err := s.db.QueryRowContext(ctx,
		`SELECT EXISTS (SELECT 1 FROM memory_daily_notes WHERE principal_id = ? AND note <> '')`, principalID).Scan(&found); err != nil {
		return false, fmt.Errorf("check daily notes: %w", err)
	}
	return found, nil
}

func (s *Store) DailyNotesFloor(ctx context.Context, principalID string) (time.Time, error) {
	if s == nil || s.db == nil {
		return time.Time{}, fmt.Errorf("load daily notes floor: SQLite store is not open")
	}
	var since string
	err := s.db.QueryRowContext(ctx, `SELECT since FROM memory_daily_floor WHERE principal_id = ?`, principalID).Scan(&since)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, fmt.Errorf("load daily notes floor: %w", err)
	}
	at, err := time.Parse(time.RFC3339Nano, since)
	if err != nil {
		return time.Time{}, fmt.Errorf("parse daily notes floor: %w", err)
	}
	return at, nil
}

func (s *Store) PruneDailyNotes(ctx context.Context, before string) (int, error) {
	if s == nil || s.db == nil {
		return 0, fmt.Errorf("prune daily notes: SQLite store is not open")
	}
	return s.execCount(ctx, "prune daily notes", `DELETE FROM memory_daily_notes WHERE day < ?`, before)
}
