// A restore adds only what is missing and never overwrites. Secrets, credentials, conversations,
// and operational records must be in no section.
package export

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/vladar107/home-ai-assistant/internal/locale"
)

// Every row is the principal's, so it never carries principal_id. Numbers read from a file are
// json.Number.
type Row map[string]any

func (r Row) Text(column string) string {
	value, _ := r[column].(string)
	return value
}

func (r Row) Null(column string) bool {
	value, found := r[column]
	return !found || value == nil
}

func (r Row) Int(column string) (int64, bool) {
	switch value := r[column].(type) {
	case int64:
		return value, true
	case json.Number:
		number, err := value.Int64()
		return number, err == nil
	case float64:
		if value == math.Trunc(value) && math.Abs(value) < 1<<53 {
			return int64(value), true
		}
	}
	return 0, false
}

func (r Row) Float(column string) (float64, bool) {
	switch value := r[column].(type) {
	case float64:
		return value, true
	case int64:
		return float64(value), true
	case json.Number:
		number, err := value.Float64()
		return number, err == nil
	}
	return 0, false
}

func (r Row) Bool(column string) bool {
	value, _ := r.Int(column)
	return value == 1
}

func (r Row) Time(column string) (time.Time, bool) {
	parsed, err := time.Parse(time.RFC3339Nano, r.Text(column))
	return parsed, err == nil
}

func (r Row) Clone() Row { return maps.Clone(r) }

type Tables map[string][]Row

// Omit are columns that must never leave the database, such as a secret, or a message ID that means
// something only in one chat.
type Table struct {
	Name string
	Omit []string
}

type Section struct {
	Name    string
	Label   string
	Version int
	Tables  []Table
}

type Exporter interface {
	Section() Section
	Keep(table string, row Row) bool
	// version is the section's version in the file, never newer than the exporter's.
	Plan(ctx context.Context, plan *Planning, version int, tables Tables) error
}

type Restorer interface {
	Restored(ctx context.Context, principalID string)
}

type Write struct {
	Table string
	Row   Row
}

// Checked in the transaction that writes a section, so a record created meanwhile elsewhere can
// never push the principal past the cap. Where is SQL the owner writes in code.
type Limit struct {
	Table string
	Where string
	Args  []any
	Max   int
}

type Store interface {
	ExportRows(ctx context.Context, table, principalID string, omit []string) ([]Row, error)
	Columns(ctx context.Context, table string) ([]string, error)
	// true means the ID is the principal's, false another principal's; a free ID is left out.
	IDOwners(ctx context.Context, table, principalID string, ids []string) (map[string]bool, error)
	RestoreRows(ctx context.Context, principalID string, writes []Write, limits []Limit) error
	locale.Preferences
}

const (
	RefPlace      = "place"
	RefTrip       = "trip"
	RefCollection = "collection"
	RefIntake     = "intake"
	RefProject    = "project"
	// A route watch names its route by name, folded to lower case.
	RefRoute = "route"
	// The reminder is a job whose ID is derived from its trip's and booking's.
	RefTripReminder = "trip_reminder"
)

// Another principal may hold a derived ID too, so a few are tried.
const maximumAttempts = 8

type Assignment struct {
	ID      string
	Present bool
}

type Planning struct {
	principalID string
	now         time.Time
	store       Store
	known       map[string]map[string]string
	derive      func(table, id string, attempt int) string
	applying    bool

	result  SectionResult
	writes  []Write
	limits  []Limit
	guards  map[string][]string
	present map[string]map[string]string
	added   map[string]map[string]string
	dropped map[string]map[string]string
}

func newPlanning(principalID string, now time.Time, store Store, known map[string]map[string]string, derive func(string, string, int) string, section Section, applying bool) *Planning {
	return &Planning{
		principalID: principalID, now: now, store: store, known: known, derive: derive, applying: applying,
		result:  SectionResult{Section: section.Name, Label: section.Label},
		guards:  map[string][]string{},
		present: map[string]map[string]string{}, added: map[string]map[string]string{}, dropped: map[string]map[string]string{},
	}
}

// Work that matters only for a write, such as minting a secret, is left out of a preview.
func (p *Planning) Applying() bool { return p.applying }

func (p *Planning) Limit(limit Limit) { p.limits = append(p.limits, limit) }

