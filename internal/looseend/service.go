package looseend

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"
)

type Config struct {
	Location *time.Location
	// Zero is midnight.
	RunTime time.Duration
	Now     func() time.Time
}

type Service struct {
	repository Repository
	location   *time.Location
	runTime    time.Duration
	now        func() time.Time
	logger     *slog.Logger
}

func NewService(cfg Config, repository Repository, logger *slog.Logger) (*Service, error) {
	if repository == nil {
		return nil, fmt.Errorf("loose end repository is required")
	}
	if logger == nil {
		return nil, fmt.Errorf("loose end logger is required")
	}
	location := cfg.Location
	if location == nil {
		location = time.UTC
	}
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	return &Service{repository: repository, location: location, runTime: cfg.RunTime, now: now, logger: logger}, nil
}

func (s *Service) Location() *time.Location { return s.location }

// Truncated as the store keeps it, so a time read back compares equal to the one written.
func (s *Service) stamp() time.Time { return s.now().UTC().Truncate(time.Millisecond) }

// ID is the existing item when that kept a duplicate, merged, or tombstoned draft out.
type Tracked struct {
	Outcome Outcome
	Item    Item
	ID      string
	Reason  string
}

func (s *Service) Track(ctx context.Context, principalID string, draft Draft) (Tracked, error) {
	insert, reason, err := s.prepare(principalID, draft, s.stamp())
	if err != nil || reason != "" {
		return Tracked{Outcome: OutcomeInvalid, Reason: reason}, err
	}
	return s.store(ctx, insert)
}

func (s *Service) prepare(principalID string, draft Draft, now time.Time) (Insert, string, error) {
	if draft.Source == SourceChat {
		draft.Account, draft.SourceRef, draft.ThreadRef = "", "", ""
	}
	item, reason := validate(draft, now, s.location, s.runTime)
	if reason != "" {
		return Insert{}, reason, nil
	}
	id, err := newID()
	if err != nil {
		return Insert{}, "", err
	}
	item.ID, item.PrincipalID, item.CreatedAt, item.UpdatedAt = id, principalID, now, now
	if item.Source == SourceChat {
		item.SourceRef = id
	}
	start, end := dayBounds(item.DueAt, s.location)
	return Insert{Item: item, DayStart: start, DayEnd: end, MaximumOpen: MaximumOpen}, "", nil
}

func (s *Service) store(ctx context.Context, insert Insert) (Tracked, error) {
	outcome, existing, err := s.repository.CreateLooseEnd(ctx, insert)
	if err != nil {
		return Tracked{}, err
	}
	if outcome != OutcomeCreated {
		return Tracked{Outcome: outcome, ID: existing}, nil
	}
	return Tracked{Outcome: outcome, Item: insert.Item, ID: insert.Item.ID}, nil
}

type Batch struct {
	Tracked []Tracked
	Created int
	Capped  int
}

// An invalid draft, or one already tracked, merged, or tombstoned, takes no place under a cap.
func (s *Service) TrackBatch(ctx context.Context, principalID string, drafts []Draft) (Batch, error) {
	now := s.stamp()
	batch := Batch{Tracked: make([]Tracked, 0, len(drafts))}
	senders := map[string]int{}
	for _, draft := range drafts {
		tracked, err := s.trackCapped(ctx, principalID, draft, now, batch.Created, senders)
		if err != nil {
			return batch, err
		}
		switch tracked.Outcome {
		case OutcomeCreated:
			batch.Created++
			senders[senderKey(draft)]++
		case OutcomeScanCapped, OutcomeSenderCapped, OutcomeOpenCapped:
			batch.Capped++
		}
		batch.Tracked = append(batch.Tracked, tracked)
	}
	if batch.Capped > 0 {
		s.logger.InfoContext(ctx, "looseend.capped", "principal_id", principalID, "capped", batch.Capped, "created", batch.Created)
	}
	return batch, nil
}

func (s *Service) trackCapped(ctx context.Context, principalID string, draft Draft, now time.Time, created int, senders map[string]int) (Tracked, error) {
	insert, reason, err := s.prepare(principalID, draft, now)
	if err != nil || reason != "" {
		return Tracked{Outcome: OutcomeInvalid, Reason: reason}, err
	}
	var capped Outcome
	switch domain := senderKey(draft); {
	case created >= MaximumNewPerScan:
		capped = OutcomeScanCapped
	case domain != "" && senders[domain] >= MaximumNewPerSender:
		capped = OutcomeSenderCapped
	default:
		return s.store(ctx, insert)
	}
	outcome, existing, err := s.repository.FindLooseEnd(ctx, insert)
	if err != nil {
		return Tracked{}, err
	}
	if outcome != "" {
		return Tracked{Outcome: outcome, ID: existing}, nil
	}
	return Tracked{Outcome: capped}, nil
}

