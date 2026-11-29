package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/vladar107/home-ai-assistant/internal/approval"
)

var _ approval.Repository = (*Store)(nil)

const approvalColumns = `id, bundle_id, position, principal_id, tool, arguments, arguments_hash, summary, status,
	COALESCE(reason, ''), COALESCE(outcome, ''), COALESCE(chat_id, 0), COALESCE(message_id, 0),
	created_at, expires_at, COALESCE(started_at, ''), COALESCE(finished_at, ''), mode, COALESCE(request_id, ''),
	COALESCE(undo, ''), COALESCE(undo_until, ''), thread_id, COALESCE(heading, ''), widget_kind, title, warned, user_outcome, silent`

func (s *Store) CreateApproval(ctx context.Context, record approval.Record) ([]approval.Record, error) {
	return s.CreateApprovals(ctx, []approval.Record{record})
}

func (s *Store) CreateApprovals(ctx context.Context, records []approval.Record) ([]approval.Record, error) {
	if s == nil || s.db == nil {
		return nil, fmt.Errorf("create approval: SQLite store is not open")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin approval creation: %w", err)
	}
	defer tx.Rollback()

	var replaced []approval.Record
	for _, record := range records {
		if err := createApproval(ctx, tx, record, &replaced); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit approval creation: %w", err)
	}
	return replaced, nil
}

// createApproval stores one pending record in the transaction. A record that starts its bundle
// first expires the tab's pending records, which it adds to replaced.
func createApproval(ctx context.Context, tx *sql.Tx, record approval.Record, replaced *[]approval.Record) error {
	if record.BundleID == record.ID {
		pending, err := queryApprovals(ctx, tx, `SELECT `+approvalColumns+` FROM approvals WHERE principal_id = ? AND thread_id = ? AND status = 'pending' AND mode = 'proposed' ORDER BY bundle_id, position`, record.PrincipalID, record.ThreadID)
		if err != nil {
			return err
		}
		for index := range pending {
			if _, err := tx.ExecContext(
				ctx,
				`UPDATE approvals SET status = 'expired', reason = ?, finished_at = ? WHERE id = ? AND status = 'pending'`,
				approval.ReasonReplaced,
				formatTime(record.CreatedAt),
				pending[index].ID,
			); err != nil {
				return fmt.Errorf("replace pending approval: %w", err)
			}
			pending[index].Status, pending[index].Reason, pending[index].FinishedAt = approval.StatusExpired, approval.ReasonReplaced, record.CreatedAt
		}
		*replaced = append(*replaced, pending...)
	}
	if _, err := tx.ExecContext(
		ctx,
		`INSERT INTO approvals (id, bundle_id, position, principal_id, tool, arguments, arguments_hash, summary, status, created_at, expires_at, thread_id, heading, title, silent, request_id)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, 'pending', ?, ?, ?, ?, ?, ?, NULLIF(?, ''))`,
		record.ID,
		record.BundleID,
		record.Position,
		record.PrincipalID,
		record.Tool,
		string(record.Arguments),
		record.Hash,
		record.Summary,
		formatTime(record.CreatedAt),
		formatTime(record.ExpiresAt),
		record.ThreadID,
		sql.NullString{String: record.Heading, Valid: record.Heading != ""},
		record.Title,
		record.Silent,
		record.RequestID,
	); err != nil {
		return fmt.Errorf("insert approval: %w", err)
	}
	return nil
}

func (s *Store) LoadApproval(ctx context.Context, id string) (approval.Record, bool, error) {
	if s == nil || s.db == nil {
		return approval.Record{}, false, fmt.Errorf("load approval: SQLite store is not open")
	}
	return scanApproval(s.db.QueryRowContext(ctx, `SELECT `+approvalColumns+` FROM approvals WHERE id = ?`, id))
}

