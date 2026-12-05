package sqlite

import (
	"context"
	"errors"
	"fmt"

	"github.com/vladar107/home-ai-assistant/internal/personal"
)

var _ personal.Reader = (*Store)(nil)

// SetPersonalDetail validates text as the principal's detail of the kind and saves it, replacing
// the one saved before. Invalid text returns the personal package's validation error.
func (s *Store) SetPersonalDetail(ctx context.Context, principalID string, kind personal.Kind, text string) error {
	if s == nil || s.db == nil {
		return fmt.Errorf("set personal detail: SQLite store is not open")
	}
	value, err := personal.Normalize(kind, text)
	if err != nil {
		return fmt.Errorf("set personal %s: %w", kind, err)
	}
	if _, err := s.db.ExecContext(ctx,
		`INSERT INTO personal_details (principal_id, kind, value, updated_at) VALUES (?, ?, ?, ?)
		 ON CONFLICT (principal_id, kind) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`,
		principalID, string(kind), value, formatTime(s.clock())); err != nil {
		return fmt.Errorf("set personal %s: %w", kind, err)
	}
	return nil
}

// PersonalDetails returns the principal's saved details, with the address parsed again from the
// text as typed.
func (s *Store) PersonalDetails(ctx context.Context, principalID string) (personal.Details, error) {
	if s == nil || s.db == nil {
		return personal.Details{}, fmt.Errorf("read personal details: SQLite store is not open")
	}
	rows, err := s.db.QueryContext(ctx, `SELECT kind, value FROM personal_details WHERE principal_id = ?`, principalID)
	if err != nil {
		return personal.Details{}, fmt.Errorf("read personal details: %w", err)
	}
	var details personal.Details
	for rows.Next() {
		var kind, value string
		if err := rows.Scan(&kind, &value); err != nil {
			_ = rows.Close()
			return personal.Details{}, fmt.Errorf("scan personal detail: %w", err)
		}
		switch personal.Kind(kind) {
		case personal.Email:
			details.Email = value
		case personal.Phone:
			details.Phone = value
		case personal.Address:
			if details.Address, err = personal.ParseAddress(value); err != nil {
				_ = rows.Close()
				return personal.Details{}, fmt.Errorf("parse saved personal address: %w", err)
			}
		}
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return personal.Details{}, fmt.Errorf("iterate personal details: %w", err)
	}
	return details, nil
}

// ClearPersonalDetail removes the principal's detail of the kind; clearing one not saved does
// nothing.
func (s *Store) ClearPersonalDetail(ctx context.Context, principalID string, kind personal.Kind) error {
	if s == nil || s.db == nil {
		return fmt.Errorf("clear personal detail: SQLite store is not open")
	}
	if _, err := s.db.ExecContext(ctx,
		`DELETE FROM personal_details WHERE principal_id = ? AND kind = ?`, principalID, string(kind)); err != nil {
		return fmt.Errorf("clear personal %s: %w", kind, err)
	}
	return nil
}

func deletePersonalDetails(ctx context.Context, db execer, principalID string) error {
	if _, err := db.ExecContext(ctx, `DELETE FROM personal_details WHERE principal_id = ?`, principalID); err != nil {
		return fmt.Errorf("delete personal details: %w", err)
	}
	return nil
}
