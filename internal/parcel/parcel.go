package parcel

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/vladar107/home-ai-assistant/internal/clip"
	"github.com/vladar107/home-ai-assistant/internal/integration"
)

const Integration = "parcels"

var Switch = integration.Switch{Integration: Integration, Name: "Parcels"}

const ToolTrack = "parcel_track"

type TrackArguments struct {
	Number  string `json:"number"`
	Carrier string `json:"carrier,omitempty"`
}

type Source string

const (
	SourceHomeAssistant Source = "ha"
	SourceMail          Source = "mail"
)

type CardKind string

const (
	CardWidget CardKind = "widget"
	CardText   CardKind = "text"
)

const (
	Retention = 14 * 24 * time.Hour
	// Counted from when a source last listed the parcel.
	TombstoneLifetime = 30 * 24 * time.Hour
	// Counted from when a source last listed the parcel, for one not yet delivered.
	IdleLifetime = 30 * 24 * time.Hour
)

// Title, Sender, and PickupPoint come from outside text and are shown as plain text only.
type Parcel struct {
	ID          string
	PrincipalID string
	// A carrier's ID in the list, or another lower-case word for one the list lacks.
	Carrier     string
	Number      string
	OrderRef    string
	Title       string
	Sender      string
	Source      Source
	SourceKey   string
	Status      Status
	WindowFrom  time.Time
	WindowTo    time.Time
	DeliveredAt time.Time
	PickupPoint string
	Link        string
	CardMessage int64
	CardKind    CardKind
	CreatedAt   time.Time
	UpdatedAt   time.Time
	StoppedAt   time.Time
}

var (
	carrierPattern = regexp.MustCompile(`^[a-z0-9_-]{1,32}$`)
	linkPattern    = regexp.MustCompile(`(?i)\b(?:https?://|www\.)\S+`)
	// An address with a path, query, or port, which outside text never needs; a bare domain is
	// often the shop's name and stays.
	domainPattern = regexp.MustCompile(`(?i)\b[a-z0-9-]+(?:\.[a-z0-9-]+)*\.[a-z]{2,}(?::[0-9]+)?[/?#]\S*`)
	// Telegram would link a domain-shaped word, such as a shop named SHOP.NL.
	unlinkPattern = regexp.MustCompile(`[\p{L}\p{N}-]+(?:\.[\p{L}\p{N}-]+)*\.\p{L}{2,}`)

	knownCarriers = DefaultCarriers()
)

// A bare domain such as "SHOP.NL" keeps its dots: it is often the only name a source has for the
// shop, and senders, order keys, and tombstones match on the stored text.
func PlainText(text string, limit int) string {
	return oneLine(domainPattern.ReplaceAllString(linkPattern.ReplaceAllString(text, ""), ""), limit)
}

// A one-dot leader reads the same as a dot, and Telegram does not link it.
func Unlinked(text string) string {
	return unlinkPattern.ReplaceAllStringFunc(text, func(domain string) string {
		return strings.ReplaceAll(domain, ".", "\u2024")
	})
}

func oneLine(text string, limit int) string {
	text = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return ' '
		}
		return r
	}, text)
	return clip.Runes(strings.Join(strings.Fields(text), " "), limit)
}

// A tombstone is left under each key, so a source that knows the parcel by only one of them still
// finds it.
func (p Parcel) Keys() []string {
	var keys []string
	if p.Number != "" {
		for _, carrier := range knownCarriers.Twins(p.Carrier, p.Number) {
			keys = append(keys, carrier+"|"+p.Number)
		}
	}
	if p.SourceKey != "" {
		keys = append(keys, "source|"+string(p.Source)+"|"+p.SourceKey)
	}
	if p.OrderRef != "" && p.Sender != "" {
		keys = append(keys, "order|"+p.Sender+"|"+p.OrderRef)
	}
	return keys
}

func (p Parcel) Stopped() bool { return !p.StoppedAt.IsZero() }

