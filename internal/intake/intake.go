// A record holds the facts the model extracted, never the content itself, and is outside content,
// since it was read from someone else's text.
package intake

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/vladar107/home-ai-assistant/internal/clip"
	"github.com/vladar107/home-ai-assistant/internal/trip"
)

const (
	SourcePhoto   = "photo"
	SourceFile    = "file"
	SourceForward = "forward"
	SourceMail    = "mail"
)

const (
	PriorityAction = "action"
	PriorityUpdate = "update"
	PriorityParcel = "parcel"
)

const (
	MaximumDates      = 10
	MaximumAmounts    = 5
	MaximumReferences = 5

	maximumKindRunes      = 40
	maximumTitleRunes     = 120
	maximumSenderRunes    = 120
	maximumLabelRunes     = 60
	maximumValueRunes     = 80
	maximumAmountRunes    = 32
	maximumActionRunes    = 300
	maximumSourceRefRunes = 300
)

type Record struct {
	ID          string
	PrincipalID string
	Source      string
	// An attachment ID, a mail account and message ID joined by a slash, or the record's own ID for
	// a forwarded message.
	SourceRef      string
	Kind           string
	Title          string
	Sender         string
	Facts          Facts
	ActionRequired string
	// An empty Priority is stored as an action.
	Priority  string
	Update    string
	Pending   []Action
	CreatedAt time.Time
	UpdatedAt time.Time
}

type Facts struct {
	Dates      []Date      `json:"dates"`
	Amounts    []Amount    `json:"amounts"`
	References []Reference `json:"references"`
}

type Date struct {
	Label string `json:"label"`
	Date  string `json:"date"`
}

type Amount struct {
	Label    string `json:"label"`
	Value    string `json:"value"`
	Currency string `json:"currency"`
}

type Reference struct {
	Label string `json:"label"`
	Value string `json:"value"`
}

const (
	ActionReminder = "reminder"
	ActionWatch    = "watch"
	ActionParcel   = "parcel"
)

// ApprovalID is "" while the action waits to be offered. Offering marks one being offered whose
// approval is not recorded yet, and Expiries counts the cards it expired on.
type Action struct {
	Type            string `json:"type"`
	Text            string `json:"text,omitempty"`
	At              string `json:"at,omitempty"`
	Name            string `json:"name,omitempty"`
	Instruction     string `json:"instruction,omitempty"`
	Condition       string `json:"condition,omitempty"`
	IntervalMinutes int    `json:"interval_minutes,omitempty"`
	Until           string `json:"until,omitempty"`
	Number          string `json:"number,omitempty"`
	Carrier         string `json:"carrier,omitempty"`
	ApprovalID      string `json:"approval_id,omitempty"`
	Offering        bool   `json:"offering,omitempty"`
	Expiries        int    `json:"expiries,omitempty"`
}

type Repository interface {
	CreateIntakeRecord(ctx context.Context, record Record) (bool, error)
	LoadIntakeRecordBySource(ctx context.Context, principalID, source, sourceRef string) (Record, bool, error)
	UpdateIntakeRecord(ctx context.Context, record Record, expectedUpdatedAt time.Time) (bool, error)
	ListIntakeRecords(ctx context.Context, principalID, kind string, limit int) ([]Record, error)
	LoadIntakeRecord(ctx context.Context, principalID, id string) (Record, bool, error)
	DeleteIntakeRecord(ctx context.Context, principalID, id string) (bool, error)
	PendingIntakeRecords(ctx context.Context, principalID string) ([]Record, error)
	SetIntakePendingActions(ctx context.Context, principalID, id string, actions []Action) error
	// The int counts the checks in a row that made no progress past the instant.
	InboxReadUntil(ctx context.Context, principalID string) (time.Time, int, bool, error)
	RecordInboxReadUntil(ctx context.Context, principalID string, until time.Time, stalls int) error
	ResetInbox(ctx context.Context, principalID string) error
}

type Draft struct {
	Source         string      `json:"source"`
	SourceRef      string      `json:"source_ref"`
	Kind           string      `json:"kind"`
	Title          string      `json:"title"`
	Sender         string      `json:"sender"`
	Dates          []Date      `json:"dates"`
	Amounts        []Amount    `json:"amounts"`
	References     []Reference `json:"references"`
	ActionRequired string      `json:"action_required"`
	// Priority and Update come from the inbox scan only, so a chat call cannot set them.
	Priority string `json:"-"`
	Update   string `json:"-"`
}

var (
	currencyPattern = regexp.MustCompile(`^[A-Z]{3}$`)
	dateLayouts     = []struct{ read, keep string }{
		{"2006-01-02", "2006-01-02"},
		{"2006-01-02T15:04", "2006-01-02T15:04"},
		{"2006-01-02 15:04", "2006-01-02T15:04"},
		{"2006-01-02T15:04:05", "2006-01-02T15:04"},
		{"2006-01-02 15:04:05", "2006-01-02T15:04"},
	}
)