func senderKey(draft Draft) string { return strings.ToLower(strings.TrimSpace(draft.Domain)) }

func (s *Service) List(ctx context.Context, principalID string, kind Kind) ([]Item, error) {
	return s.repository.ListLooseEnds(ctx, principalID, StatusOpen, kind)
}

func (s *Service) Refs(ctx context.Context, principalID string, source Source) ([]Ref, error) {
	return s.repository.LooseEndRefs(ctx, principalID, source)
}

func (s *Service) Get(ctx context.Context, principalID, id string) (Item, bool, error) {
	return s.repository.LoadLooseEnd(ctx, principalID, id)
}

func (s *Service) Close(ctx context.Context, principalID, id string, status Status) (item Item, changed bool, err error) {
	if !status.Tombstone() {
		return Item{}, false, fmt.Errorf("close loose end: %s is not a closing status", status)
	}
	changed, err = s.repository.ChangeLooseEndStatus(ctx, StatusChange{PrincipalID: principalID, ID: id, From: []Status{StatusOpen}, To: status, At: s.stamp()})
	if err != nil {
		return Item{}, false, err
	}
	item, _, err = s.repository.LoadLooseEnd(ctx, principalID, id)
	return item, changed, err
}

// An item past its due date is expired again by the next run.
func (s *Service) Reopen(ctx context.Context, principalID, id string, expected time.Time) (bool, error) {
	return s.repository.ChangeLooseEndStatus(ctx, StatusChange{
		PrincipalID: principalID, ID: id, From: []Status{StatusDone, StatusDropped, StatusClosed}, To: StatusOpen, Expected: expected, At: s.stamp(),
	})
}

func (s *Service) Delete(ctx context.Context, principalID, id string, expected time.Time) (bool, error) {
	return s.repository.DeleteLooseEnd(ctx, principalID, id, expected)
}

func (s *Service) CanSnooze(item Item) bool {
	tomorrow := civil(s.now(), s.location).AddDate(0, 0, 1)
	return item.Status == StatusOpen && runOn(tomorrow, s.location, s.runTime).Before(item.DueAt)
}

func (s *Service) Snooze(ctx context.Context, principalID, id string) (item Item, snoozed bool, err error) {
	item, found, err := s.repository.LoadLooseEnd(ctx, principalID, id)
	if err != nil || !found || !s.CanSnooze(item) {
		return item, false, err
	}
	now := s.stamp()
	tomorrow := civil(now, s.location).AddDate(0, 0, 1).Format(DateLayout)
	if snoozed, err = s.repository.SnoozeLooseEnd(ctx, principalID, id, tomorrow, now); err != nil || !snoozed {
		return item, false, err
	}
	item.NudgeOn, item.UpdatedAt = tomorrow, now
	return item, true, nil
}

func (s *Service) Expire(ctx context.Context, principalID string, now time.Time) (int, error) {
	return s.repository.ExpireLooseEnds(ctx, principalID, now.UTC())
}

func (s *Service) Due(ctx context.Context, principalID string, now time.Time) ([]Item, error) {
	return s.repository.DueLooseEnds(ctx, principalID, LocalDate(now, s.location), now.UTC())
}

func (s *Service) MarkNudged(ctx context.Context, principalID string, ids []string, now time.Time) error {
	today := LocalDate(now, s.location)
	for _, id := range ids {
		item, found, err := s.repository.LoadLooseEnd(ctx, principalID, id)
		if err != nil {
			return err
		}
		if !found || item.Status != StatusOpen {
			continue
		}
		if _, err := s.repository.RecordLooseEndNudge(ctx, principalID, id, item.NudgeOn, today, nextNudge(item, today, s.location)); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) Prune(ctx context.Context, now time.Time) (int, error) {
	return s.repository.PruneLooseEnds(ctx, now.UTC().Add(-Retention))
}

func (s *Service) ScanState(ctx context.Context, principalID string) (ScanState, bool, error) {
	return s.repository.LoadLooseEndScan(ctx, principalID)
}

func (s *Service) SaveScanState(ctx context.Context, principalID string, state ScanState) error {
	return s.repository.SaveLooseEndScan(ctx, principalID, state)
}

func (s *Service) StartScan(ctx context.Context, principalID string) (ScanState, error) {
	state, found, err := s.repository.LoadLooseEndScan(ctx, principalID)
	if err != nil || found {
		return state, err
	}
	now := s.stamp()
	state = ScanState{ReadUntil: now, BackfillUntil: now.Add(-BackfillWindow), BackfillBefore: now}
	if err := s.repository.CreateLooseEndScan(ctx, principalID, state); err != nil {
		return ScanState{}, err
	}
	state, _, err = s.repository.LoadLooseEndScan(ctx, principalID)
	return state, err
}

func (s *Service) ResetScan(ctx context.Context, principalID string) error {
	return s.repository.ResetLooseEndScan(ctx, principalID)
}