func (p Parcel) Validate() error {
	switch {
	case !carrierPattern.MatchString(p.Carrier):
		return errors.New("the carrier is not a short lower-case word")
	case p.Source != SourceHomeAssistant && p.Source != SourceMail:
		return errors.New("the source is not known")
	case !p.Status.Valid():
		return errors.New("the status is not known")
	case p.CardKind != "" && p.CardKind != CardWidget && p.CardKind != CardText:
		return errors.New("the card kind is not known")
	case p.Number == "" && p.OrderRef == "" && p.SourceKey == "":
		return errors.New("the parcel has no number, order reference, or source key")
	case p.Number == "" && p.OrderRef != "" && p.SourceKey == "" && p.Sender == "":
		return errors.New("an order reference needs its sender")
	}
	if p.Number != "" {
		if normalised, ok := NormalizeNumber(p.Number); !ok || normalised != p.Number {
			return errors.New("the number is not normalised")
		}
	}
	for _, field := range []struct {
		name  string
		value string
		limit int
	}{
		{"order reference", p.OrderRef, 64}, {"title", p.Title, 200}, {"sender", p.Sender, 100},
		{"source key", p.SourceKey, 200}, {"pickup point", p.PickupPoint, 200}, {"link", p.Link, 500},
	} {
		if utf8.RuneCountInString(field.value) > field.limit {
			return fmt.Errorf("the %s is too long", field.name)
		}
	}
	if p.Link != "" {
		link, err := url.Parse(p.Link)
		if err != nil || link.Scheme != "https" || link.Hostname() == "" {
			return errors.New("the link is not an https address")
		}
	}
	return nil
}

type AddedNumber struct {
	PrincipalID string
	Carrier     string
	Number      string
	Domain      string
	EntryID     string
	AddedAt     time.Time
}

type Outcome string

const (
	// Offered and still undecided, expired, or replaced.
	OutcomeProposed Outcome = "proposed"
	OutcomeAdded    Outcome = "added"
	// Explicitly rejected by the user.
	OutcomeDeclined Outcome = "declined"
)

// ApprovalID tells a proposal still pending from one that expired or was replaced; it is empty once
// decided, and never restored.
type ProposedNumber struct {
	PrincipalID string
	Number      string
	Carrier     string
	Outcome     Outcome
	ApprovalID  string
	Offers      int
	ProposedAt  time.Time
	UpdatedAt   time.Time
}

// Keeps a source that still lists a deleted or stopped parcel from bringing it back.
type Tombstone struct {
	PrincipalID string
	Key         string
	CreatedAt   time.Time
	LastSeenAt  time.Time
}

type Settings struct {
	PrincipalID string
	Postcode    string
}

// Kept so a restart does not redo it. A zero BaselinedAt means the silent baseline has not
// finished.
type Tracking struct {
	PrincipalID string
	BaselinedAt time.Time
	// Of the assigned sources when the baseline finished.
	Fingerprint string
	CardsOff    bool
	// Set when the baseline finished before every assigned source had read well; the reads stay
	// silent until one finds them all read.
	SourcesOwed bool
}

// AfterEpoch is the epoch second of the newest message read; the IDs are those already read at or
// after that second.
type MailCursor struct {
	AfterEpoch int64
	Processed  []string
}

