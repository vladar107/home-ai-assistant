package approval

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/vladar107/home-ai-assistant/internal/notify"
	"github.com/vladar107/home-ai-assistant/internal/thread"
)

// Nobody asked for these proposals, so the intent check is skipped and confirming them continues no
// conversation. The records are returned even when delivery fails, because the sweep retries it.
func (s *Service) Offer(ctx context.Context, principalID string, chatID, threadID int64, heading string, lifetime time.Duration, proposals []Proposal) ([]Record, error) {
	return s.offer(ctx, principalID, chatID, threadID, heading, lifetime, proposals, false, false)
}

// The check and the offer hold the proposal lock together, so a chat turn proposing in the same tab
// is never replaced.
func (s *Service) OfferIfIdle(ctx context.Context, principalID string, chatID, threadID int64, heading string, lifetime time.Duration, proposals []Proposal) ([]Record, error) {
	return s.offer(ctx, principalID, chatID, threadID, heading, lifetime, proposals, true, false)
}

// The flag is stored with the records, so the sweep's resend is silent too.
func (s *Service) OfferSilentlyIfIdle(ctx context.Context, principalID string, chatID, threadID int64, heading string, lifetime time.Duration, proposals []Proposal) ([]Record, error) {
	return s.offer(ctx, principalID, chatID, threadID, heading, lifetime, proposals, true, true)
}

func (s *Service) offer(ctx context.Context, principalID string, chatID, threadID int64, heading string, lifetime time.Duration, proposals []Proposal, ifIdle, silent bool) ([]Record, error) {
	if principalID == "" || chatID == 0 || strings.TrimSpace(heading) == "" || lifetime <= 0 || len(proposals) == 0 {
		return nil, fmt.Errorf("approval offer is incomplete")
	}
	if len(proposals) > MaximumBundleItems {
		return nil, ErrBundleFull
	}
	ctx = thread.With(ctx, threadID)
	now := s.now()
	records := make([]Record, 0, len(proposals))
	for position, proposal := range proposals {
		if proposal.Tool == "" || strings.TrimSpace(proposal.Summary) == "" {
			return nil, fmt.Errorf("approval proposal is incomplete")
		}
		s.mu.Lock()
		_, executable := s.executorLocked(proposal.Tool)
		s.mu.Unlock()
		if !executable {
			return nil, fmt.Errorf("approval proposal names a tool without an executor")
		}
		summary := strings.TrimSpace(proposal.Summary)
		if !SummaryFits(summary) {
			return nil, ErrSummaryTooLong
		}
		canonical, err := canonicalJSON(proposal.Arguments)
		if err != nil {
			return nil, fmt.Errorf("canonicalize approval arguments: %w", err)
		}
		id, err := newID()
		if err != nil {
			return nil, err
		}
		bundleID := id
		if position > 0 {
			bundleID = records[0].ID
		}
		digest := sha256.Sum256(canonical)
		records = append(records, Record{
			ID: id, BundleID: bundleID, Position: position, PrincipalID: principalID, Tool: proposal.Tool,
			Arguments: canonical, Hash: hex.EncodeToString(digest[:]), Summary: summary, Title: strings.TrimSpace(proposal.Title), Status: StatusPending,
			ThreadID: thread.From(ctx), CreatedAt: now, ExpiresAt: now.Add(lifetime), Heading: heading, Silent: silent || notify.Quiet(ctx),
		})
	}

	// A turn proposing in the same tab never joins this bundle, since joinable refuses one with a
	// heading. The lock is held until the message is recorded, as in afterDelivery.
	proposing := s.proposalLock(principalID)
	proposing.Lock()
	if ifIdle {
		pending, err := s.repository.PendingApprovals(ctx, principalID, thread.From(ctx))
		if err != nil {
			proposing.Unlock()
			return nil, fmt.Errorf("load pending approvals: %w", err)
		}
		// A record past its expiry that the sweep has not reached yet waits for nobody.
		if slices.ContainsFunc(pending, func(record Record) bool { return now.Before(record.ExpiresAt) }) {
			proposing.Unlock()
			return nil, ErrBundleWaiting
		}
	}
	replaced, err := s.repository.CreateApprovals(ctx, records)
	if err != nil {
		proposing.Unlock()
		return nil, fmt.Errorf("store approval: %w", err)
	}
	for _, record := range records {
		s.logger.InfoContext(ctx, "approval.proposed", "principal_id", principalID, "approval_id", record.ID, "bundle_id", record.BundleID, "tool", record.Tool, "replaced", len(replaced) > 0)
		s.recordStatus(ctx, record, "proposed")
	}
	err = s.send(ctx, records, chatID)
	proposing.Unlock()
	s.report(ctx, replaced)
	return records, err
}

func offered(bundle []Record) bool {
	return len(bundle) > 0 && bundle[0].Heading != ""
}
