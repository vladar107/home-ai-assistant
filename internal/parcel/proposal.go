package parcel

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/vladar107/home-ai-assistant/internal/approval"
	"github.com/vladar107/home-ai-assistant/internal/locale"
)

var ErrNotProposed = errors.New("the number is not proposed")

var ErrNoIntegration = errors.New("no Home Assistant integration tracks numbers of the carrier")

var (
	ErrFollowedByMail  = errors.New("no Home Assistant integration of the user can follow this number")
	ErrPostcodeMissing = errors.New("the user has not set a postcode")
	ErrInvalidNumber   = errors.New("not a tracking number")
)

var (
	errNotNumber    = errors.New("the number is not a tracking number")
	errAlreadyAdded = errors.New("the number is already tracked in Home Assistant")
	errTombstoned   = errors.New("the user stopped tracking the number")
	errPending      = errors.New("a proposal for the number is waiting")
	errDeclined     = errors.New("the user declined the number")
	errUnanswered   = errors.New("the number went unanswered on every card it was offered on")
)

const MaximumOffers = 3

var numberTrackingCarriers = []string{"dhl", "gls"}

func TracksNumbers(carrier string) bool { return slices.Contains(numberTrackingCarriers, carrier) }

type ApprovalLoader interface {
	LoadApproval(ctx context.Context, id string) (approval.Record, bool, error)
}

var trackSummary = locale.T("Track parcel %s with %s in Home Assistant.", "Отслеживать посылку %s (%s) в Home Assistant.")

type Proposals struct {
	Repository Repository
	// Without Approvals, a proposal that was offered counts as waiting.
	Approvals ApprovalLoader
	Carriers  Carriers
	// Always false without Home Assistant; nil leaves the check out.
	HasEntry func(ctx context.Context, principalID, domain string) bool
	Now      func() time.Time
}

// A parcel only mail follows does not count as tracked: it is exactly what a proposal is for.
func (p Proposals) Proposal(ctx context.Context, principalID, number, carrier string) (approval.Proposal, error) {
	return p.proposal(ctx, principalID, number, carrier, false)
}

// Neither an earlier decline nor unanswered offers stand in the way of the user's own request, but
// a number they stopped following is still refused.
func (p Proposals) Requested(ctx context.Context, principalID, number, carrier string) (approval.Proposal, error) {
	proposal, err := p.proposal(ctx, principalID, number, carrier, true)
	if err != nil {
		return proposal, err
	}
	normalised, _ := NormalizeNumber(number)
	if proposed, found, err := p.Repository.LoadProposal(ctx, principalID, normalised); err != nil {
		return approval.Proposal{}, err
	} else if found && proposed.Outcome == OutcomeDeclined {
		if err := p.Repository.SetProposalOutcome(ctx, principalID, normalised, OutcomeProposed, p.now()); err != nil {
			return approval.Proposal{}, err
		}
	}
	return proposal, nil
}

func (p Proposals) proposal(ctx context.Context, principalID, number, carrier string, requested bool) (approval.Proposal, error) {
	normalised, ok := NormalizeNumber(number)
	if !ok {
		return approval.Proposal{}, errors.Join(ErrNotProposed, errNotNumber)
	}
	number = normalised
	if carrier == "" {
		if found := p.Carriers.Detect(number); len(found) == 1 {
			carrier = found[0].ID
		}
	}
	if !TracksNumbers(carrier) || p.HasEntry != nil && !p.HasEntry(ctx, principalID, carrier) {
		return approval.Proposal{}, errors.Join(ErrNotProposed, ErrNoIntegration)
	}
	if _, added, err := p.Repository.LoadAddedNumber(ctx, principalID, carrier, number); err != nil {
		return approval.Proposal{}, err
	} else if added {
		return approval.Proposal{}, errors.Join(ErrNotProposed, errAlreadyAdded)
	}
	parcels, err := p.Repository.ListParcels(ctx, principalID)
	if err != nil {
		return approval.Proposal{}, err
	}
	if slices.ContainsFunc(parcels, func(held Parcel) bool { return held.Number == number && held.Source == SourceHomeAssistant }) {
		return approval.Proposal{}, errors.Join(ErrNotProposed, errAlreadyAdded)
	}
	if tombstoned, err := p.Repository.TombstoneSeenAny(ctx, principalID, Parcel{Carrier: carrier, Number: number}.Keys(), p.now()); err != nil {
		return approval.Proposal{}, err
	} else if tombstoned {
		return approval.Proposal{}, errors.Join(ErrNotProposed, errTombstoned)
	}
	if err := p.checkProposed(ctx, principalID, number, requested); err != nil {
		return approval.Proposal{}, err
	}
	arguments, err := json.Marshal(TrackArguments{Number: number, Carrier: carrier})
	if err != nil {
		return approval.Proposal{}, err
	}
	name := carrier
	if found, ok := p.Carriers.ByID(carrier); ok {
		name = found.Name
	}
	return approval.Proposal{Tool: ToolTrack, Arguments: arguments, Summary: trackSummary.Format(ctx, number, name)}, nil
}