type Repository interface {
	// A parcel without a number is matched by order reference or source key even when the stored
	// one has gained a number since. A stopped parcel is returned unchanged; a status only moves
	// forward, except to or from a problem.
	UpsertParcel(ctx context.Context, parcel Parcel) (Parcel, bool, error)
	LoadParcel(ctx context.Context, principalID, id string) (Parcel, bool, error)
	ListParcels(ctx context.Context, principalID string) ([]Parcel, error)
	// A zero messageID clears the card.
	SaveCard(ctx context.Context, principalID, id string, messageID int64, kind CardKind) error
	// Leaves the parcel's tombstone.
	StopParcel(ctx context.Context, principalID, id string, at time.Time) (Parcel, bool, error)
	// Leaves no tombstone.
	DeleteParcel(ctx context.Context, principalID, id string) error
	// Covers every principal and leaves a tombstone for each parcel.
	DeleteExpired(ctx context.Context, before, now time.Time) (int, error)
	// Leaves no tombstone: the user did not stop these parcels, so news of one, or the user's own
	// request, follows it afresh.
	DeleteIdle(ctx context.Context, principalID string, before time.Time) ([]Parcel, error)
	// Also notes that a source listed each key that is tombstoned.
	TombstoneSeenAny(ctx context.Context, principalID string, keys []string, now time.Time) (bool, error)
	PruneTombstones(ctx context.Context, before time.Time) (int, error)

	SaveAddedNumber(ctx context.Context, number AddedNumber) error
	LoadAddedNumber(ctx context.Context, principalID, carrier, number string) (AddedNumber, bool, error)
	ListAddedNumbers(ctx context.Context, principalID string) ([]AddedNumber, error)
	DeleteAddedNumber(ctx context.Context, principalID, carrier, number string) error
	// Crosses principals on purpose: it decides whose parcel a Home Assistant read is.
	AddedNumberOwners(ctx context.Context, carrier, number string) ([]string, error)

	// Also counts the offer, and leaves an added or declined number as it is.
	RecordProposal(ctx context.Context, proposal ProposedNumber) error
	SetProposalOutcome(ctx context.Context, principalID, number string, outcome Outcome, at time.Time) error
	LoadProposal(ctx context.Context, principalID, number string) (ProposedNumber, bool, error)

	// Reports whether the notice is new, so only the first caller sends it.
	RecordNotice(ctx context.Context, principalID, parcelID string, status Status, at time.Time) (bool, error)

	LoadMailCursor(ctx context.Context, principalID string) (MailCursor, bool, error)
	SaveMailCursor(ctx context.Context, principalID string, cursor MailCursor, at time.Time) error

	LoadTracking(ctx context.Context, principalID string) (Tracking, error)
	SaveTracking(ctx context.Context, tracking Tracking) error

	LoadSettings(ctx context.Context, principalID string) (Settings, error)
	SaveSettings(ctx context.Context, settings Settings) error
}

type SourceState string

const (
	SourceOK      SourceState = "ok"
	SourceUnknown SourceState = "unknown"
	// The last read failed and the parcels shown are from an earlier one.
	SourceStale SourceState = "stale"
	// The assigned config entry is not in Home Assistant.
	SourceMissing SourceState = "missing"
)

type SourceInfo struct {
	EntryID string
	Domain  string
	Title   string
	State   SourceState
	ReadAt  time.Time
}

type Reading struct {
	Parcels []Parcel
	// A source failed to read and its last parcels stand in.
	Stale bool
	// An assigned source that Home Assistant knows has never read well, so the parcels it will list
	// are still unknown.
	Unread bool
}

type Sources interface {
	Assigned(principalID string) []string
	List(ctx context.Context, principalID string) ([]SourceInfo, error)
	Read(ctx context.Context, principalID string) (Reading, error)
}

type CardMode string

const (
	CardCurrent     CardMode = "current"
	CardStopped     CardMode = "stopped"
	CardTrackingOff CardMode = "tracking_off"
	CardIdle        CardMode = "idle"
)

var ErrCardGone = errors.New("the parcel card is gone")

// Everything it sends goes out without sound.
type Cards interface {
	SendCard(ctx context.Context, parcel Parcel) (int64, CardKind, error)
	EditCard(ctx context.Context, parcel Parcel, mode CardMode) error
	SendNotice(ctx context.Context, parcel Parcel) error
	SendSummary(ctx context.Context, principalID string, count int) error
}

type Tracker interface {
	// Removing a number the user added from Home Assistant is best effort. Stop owns all of the
	// work; the Telegram tap only authorizes it.
	Stop(ctx context.Context, principalID, parcelID string) (Parcel, bool, error)
}