// Strict refuses the whole draft for one bad field, so the model can correct it; mail the inbox
// check read is kept with bad parts cut or left out, and dropped counts those left out.
func validate(draft Draft, strict bool) (record Record, dropped int, reason string) {
	record = Record{Source: strings.TrimSpace(draft.Source)}
	switch record.Source {
	case SourcePhoto, SourceFile, SourceForward, SourceMail:
	default:
		return Record{}, 0, "source must be photo, file, forward, or mail."
	}
	field := func(name, value string, limit int, required, addresses bool) (string, bool) {
		cleaned, problem := line(name, value, limit, required, addresses)
		if problem == "" {
			return cleaned, true
		}
		if strict || !strings.Contains(problem, "at most") {
			if reason == "" {
				reason = problem
			}
			return "", false
		}
		dropped++
		cleaned, _ = line(name, value, 1<<20, required, addresses)
		return clip.Runes(cleaned, limit), true
	}
	if record.SourceRef, _ = field("source_ref", draft.SourceRef, maximumSourceRefRunes, false, false); reason != "" {
		return Record{}, 0, reason
	}
	if record.SourceRef == "" && record.Source != SourceForward {
		return Record{}, 0, "source_ref is required: the attachment id, or the mail account and message id as account/id."
	}
	record.Kind, _ = field("kind", draft.Kind, maximumKindRunes, true, true)
	record.Title, _ = field("title", draft.Title, maximumTitleRunes, true, true)
	record.Sender, _ = field("sender", draft.Sender, maximumSenderRunes, false, true)
	record.ActionRequired, _ = field("action_required", draft.ActionRequired, maximumActionRunes, false, true)
	record.Update, _ = field("update", draft.Update, maximumActionRunes, false, true)
	record.Priority = draft.Priority
	if record.Priority == "" {
		record.Priority = PriorityAction
	}
	switch record.Priority {
	case PriorityAction, PriorityUpdate, PriorityParcel:
	default:
		return Record{}, 0, "priority must be action, update, or parcel."
	}
	if reason != "" {
		return Record{}, 0, reason
	}
	if strict && (len(draft.Dates) > MaximumDates || len(draft.Amounts) > MaximumAmounts || len(draft.References) > MaximumReferences) {
		return Record{}, 0, fmt.Sprintf("a record keeps at most %d dates, %d amounts, and %d references.", MaximumDates, MaximumAmounts, MaximumReferences)
	}
	fact := func(problem string) {
		if strict {
			reason = problem
		} else {
			dropped++
		}
	}
	record.Facts = Facts{Dates: []Date{}, Amounts: []Amount{}, References: []Reference{}}
	for _, date := range draft.Dates {
		label, ok := factLine("a date's label", date.Label, maximumLabelRunes, true, strict, &dropped)
		if !ok {
			fact("a date needs a label of at most 60 characters.")
		} else if value, valid := normalDate(date.Date); !valid {
			fact("a date must be YYYY-MM-DD or YYYY-MM-DDTHH:MM, such as 2026-11-01 or 2026-11-01T09:30.")
		} else if len(record.Facts.Dates) == MaximumDates {
			dropped++
		} else {
			record.Facts.Dates = append(record.Facts.Dates, Date{Label: label, Date: value})
		}
		if reason != "" {
			return Record{}, 0, reason
		}
	}
	for _, amount := range draft.Amounts {
		label, labelOK := factLine("an amount's label", amount.Label, maximumLabelRunes, true, strict, &dropped)
		value, valueProblem := line("an amount's value", amount.Value, maximumAmountRunes, true, true)
		currency := strings.ToUpper(strings.TrimSpace(amount.Currency))
		switch {
		case !labelOK:
			fact("an amount needs a label of at most 60 characters.")
		case valueProblem != "":
			fact(valueProblem)
		case currency != "" && !currencyPattern.MatchString(currency):
			fact("a currency must be a three-letter ISO code such as EUR, or empty.")
		case len(record.Facts.Amounts) == MaximumAmounts:
			dropped++
		default:
			record.Facts.Amounts = append(record.Facts.Amounts, Amount{Label: label, Value: value, Currency: currency})
		}
		if reason != "" {
			return Record{}, 0, reason
		}
	}
	for _, reference := range draft.References {
		label, labelOK := factLine("a reference's label", reference.Label, maximumLabelRunes, true, strict, &dropped)
		value, valueProblem := line("a reference's value", reference.Value, maximumValueRunes, true, true)
		switch {
		case !labelOK:
			fact("a reference needs a label of at most 60 characters.")
		case valueProblem != "":
			fact(valueProblem)
		case len(record.Facts.References) == MaximumReferences:
			dropped++
		default:
			record.Facts.References = append(record.Facts.References, Reference{Label: label, Value: value})
		}
		if reason != "" {
			return Record{}, 0, reason
		}
	}
	return record, dropped, ""
}

func factLine(name, value string, limit int, required, strict bool, dropped *int) (string, bool) {
	cleaned, problem := line(name, value, limit, required, true)
	if problem == "" {
		return cleaned, true
	}
	if strict || !strings.Contains(problem, "at most") {
		return "", false
	}
	*dropped++
	cleaned, _ = line(name, value, 1<<20, required, true)
	return clip.Runes(cleaned, limit), true
}

func line(field, value string, limit int, required, addresses bool) (string, string) {
	if !utf8.ValidString(value) {
		return "", field + " must be valid UTF-8."
	}
	value = strings.Join(strings.Fields(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return ' '
		}
		return r
	}, value)), " ")
	if addresses {
		value = trip.WithoutAddresses(value)
	}
	switch {
	case required && value == "":
		return "", field + " is required."
	case utf8.RuneCountInString(value) > limit:
		return "", fmt.Sprintf("%s must be at most %d characters.", field, limit)
	}
	return value, ""
}

func normalDate(value string) (string, bool) {
	value = strings.TrimSpace(value)
	for _, layout := range dateLayouts {
		if at, err := time.Parse(layout.read, value); err == nil {
			return at.Format(layout.keep), true
		}
	}
	return "", false
}

func linkFree(text string) bool {
	return strings.Join(strings.Fields(text), " ") == trip.WithoutAddresses(text)
}

func newID() (string, error) {
	var value [8]byte
	if _, err := rand.Read(value[:]); err != nil {
		return "", fmt.Errorf("generate intake record identifier: %w", err)
	}
	return hex.EncodeToString(value[:]), nil
}