func (p Proposals) checkProposed(ctx context.Context, principalID, number string, requested bool) error {
	proposed, found, err := p.Repository.LoadProposal(ctx, principalID, number)
	if err != nil || !found {
		return err
	}
	switch {
	case proposed.Outcome == OutcomeAdded:
		return errors.Join(ErrNotProposed, errAlreadyAdded)
	case proposed.Outcome == OutcomeDeclined && !requested:
		return errors.Join(ErrNotProposed, errDeclined)
	case proposed.Offers >= MaximumOffers && proposed.ApprovalID != "" && !requested:
		return errors.Join(ErrNotProposed, errUnanswered)
	case proposed.ApprovalID == "":
		return nil
	}
	if p.Approvals == nil {
		return errors.Join(ErrNotProposed, errPending)
	}
	record, found, err := p.Approvals.LoadApproval(ctx, proposed.ApprovalID)
	if err != nil {
		return err
	}
	if found && record.PrincipalID == principalID && record.Status == approval.StatusPending && p.now().Before(record.ExpiresAt) {
		return errors.Join(ErrNotProposed, errPending)
	}
	return nil
}

// Recorded so the number is not offered again while that card waits.
func (p Proposals) Offered(ctx context.Context, principalID, number, carrier, approvalID string) error {
	normalised, ok := NormalizeNumber(number)
	if !ok {
		return errors.Join(ErrNotProposed, errNotNumber)
	}
	now := p.now()
	return p.Repository.RecordProposal(ctx, ProposedNumber{
		PrincipalID: principalID, Number: normalised, Carrier: carrier, Outcome: OutcomeProposed, ApprovalID: approvalID, ProposedAt: now, UpdatedAt: now,
	})
}

func (p Proposals) now() time.Time {
	if p.Now != nil {
		return p.Now()
	}
	return time.Now()
}

func ValidCarrier(carrier string) bool { return carrierPattern.MatchString(carrier) }

type Followed int

const (
	FollowedNew Followed = iota + 1
	FollowedAlready
	FollowedTombstoned
)

// An approval confirmed later must not override a stop or a decline made since.
func (p Proposals) StillWanted(ctx context.Context, principalID, number, carrier string) error {
	if tombstoned, err := p.Repository.TombstoneSeenAny(ctx, principalID, Parcel{Carrier: carrier, Number: number}.Keys(), p.now()); err != nil {
		return err
	} else if tombstoned {
		return errors.Join(ErrNotProposed, errTombstoned)
	}
	if proposed, found, err := p.Repository.LoadProposal(ctx, principalID, number); err != nil {
		return err
	} else if found && proposed.Outcome == OutcomeDeclined {
		return errors.Join(ErrNotProposed, errDeclined)
	}
	return nil
}

func (p Proposals) FollowByMail(ctx context.Context, principalID, number, carrier, title, sender string) error {
	_, err := p.FollowMail(ctx, principalID, number, carrier, title, sender)
	return err
}

// Touches nothing in Home Assistant, so it needs no approval.
func (p Proposals) FollowMail(ctx context.Context, principalID, number, carrier, title, sender string) (Followed, error) {
	followed, ok := p.mailParcel(principalID, number, carrier, title, sender)
	if !ok {
		return 0, errNotNumber
	}
	if held, err := p.held(ctx, followed); err != nil || held != 0 {
		return held, err
	}
	if _, _, err := p.Repository.UpsertParcel(ctx, followed); err != nil {
		return 0, err
	}
	return FollowedNew, nil
}

func (p Proposals) Following(ctx context.Context, principalID, number, carrier string) (bool, error) {
	followed, ok := p.mailParcel(principalID, number, carrier, "", "")
	if !ok {
		return false, errNotNumber
	}
	held, err := p.held(ctx, followed)
	return held != 0, err
}

func (p Proposals) mailParcel(principalID, number, carrier, title, sender string) (Parcel, bool) {
	number, ok := NormalizeNumber(number)
	if !ok {
		return Parcel{}, false
	}
	word := strings.ToLower(strings.TrimSpace(carrier))
	switch found := p.Carriers.Detect(number); {
	case len(found) == 1:
		carrier = found[0].ID
	case ValidCarrier(word):
		carrier = word
	default:
		carrier = "other"
	}
	carrier = p.Carriers.Settle(carrier, number)
	now := p.now()
	followed := Parcel{
		PrincipalID: principalID, Carrier: carrier, Number: number, Source: SourceMail, Status: StatusUnknown,
		Title: PlainText(title, maximumTitleRunes), Sender: PlainText(sender, maximumSenderRunes), CreatedAt: now, UpdatedAt: now,
	}
	if known, ok := p.Carriers.ByID(carrier); ok {
		followed.Link = known.Link(number)
	}
	return followed, true
}

func (p Proposals) held(ctx context.Context, followed Parcel) (Followed, error) {
	parcels, err := p.Repository.ListParcels(ctx, followed.PrincipalID)
	if err != nil {
		return 0, err
	}
	if at := slices.IndexFunc(parcels, func(held Parcel) bool { return held.Number == followed.Number }); at >= 0 {
		if parcels[at].Stopped() {
			return FollowedTombstoned, nil
		}
		return FollowedAlready, nil
	}
	if tombstoned, err := p.Repository.TombstoneSeenAny(ctx, followed.PrincipalID, followed.Keys(), followed.CreatedAt); err != nil {
		return 0, err
	} else if tombstoned {
		return FollowedTombstoned, nil
	}
	return 0, nil
}
