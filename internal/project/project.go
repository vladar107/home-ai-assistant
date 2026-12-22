package project

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	StatusActive    = "active"
	StatusPaused    = "paused"
	StatusDone      = "done"
	StatusAbandoned = "abandoned"

	LinkNotion     = "notion"
	LinkNAS        = "nas"
	LinkCollection = "collection"
	LinkIntake     = "intake"
	LinkURL        = "url"

	MaximumOpenProjects = 20
	MaximumItems        = 100
	MaximumLinks        = 30

	maximumTitleRunes     = 100
	maximumGoalRunes      = 500
	maximumItemRunes      = 300
	maximumNoteRunes      = 500
	maximumReferenceRunes = 500
	maximumLabelRunes     = 100

	dateLayout = "2006-01-02"
)

var (
	statuses  = []string{StatusActive, StatusPaused, StatusDone, StatusAbandoned}
	linkKinds = []string{LinkNotion, LinkNAS, LinkCollection, LinkIntake, LinkURL}
)

var ErrTooManyProjects = errors.New("the principal already has the maximum number of open projects")

type Project struct {
	ID          string
	PrincipalID string
	Title       string
	Goal        string
	Status      string
	// The message pinned in the project's tab, or zero.
	SummaryMessageID int64
	Items            []Item
	Links            []Link
	CreatedAt        time.Time
	UpdatedAt        time.Time
}

// DueOn is a local date, YYYY-MM-DD, or "".
type Item struct {
	ID     string    `json:"id,omitempty"`
	Text   string    `json:"text"`
	DoneAt time.Time `json:"done_at,omitzero"`
	DueOn  string    `json:"due_on,omitempty"`
	Note   string    `json:"note,omitempty"`
}

type Link struct {
	Kind      string `json:"kind"`
	Reference string `json:"reference"`
	Label     string `json:"label,omitempty"`
}

func (p Project) Open() bool { return Open(p.Status) }

func Open(status string) bool { return status == StatusActive || status == StatusPaused }

func (i Item) Done() bool { return !i.DoneAt.IsZero() }

func (p Project) OpenItems() []Item {
	var open []Item
	for _, item := range p.Items {
		if !item.Done() {
			open = append(open, item)
		}
	}
	return open
}

func (p Project) NextDue() (Item, bool) {
	var next Item
	found := false
	for _, item := range p.OpenItems() {
		if item.DueOn != "" && (!found || item.DueOn < next.DueOn) {
			next, found = item, true
		}
	}
	return next, found
}

func (p Project) item(id string) (int, bool) {
	index := slices.IndexFunc(p.Items, func(item Item) bool { return item.ID == id })
	return index, index >= 0
}

func (p Project) clone() Project {
	p.Items, p.Links = slices.Clone(p.Items), slices.Clone(p.Links)
	return p
}

func cleanLine(value string) string { return strings.Join(strings.Fields(value), " ") }

func plainText(value string, limit int, what string) (string, error) {
	text := cleanLine(value)
	if utf8.RuneCountInString(text) > limit {
		return "", fmt.Errorf("%s has at most %d characters", what, limit)
	}
	if strings.IndexFunc(text, unicode.IsControl) >= 0 {
		return "", fmt.Errorf("%s must be plain text", what)
	}
	return text, nil
}

func normalizeTitle(value string) (string, error) {
	title, err := plainText(value, maximumTitleRunes, "a project title")
	if err != nil {
		return "", err
	}
	if title == "" {
		return "", fmt.Errorf("a project needs a title, such as find a dentist")
	}
	return title, nil
}

func normalizeGoal(value string) (string, error) {
	return plainText(value, maximumGoalRunes, "a goal")
}

func normalizeStatus(value string) (string, error) {
	status := strings.ToLower(strings.TrimSpace(value))
	if !slices.Contains(statuses, status) {
		return "", fmt.Errorf("status must be one of %s", strings.Join(statuses, ", "))
	}
	return status, nil
}

func normalizeItemText(value string) (string, error) {
	text, err := plainText(value, maximumItemRunes, "an item")
	if err != nil {
		return "", err
	}
	if text == "" {
		return "", fmt.Errorf("an item needs its text")
	}
	return text, nil
}

func normalizeNote(value string) (string, error) {
	return plainText(value, maximumNoteRunes, "a note")
}

func normalizeDue(value string) (string, error) {
	due := strings.TrimSpace(value)
	if due == "" {
		return "", nil
	}
	parsed, err := time.Parse(dateLayout, due)
	if err != nil || parsed.Year() < 2000 || parsed.Year() > 2100 {
		return "", fmt.Errorf("due_on must be a date such as 2026-11-03")
	}
	return parsed.Format(dateLayout), nil
}

func normalizeItem(item Item) (Item, error) {
	text, err := normalizeItemText(item.Text)
	if err != nil {
		return Item{}, err
	}
	due, err := normalizeDue(item.DueOn)
	if err != nil {
		return Item{}, err
	}
	note, err := normalizeNote(item.Note)
	if err != nil {
		return Item{}, err
	}
	return Item{ID: item.ID, Text: text, DoneAt: item.DoneAt, DueOn: due, Note: note}, nil
}

// A collection is checked against the principal's collections by the caller.
func normalizeLink(link Link) (Link, error) {
	kind := strings.ToLower(strings.TrimSpace(link.Kind))
	if !slices.Contains(linkKinds, kind) {
		return Link{}, fmt.Errorf("kind must be one of %s", strings.Join(linkKinds, ", "))
	}
	reference, err := plainText(link.Reference, maximumReferenceRunes, "a reference")
	if err != nil {
		return Link{}, err
	}
	if reference == "" {
		return Link{}, fmt.Errorf("a link needs its reference")
	}
	if kind == LinkURL && !strings.HasPrefix(reference, "https://") && !strings.HasPrefix(reference, "http://") {
		return Link{}, fmt.Errorf("a url link must start with https:// or http://")
	}
	label, err := plainText(link.Label, maximumLabelRunes, "a label")
	if err != nil {
		return Link{}, err
	}
	return Link{Kind: kind, Reference: reference, Label: label}, nil
}

// Derived from the approval, so executing it twice gives the same IDs.
func itemID(approvalID string, index int) string {
	digest := sha256.Sum256(fmt.Appendf(nil, "%s:%d", approvalID, index))
	return hex.EncodeToString(digest[:4])
}