// The section's write fails when the record is already gone.
func (p *Planning) Guard(kind, id string) {
	if !slices.Contains(p.guards[kind], id) {
		p.guards[kind] = append(p.guards[kind], id)
	}
}

// What is derived from a dropped record, such as a booking's check-in reminder, must be skipped
// too.
func (p *Planning) Drop(kind, id string) {
	kind = droppedKind(kind)
	if p.dropped[kind] == nil {
		p.dropped[kind] = map[string]string{}
	}
	p.dropped[kind][id] = ""
}

func (p *Planning) Dropped(kind, id string) bool {
	kind = droppedKind(kind)
	_, here := p.dropped[kind][id]
	_, earlier := p.known[kind][id]
	return here || earlier
}

func droppedKind(kind string) string { return "dropped:" + kind }

func (p *Planning) PrincipalID() string { return p.principalID }

func (p *Planning) Now() time.Time { return p.now }

func (p *Planning) Current(ctx context.Context, table string) ([]Row, error) {
	return p.store.ExportRows(ctx, table, p.principalID, nil)
}

// An ID another principal holds is replaced by one derived with the installation's key, so
// restoring again finds the same record and the plan never shows that another principal held it.
func (p *Planning) Assign(ctx context.Context, table string, ids []string) (map[string]Assignment, error) {
	assigned := make(map[string]Assignment, len(ids))
	owners, err := p.store.IDOwners(ctx, table, p.principalID, ids)
	if err != nil {
		return nil, err
	}
	var taken []string
	for _, id := range ids {
		mine, held := owners[id]
		switch {
		case !held:
			assigned[id] = Assignment{ID: id}
		case mine:
			assigned[id] = Assignment{ID: id, Present: true}
		default:
			taken = append(taken, id)
		}
	}
	for attempt := 0; len(taken) > 0; attempt++ {
		if attempt == maximumAttempts {
			return nil, fmt.Errorf("no free ID was found for a record of %s", table)
		}
		candidates := make(map[string]string, len(taken))
		list := make([]string, 0, len(taken))
		for _, id := range taken {
			candidate := p.derive(table, id, attempt)
			candidates[candidate] = id
			list = append(list, candidate)
		}
		owners, err := p.store.IDOwners(ctx, table, p.principalID, list)
		if err != nil {
			return nil, err
		}
		taken = taken[:0]
		for _, candidate := range list {
			mine, held := owners[candidate]
			switch {
			case !held:
				assigned[candidates[candidate]] = Assignment{ID: candidate}
			case mine:
				assigned[candidates[candidate]] = Assignment{ID: candidate, Present: true}
			default:
				taken = append(taken, candidates[candidate])
			}
		}
	}
	return assigned, nil
}

// False means the record is neither restored nor already there, so whatever refers to it must be
// skipped rather than stored dangling.
func (p *Planning) Resolve(kind, id string) (string, bool) {
	for _, refs := range []map[string]map[string]string{p.added, p.present, p.known} {
		if target, found := refs[kind][id]; found {
			return target, true
		}
	}
	return "", false
}

// A record already there stays referable even when the section fails to restore.
func (p *Planning) Refer(kind, from, to string, present bool) {
	refs := p.added
	if present {
		refs = p.present
	}
	if refs[kind] == nil {
		refs[kind] = map[string]string{}
	}
	refs[kind][from] = to
}

func (p *Planning) Add(table string, row Row) {
	p.writes = append(p.writes, Write{Table: table, Row: row})
}

func (p *Planning) Adding(title string) {
	p.result.Added = append(p.result.Added, Addition{Title: title})
}

// Text that changes what the assistant does, such as a memory entry or a job's instruction, must be
// shown in full in the preview.
func (p *Planning) AddingText(title, text string) {
	p.result.Added = append(p.result.Added, Addition{Title: title, Text: text})
}

func (p *Planning) Present() { p.result.Present++ }

func (p *Planning) Skip(title, reason string) {
	p.result.Skipped = append(p.result.Skipped, Skipped{Title: title, Reason: reason})
}

type SectionResult struct {
	Section string
	Label   string
	Refused string
	Added   []Addition
	Present int
	Skipped []Skipped
	Failed  bool
}

type Addition struct {
	Title string
	Text  string
}

type Skipped struct {
	Title  string
	Reason string
}

func Quote(title string) string {
	title = strings.Join(strings.Fields(title), " ")
	return `"` + title + `"`
}