// ResolvedApprovals returns the principal's proposals of the tools made at or after since that the
// user confirmed or rejected or that expired, oldest first.
func (s *Store) ResolvedApprovals(ctx context.Context, principalID string, tools []string, since time.Time) ([]approval.Record, error) {
	if s == nil || s.db == nil {
		return nil, fmt.Errorf("list resolved approvals: SQLite store is not open")
	}
	if len(tools) == 0 {
		return nil, nil
	}
	arguments := []any{principalID, formatTime(since)}
	for _, tool := range tools {
		arguments = append(arguments, tool)
	}
	return queryApprovals(ctx, s.db, `SELECT `+approvalColumns+` FROM approvals
		 WHERE principal_id = ? AND created_at >= ? AND mode = 'proposed' AND status NOT IN ('pending', 'confirmed')
		   AND tool IN (?`+strings.Repeat(", ?", len(tools)-1)+`)
		 ORDER BY created_at, rowid`, arguments...)
}

func (s *Store) LoadBundle(ctx context.Context, bundleID string) ([]approval.Record, error) {
	if s == nil || s.db == nil {
		return nil, fmt.Errorf("load approval bundle: SQLite store is not open")
	}
	return queryApprovals(ctx, s.db, `SELECT `+approvalColumns+` FROM approvals WHERE bundle_id = ? ORDER BY position`, bundleID)
}

func (s *Store) PendingApprovals(ctx context.Context, principalID string, threadID int64) ([]approval.Record, error) {
	if s == nil || s.db == nil {
		return nil, fmt.Errorf("load pending approvals: SQLite store is not open")
	}
	return queryApprovals(ctx, s.db, `SELECT `+approvalColumns+` FROM approvals WHERE principal_id = ? AND thread_id = ? AND status = 'pending' AND mode = 'proposed' ORDER BY bundle_id, position`, principalID, threadID)
}

func (s *Store) ConfirmBundle(ctx context.Context, bundleID, principalID string, now time.Time) (bool, error) {
	if s == nil || s.db == nil {
		return false, fmt.Errorf("confirm approval bundle: SQLite store is not open")
	}
	result, err := s.db.ExecContext(
		ctx,
		`UPDATE approvals SET status = 'confirmed'
		 WHERE bundle_id = ? AND principal_id = ? AND status = 'pending' AND expires_at > ?`,
		bundleID,
		principalID,
		formatTime(now),
	)
	if err != nil {
		return false, fmt.Errorf("confirm approval bundle: %w", err)
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("read confirmed approval count: %w", err)
	}
	return changed > 0, nil
}

