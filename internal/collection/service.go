package collection

import (
	"context"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/vladar107/home-ai-assistant/internal/approval"
)

type Repository interface {
	CreateCollection(ctx context.Context, collection Collection, limit int) (bool, error)
	ListCollections(ctx context.Context, principalID string) ([]Collection, error)
	LoadCollection(ctx context.Context, principalID, collectionID string) (Collection, bool, error)
	// Applies only while the collection was last changed at expectedUpdatedAt. With refuseUsed it
	// returns ErrFieldInUse instead of dropping a value a record holds.
	UpdateCollectionFields(ctx context.Context, collection Collection, expectedUpdatedAt time.Time, removedKeys []string, refuseUsed bool) (bool, error)
	DeleteCollection(ctx context.Context, principalID, collectionID string) (bool, error)
	DeleteEmptyUnchangedCollection(ctx context.Context, principalID, collectionID string, updatedAt time.Time) (bool, error)

	ListRecords(ctx context.Context, principalID, collectionID string) ([]Record, error)
	LoadRecord(ctx context.Context, principalID, recordID string) (Record, bool, error)
	// Stores all of the records or none, skipping those that already exist.
	CreateRecords(ctx context.Context, records []Record, limit int) (int, error)
	UpdateRecord(ctx context.Context, record Record, expectedUpdatedAt time.Time) (bool, error)
	DeleteRecord(ctx context.Context, principalID, recordID string) (bool, error)
	// All or none: false means a record was changed since, while records already gone are skipped.
	DeleteUnchangedRecords(ctx context.Context, principalID string, records map[string]time.Time) (int, bool, error)
}

type Proposer interface {
	Propose(context.Context, string, approval.Proposal) (approval.Record, error)
	Act(context.Context, string, approval.Proposal) (string, error)
}

type Config struct {
	Location *time.Location
	Now      func() time.Time
}

type Service struct {
	repository Repository
	proposer   Proposer
	location   *time.Location
	now        func() time.Time
	logger     *slog.Logger
}

// A nil proposer leaves out the tools that change collections; /collections still deletes them.
func NewService(cfg Config, repository Repository, proposer Proposer, logger *slog.Logger) (*Service, error) {
	if repository == nil {
		return nil, fmt.Errorf("collection repository is required")
	}
	if logger == nil {
		return nil, fmt.Errorf("collection logger is required")
	}
	if cfg.Location == nil {
		return nil, fmt.Errorf("collection location is required")
	}
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	return &Service{repository: repository, proposer: proposer, location: cfg.Location, now: now, logger: logger}, nil
}

// Truncated as the store keeps it, so a time read back compares equal to the one written.
func (s *Service) stamp() time.Time { return s.now().UTC().Truncate(time.Millisecond) }

func (s *Service) Collections(ctx context.Context, principalID string) ([]Collection, error) {
	return s.repository.ListCollections(ctx, principalID)
}

func (s *Service) Collection(ctx context.Context, principalID, collectionID string) (Collection, []Record, bool, error) {
	collection, found, err := s.repository.LoadCollection(ctx, principalID, collectionID)
	if err != nil || !found {
		return Collection{}, nil, false, err
	}
	records, err := s.repository.ListRecords(ctx, principalID, collectionID)
	if err != nil {
		return Collection{}, nil, false, err
	}
	collection.Records = len(records)
	return collection, records, true, nil
}

func (s *Service) RemoveRecord(ctx context.Context, principalID, recordID string) (string, bool, error) {
	record, found, err := s.repository.LoadRecord(ctx, principalID, recordID)
	if err != nil || !found {
		return "", false, err
	}
	deleted, err := s.repository.DeleteRecord(ctx, principalID, recordID)
	if err == nil && deleted {
		s.logger.InfoContext(ctx, "collection.record.deleted", "principal_id", principalID, "collection_id", record.CollectionID, "record_id", recordID)
	}
	return record.CollectionID, deleted, err
}

func (s *Service) DeleteCollection(ctx context.Context, principalID, collectionID string) (bool, error) {
	deleted, err := s.repository.DeleteCollection(ctx, principalID, collectionID)
	if err == nil && deleted {
		s.logger.InfoContext(ctx, "collection.deleted", "principal_id", principalID, "collection_id", collectionID)
	}
	return deleted, err
}

func (s *Service) RecordLine(collection Collection, record Record) string {
	return describeValues(collection, record.Values, s.location)
}

func (s *Service) TurnLine(ctx context.Context, principalID string) (string, error) {
	collections, err := s.repository.ListCollections(ctx, principalID)
	if err != nil || len(collections) == 0 {
		return "", err
	}
	parts := make([]string, 0, len(collections))
	for _, collection := range collections {
		parts = append(parts, strconv.Quote(collection.Name)+" ("+countText(collection.Records)+")")
	}
	return "The user's collections, read with collection_query: " + strings.Join(parts, ", ") + ".", nil
}

func countText(records int) string {
	if records == 1 {
		return "1 record"
	}
	return strconv.Itoa(records) + " records"
}

func byName(collections []Collection, name string) (Collection, bool) {
	wanted := cleanLine(name)
	for _, collection := range collections {
		if strings.EqualFold(collection.Name, wanted) {
			return collection, true
		}
	}
	return Collection{}, false
}

func listNames(collections []Collection) string {
	names := make([]string, 0, len(collections))
	for _, collection := range collections {
		names = append(names, strconv.Quote(collection.Name))
	}
	return strings.Join(names, ", ")
}
