package research

import (
	"context"

	"github.com/vladar107/home-ai-assistant/internal/clip"
	"github.com/vladar107/home-ai-assistant/internal/export"
)

const (
	notesTable = "research_notes"
	findsTable = "research_finds"

	maximumTitleRunes = 80
	// storedLayout is how the store writes times; it compares them as text, so a restored time is
	// rewritten in it.
	storedLayout = "2006-01-02T15:04:05.000Z"
)

// Exporter is the Research section of a user's export: the run's notes, with their outside and
// private marks, and the finds it sent, with the user's reactions, which the cap and the next runs read.
func Exporter() export.Exporter { return exporter{} }

type exporter struct{}

func (exporter) Section() export.Section {
	return export.Section{Name: "research", Label: "Research", Version: 1, Tables: []export.Table{{Name: notesTable}, {Name: findsTable}}}
}

func (exporter) Keep(string, export.Row) bool { return true }

// Plan adds the notes when the principal has none, and each find whose ID is new.
func (exporter) Plan(ctx context.Context, plan *export.Planning, _ int, tables export.Tables) error {
	current, err := plan.Current(ctx, notesTable)
	if err != nil {
		return err
	}
	for _, row := range tables[notesTable] {
		if len(current) > 0 {
			plan.Present()
			continue
		}
		if !validNotes(row) {
			plan.Skip("research notes", "they could not be read")
			continue
		}
		plan.Add(notesTable, canonical(row, "updated_at"))
		plan.Adding("research notes")
		current = append(current, row)
	}
	finds, err := plan.Current(ctx, findsTable)
	if err != nil {
		return err
	}
	known := make(map[string]bool, len(finds))
	for _, row := range finds {
		known[row.Text("id")] = true
	}
	for _, row := range tables[findsTable] {
		id := row.Text("id")
		title := export.Quote(clip.Runes(row.Text("text"), maximumTitleRunes))
		if known[id] {
			plan.Present()
			continue
		}
		if !validFind(row) {
			plan.Skip(title, "it could not be read")
			continue
		}
		plan.Add(findsTable, canonical(row, "sent_at", "reacted_at"))
		plan.Adding(title)
		known[id] = true
	}
	return nil
}

// validNotes reports whether a stored notes row is one the service could have written.
func validNotes(row export.Row) bool {
	text := row.Text("notes")
	_, timed := row.Time("updated_at")
	return len(row) == 4 && text != "" && clean(text, MaximumNotesRunes) == text && timed && validFlag(row, "outside") && validFlag(row, "private")
}

// validFind reports whether a stored find row is one the service could have written.
func validFind(row export.Row) bool {
	text := row.Text("text")
	if len(row) != 8 || !validFindID(row.Text("id")) || text == "" || clean(text, MaximumMessageRunes) != text || !validFlag(row, "outside") || !validFlag(row, "private") {
		return false
	}
	if _, ok := row.Time("sent_at"); !ok || row.Null("reaction_class") || row.Null("reaction_emoji") {
		return false
	}
	switch row.Text("reaction_class") {
	case "":
		return row.Null("reacted_at") && row.Text("reaction_emoji") == ""
	case ReactionPositive, ReactionNegative:
		_, ok := row.Time("reacted_at")
		return ok && len([]rune(row.Text("reaction_emoji"))) <= maximumEmojiRunes
	}
	return false
}

// canonical is a copy of the row with its non-null time columns in the store's layout.
func canonical(row export.Row, columns ...string) export.Row {
	write := row.Clone()
	for _, column := range columns {
		if at, ok := row.Time(column); ok {
			write[column] = at.UTC().Format(storedLayout)
		}
	}
	return write
}

func validFlag(row export.Row, column string) bool {
	value, ok := row.Int(column)
	return ok && (value == 0 || value == 1)
}