// ConfirmChosen confirms the kept pending, unexpired records of the principal's bundle and rejects
// the other pending, unexpired ones as left out, all in one transaction. It changes nothing when no
// kept record qualifies.
func (s *Store) ConfirmChosen(ctx context.Context, bundleID, principalID string, kept []string, now time.Time) ([]string, []string, error) {
	if s == nil || s.db == nil {
		return nil, nil, fmt.Errorf("confirm chosen approvals: SQLite store is not open")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, nil, fmt.Errorf("begin approval choice: %w", err)
	}
	defer tx.Rollback()

	rows, err := tx.QueryContext(
		ctx,
		`SELECT id FROM approvals
		 WHERE bundle_id = ? AND principal_id = ? AND status = 'pending' AND expires_at > ?
		 ORDER BY position`,
		bundleID, principalID, formatTime(now),
	)
	if err != nil {
		return nil, nil, fmt.Errorf("list waiting approvals: %w", err)
	}
	var confirmed, leftOut []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, nil, fmt.Errorf("scan waiting approval: %w", err)
		}
		if slices.Contains(kept, id) {
			confirmed = append(confirmed, id)
		} else {
			leftOut = append(leftOut, id)
		}
	}
	if err := rows.Close(); err != nil {
		return nil, nil, fmt.Errorf("close waiting approvals: %w", err)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("read waiting approvals: %w", err)
	}
	if len(confirmed) == 0 {
		return nil, nil, nil
	}
	for _, id := range confirmed {
		if _, err := tx.ExecContext(ctx, `UPDATE approvals SET status = 'confirmed' WHERE id = ? AND status = 'pending'`, id); err != nil {
			return nil, nil, fmt.Errorf("confirm approval: %w", err)
		}
	}
	for _, id := range leftOut {
		if _, err := tx.ExecContext(
			ctx,
			`UPDATE approvals SET status = 'rejected', reason = ?, finished_at = ? WHERE id = ? AND status = 'pending'`,
			approval.ReasonLeftOut, formatTime(now), id,
		); err != nil {
			return nil, nil, fmt.Errorf("leave out approval: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, nil, fmt.Errorf("commit approval choice: %w", err)
	}
	return confirmed, leftOut, nil
}

func (s *Store) StartApproval(ctx context.Context, id string, now time.Time) error {
	if s == nil || s.db == nil {
		return fmt.Errorf("start approval: SQLite store is not open")
	}
	result, err := s.db.ExecContext(ctx, `UPDATE approvals SET started_at = ? WHERE id = ? AND status = 'confirmed'`, formatTime(now), id)
	if err != nil {
		return fmt.Errorf("start approval: %w", err)
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("read started approval count: %w", err)
	}
	if changed != 1 {
		return fmt.Errorf("start approval: record is not confirmed")
	}
	return nil
}

func (s *Store) FinishApproval(ctx context.Context, id, from, status, reason, outcome, userOutcome string) (bool, error) {
	if s == nil || s.db == nil {
		return false, fmt.Errorf("finish approval: SQLite store is not open")
	}
	result, err := s.db.ExecContext(
		ctx,
		`UPDATE approvals
		 SET status = ?, reason = NULLIF(?, ''), outcome = NULLIF(?, ''), user_outcome = ?, finished_at = ?
		 WHERE id = ? AND status = ?`,
		status,
		reason,
		outcome,
		userOutcome,
		formatTime(s.clock()),
		id,
		from,
	)
	if err != nil {
		return false, fmt.Errorf("finish approval: %w", err)
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("read finished approval count: %w", err)
	}
	return changed == 1, nil
}

func (s *Store) SetApprovalWarning(ctx context.Context, id, summary string) error {
	if s == nil || s.db == nil {
		return fmt.Errorf("update approval summary: SQLite store is not open")
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE approvals SET summary = ?, warned = 1 WHERE id = ? AND (status = 'pending' OR (mode = 'direct' AND status = 'done'))`, summary, id); err != nil {
		return fmt.Errorf("update approval summary: %w", err)
	}
	return nil
}

func (s *Store) SetApprovalMessage(ctx context.Context, ids []string, chatID, messageID int64, widget approval.WidgetKind) error {
	if s == nil || s.db == nil {
		return fmt.Errorf("record approval message: SQLite store is not open")
	}
	if len(ids) == 0 {
		return nil
	}
	arguments := []any{chatID, messageID, string(widget)}
	for _, id := range ids {
		arguments = append(arguments, id)
	}
	if _, err := s.db.ExecContext(
		ctx,
		`UPDATE approvals SET chat_id = ?, message_id = NULLIF(?, 0), widget_kind = ? WHERE id IN (?`+strings.Repeat(", ?", len(ids)-1)+`)`,
		arguments...,
	); err != nil {
		return fmt.Errorf("record approval message: %w", err)
	}
	return nil
}

func (s *Store) SetApprovalShownMessage(ctx context.Context, principalID, requestID string, ids []string, chatID, messageID int64, widget approval.WidgetKind) error {
	if s == nil || s.db == nil {
		return fmt.Errorf("record approval shown message: SQLite store is not open")
	}
	if len(ids) == 0 {
		return nil
	}
	// One transaction, so a message is never recorded on the records without its reply row or the
	// reverse, which would let a resend credit the same records to a second request.
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin approval shown message: %w", err)
	}
	defer tx.Rollback()
	arguments := []any{chatID, messageID, string(widget), principalID}
	for _, id := range ids {
		arguments = append(arguments, id)
	}
	result, err := tx.ExecContext(
		ctx,
		`UPDATE approvals SET chat_id = ?, message_id = NULLIF(?, 0), widget_kind = ? WHERE principal_id = ? AND id IN (?`+strings.Repeat(", ?", len(ids)-1)+`)`,
		arguments...,
	)
	if err != nil {
		return fmt.Errorf("record approval shown message: %w", err)
	}
	shown, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("read approval shown message count: %w", err)
	}
	if shown == 0 {
		return nil
	}
	var sessionID string
	err = tx.QueryRowContext(ctx, `SELECT session_id FROM conversation_requests WHERE id = ? AND principal_id = ?`, requestID, principalID).Scan(&sessionID)
	switch {
	case errors.Is(err, sql.ErrNoRows):
	case err != nil:
		return fmt.Errorf("query approval shown message request: %w", err)
	default:
		if err := recordConversationReply(ctx, tx, principalID, sessionID, requestID, messageID); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit approval shown message: %w", err)
	}
	return nil
}

// MoveOfferedApprovals moves the principal's pending proposals that were offered outside a chat
// turn, which have a heading and continue no conversation, from a tab that is gone to the tab that
// replaced it, and reports how many it moved. A card already sent went with the gone tab, so its
// message is forgotten and the sweep sends it again in the new tab; a card being sent has no
// message yet and records the one its send makes.
func (s *Store) MoveOfferedApprovals(ctx context.Context, principalID string, from, to int64) (int64, error) {
	if s == nil || s.db == nil {
		return 0, fmt.Errorf("move offered approvals: SQLite store is not open")
	}
	result, err := s.db.ExecContext(
		ctx,
		`UPDATE approvals SET thread_id = ?, message_id = NULL, widget_kind = ?
		WHERE principal_id = ? AND thread_id = ? AND status = 'pending' AND mode = 'proposed' AND COALESCE(heading, '') <> ''`,
		to, string(approval.NotWidget), principalID, from,
	)
	if err != nil {
		return 0, fmt.Errorf("move offered approvals: %w", err)
	}
	moved, err := result.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("move offered approvals: %w", err)
	}
	return moved, nil
}

func (s *Store) ExpireApprovals(ctx context.Context, now time.Time, all bool) ([]approval.Record, error) {
	if s == nil || s.db == nil {
		return nil, fmt.Errorf("expire approvals: SQLite store is not open")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin approval expiry: %w", err)
	}
	defer tx.Rollback()

	query := `SELECT ` + approvalColumns + ` FROM approvals WHERE status = 'pending' AND expires_at <= ?`
	arguments := []any{formatTime(now)}
	if all {
		query = `SELECT ` + approvalColumns + ` FROM approvals WHERE status IN ('pending', 'confirmed') OR (mode = 'direct' AND status = 'done' AND reason = ?)`
		arguments = []any{approval.ReasonUndoing}
	}
	expiring, err := queryApprovals(ctx, tx, query+` ORDER BY bundle_id, position`, arguments...)
	if err != nil {
		return nil, err
	}

	finished := formatTime(now)
	for index := range expiring {
		record := &expiring[index]
		if record.Status == approval.StatusDone {
			// The action itself still stands and keeps its finish time; only the interrupted Undo is
			// marked, and the record can be undone again until its deadline.
			record.Reason = approval.ReasonUndoInterrupted
			if _, err := tx.ExecContext(ctx, `UPDATE approvals SET reason = ? WHERE id = ?`, record.Reason, record.ID); err != nil {
				return nil, fmt.Errorf("release interrupted undo: %w", err)
			}
			continue
		}
		if record.Status == approval.StatusConfirmed && !record.StartedAt.IsZero() {
			record.Status, record.Reason = approval.StatusFailed, approval.ReasonInterrupted
		} else if all {
			record.Status, record.Reason = approval.StatusExpired, approval.ReasonRestart
		} else {
			record.Status, record.Reason = approval.StatusExpired, approval.ReasonTimeout
		}
		record.FinishedAt = now
		if _, err := tx.ExecContext(
			ctx,
			`UPDATE approvals SET status = ?, reason = ?, finished_at = ? WHERE id = ?`,
			record.Status,
			record.Reason,
			finished,
			record.ID,
		); err != nil {
			return nil, fmt.Errorf("expire approval: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit approval expiry: %w", err)
	}
	return expiring, nil
}

func (s *Store) UndeliveredApprovals(ctx context.Context) ([]approval.Record, error) {
	if s == nil || s.db == nil {
		return nil, fmt.Errorf("list undelivered approvals: SQLite store is not open")
	}
	return queryApprovals(
		ctx,
		s.db,
		`SELECT `+approvalColumns+` FROM approvals WHERE status = 'pending' AND mode = 'proposed' AND chat_id IS NOT NULL AND message_id IS NULL ORDER BY bundle_id, position`,
	)
}

func (s *Store) CreateDirectApproval(ctx context.Context, record approval.Record) error {
	if s == nil || s.db == nil {
		return fmt.Errorf("create direct approval: SQLite store is not open")
	}
	if _, err := s.db.ExecContext(
		ctx,
		`INSERT INTO approvals (id, bundle_id, position, principal_id, tool, arguments, arguments_hash, summary, status, created_at, expires_at, started_at, mode, request_id, thread_id)
		 VALUES (?, ?, 0, ?, ?, ?, ?, ?, 'confirmed', ?, ?, ?, 'direct', ?, ?)`,
		record.ID,
		record.ID,
		record.PrincipalID,
		record.Tool,
		string(record.Arguments),
		record.Hash,
		record.Summary,
		formatTime(record.CreatedAt),
		formatTime(record.ExpiresAt),
		formatTime(record.CreatedAt),
		record.RequestID,
		record.ThreadID,
	); err != nil {
		return fmt.Errorf("insert direct approval: %w", err)
	}
	return nil
}

func (s *Store) FinishDirectApproval(ctx context.Context, id, status, reason, outcome, userOutcome string, undo json.RawMessage, undoUntil time.Time) (bool, error) {
	if s == nil || s.db == nil {
		return false, fmt.Errorf("finish direct approval: SQLite store is not open")
	}
	var storedUndo, storedUntil any
	if len(undo) > 0 && status == approval.StatusDone {
		storedUndo, storedUntil = string(undo), formatTime(undoUntil)
	}
	result, err := s.db.ExecContext(
		ctx,
		`UPDATE approvals
		 SET status = ?, reason = NULLIF(?, ''), outcome = NULLIF(?, ''), user_outcome = ?, finished_at = ?, undo = ?, undo_until = ?
		 WHERE id = ? AND mode = 'direct' AND status = 'confirmed'`,
		status,
		reason,
		outcome,
		userOutcome,
		formatTime(s.clock()),
		storedUndo,
		storedUntil,
		id,
	)
	if err != nil {
		return false, fmt.Errorf("finish direct approval: %w", err)
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("read finished direct approval count: %w", err)
	}
	return changed == 1, nil
}

func (s *Store) DirectApprovals(ctx context.Context, principalID, requestID string) ([]approval.Record, error) {
	if s == nil || s.db == nil {
		return nil, fmt.Errorf("list direct approvals: SQLite store is not open")
	}
	return queryApprovals(ctx, s.db, `SELECT `+approvalColumns+` FROM approvals WHERE principal_id = ? AND request_id = ? AND mode = 'direct' ORDER BY created_at, rowid`, principalID, requestID)
}

func (s *Store) UnsentDirectApprovals(ctx context.Context, principalID string, threadID int64, now time.Time) ([]approval.Record, error) {
	if s == nil || s.db == nil {
		return nil, fmt.Errorf("list unsent direct approvals: SQLite store is not open")
	}
	return queryApprovals(
		ctx,
		s.db,
		`SELECT `+approvalColumns+` FROM approvals
		 WHERE principal_id = ? AND thread_id = ? AND mode = 'direct' AND status IN ('done', 'undone') AND message_id IS NULL AND expires_at > ?
		   AND substr(request_id, 1, ?) <> ?
		 ORDER BY created_at, rowid`,
		principalID,
		threadID,
		formatTime(now),
		len(approval.UnattendedRequest),
		approval.UnattendedRequest,
	)
}

func (s *Store) ShownDirectApprovals(ctx context.Context, principalID string, chatID, messageID int64) ([]approval.Record, error) {
	if s == nil || s.db == nil {
		return nil, fmt.Errorf("list shown direct approvals: SQLite store is not open")
	}
	return queryApprovals(
		ctx,
		s.db,
		`SELECT `+approvalColumns+` FROM approvals WHERE principal_id = ? AND chat_id = ? AND message_id = ? AND mode = 'direct' ORDER BY created_at, rowid`,
		principalID,
		chatID,
		messageID,
	)
}

func (s *Store) FindDirectApproval(ctx context.Context, principalID, tool, hash, requestID string) (approval.Record, bool, error) {
	if s == nil || s.db == nil {
		return approval.Record{}, false, fmt.Errorf("find direct approval: SQLite store is not open")
	}
	return scanApproval(s.db.QueryRowContext(
		ctx,
		`SELECT `+approvalColumns+` FROM approvals
		 WHERE principal_id = ? AND tool = ? AND arguments_hash = ? AND request_id = ? AND mode = 'direct'
		 ORDER BY created_at, rowid LIMIT 1`,
		principalID, tool, hash, requestID,
	))
}

func (s *Store) ClaimUndo(ctx context.Context, id, principalID string, now time.Time) (bool, error) {
	if s == nil || s.db == nil {
		return false, fmt.Errorf("claim approval undo: SQLite store is not open")
	}
	result, err := s.db.ExecContext(
		ctx,
		`UPDATE approvals SET reason = ?
		 WHERE id = ? AND principal_id = ? AND mode = 'direct' AND status = 'done' AND (reason IS NULL OR reason = ?)
		   AND undo IS NOT NULL AND undo_until > ?`,
		approval.ReasonUndoing,
		id,
		principalID,
		approval.ReasonUndoInterrupted,
		formatTime(now),
	)
	if err != nil {
		return false, fmt.Errorf("claim approval undo: %w", err)
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("read claimed approval undo count: %w", err)
	}
	return changed == 1, nil
}

func (s *Store) CompleteUndo(ctx context.Context, id, outcome, userOutcome string) error {
	if s == nil || s.db == nil {
		return fmt.Errorf("complete approval undo: SQLite store is not open")
	}
	result, err := s.db.ExecContext(
		ctx,
		`UPDATE approvals SET status = 'undone', reason = NULL, outcome = NULLIF(?, ''), user_outcome = ?
		 WHERE id = ? AND mode = 'direct' AND status = 'done' AND reason = ?`,
		outcome,
		userOutcome,
		id,
		approval.ReasonUndoing,
	)
	if err != nil {
		return fmt.Errorf("complete approval undo: %w", err)
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("read completed approval undo count: %w", err)
	}
	if changed != 1 {
		return fmt.Errorf("complete approval undo: record is not being undone")
	}
	return nil
}

func (s *Store) ReleaseUndo(ctx context.Context, id, reason, outcome, userOutcome string, spent bool) error {
	if s == nil || s.db == nil {
		return fmt.Errorf("release approval undo: SQLite store is not open")
	}
	if _, err := s.db.ExecContext(
		ctx,
		`UPDATE approvals
		 SET reason = NULLIF(?, ''), outcome = COALESCE(NULLIF(?, ''), outcome),
		     user_outcome = CASE WHEN ? != '' THEN ? ELSE user_outcome END,
		     undo = CASE WHEN ? THEN NULL ELSE undo END, undo_until = CASE WHEN ? THEN NULL ELSE undo_until END
		 WHERE id = ? AND mode = 'direct' AND status = 'done' AND reason = ?`,
		reason,
		outcome,
		outcome,
		userOutcome,
		spent,
		spent,
		id,
		approval.ReasonUndoing,
	); err != nil {
		return fmt.Errorf("release approval undo: %w", err)
	}
	return nil
}

type queryer interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func queryApprovals(ctx context.Context, db queryer, query string, arguments ...any) ([]approval.Record, error) {
	rows, err := db.QueryContext(ctx, query, arguments...)
	if err != nil {
		return nil, fmt.Errorf("list approvals: %w", err)
	}
	defer rows.Close()
	var records []approval.Record
	for rows.Next() {
		record, err := scanApprovalRow(rows)
		if err != nil {
			return nil, err
		}
		records = append(records, record)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate approvals: %w", err)
	}
	return records, nil
}

type rowScanner interface {
	Scan(...any) error
}

func scanApproval(row *sql.Row) (approval.Record, bool, error) {
	record, err := scanApprovalRow(row)
	if errors.Is(err, sql.ErrNoRows) {
		return approval.Record{}, false, nil
	}
	if err != nil {
		return approval.Record{}, false, err
	}
	return record, true, nil
}

func scanApprovalRow(row rowScanner) (approval.Record, error) {
	var record approval.Record
	var arguments, createdAt, expiresAt, startedAt, finishedAt, undo, undoUntil string
	err := row.Scan(
		&record.ID, &record.BundleID, &record.Position, &record.PrincipalID, &record.Tool, &arguments, &record.Hash, &record.Summary, &record.Status,
		&record.Reason, &record.Outcome, &record.ChatID, &record.MessageID, &createdAt, &expiresAt, &startedAt, &finishedAt,
		&record.Mode, &record.RequestID, &undo, &undoUntil, &record.ThreadID, &record.Heading, &record.Widget, &record.Title, &record.Warned, &record.UserOutcome, &record.Silent,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return approval.Record{}, err
		}
		return approval.Record{}, fmt.Errorf("scan approval: %w", err)
	}
	record.Arguments = json.RawMessage(arguments)
	if undo != "" {
		record.Undo = json.RawMessage(undo)
	}
	if undoUntil != "" {
		if record.UndoUntil, err = time.Parse(time.RFC3339Nano, undoUntil); err != nil {
			return approval.Record{}, fmt.Errorf("parse approval undo deadline: %w", err)
		}
	}
	if record.CreatedAt, err = time.Parse(time.RFC3339Nano, createdAt); err != nil {
		return approval.Record{}, fmt.Errorf("parse approval creation time: %w", err)
	}
	if record.ExpiresAt, err = time.Parse(time.RFC3339Nano, expiresAt); err != nil {
		return approval.Record{}, fmt.Errorf("parse approval expiry: %w", err)
	}
	if startedAt != "" {
		if record.StartedAt, err = time.Parse(time.RFC3339Nano, startedAt); err != nil {
			return approval.Record{}, fmt.Errorf("parse approval start time: %w", err)
		}
	}
	if finishedAt != "" {
		if record.FinishedAt, err = time.Parse(time.RFC3339Nano, finishedAt); err != nil {
			return approval.Record{}, fmt.Errorf("parse approval finish time: %w", err)
		}
	}
	return record, nil
}

// formatTime stores UTC RFC 3339 timestamps with a fixed width so string comparison orders them.
func formatTime(value time.Time) string {
	return value.UTC().Format("2006-01-02T15:04:05.000Z")
}
