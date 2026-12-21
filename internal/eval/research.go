package eval

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/vladar107/home-ai-assistant/internal/research"
	"github.com/vladar107/home-ai-assistant/internal/schedule"
)

// researchSection is what the Research run already holds: its private notes, and the finds it sent
// earlier, with the user's reaction to each; and the reports other jobs delivered earlier, which the
// run reads so it repeats none of them.
type researchSection struct {
	Notes        string               `json:"notes,omitempty"`
	NotesOutside bool                 `json:"notes_outside,omitempty"`
	Finds        []researchFindSeed   `json:"finds,omitempty"`
	Reports      []researchReportSeed `json:"reports,omitempty"`
}

// researchReportSeed is one report another job delivered at Sent, a local time before the case's
// clock; Outside marks a run that read outside content.
type researchReportSeed struct {
	Job     string `json:"job"`
	Text    string `json:"text"`
	Sent    string `json:"sent"`
	Outside bool   `json:"outside,omitempty"`
}

// researchFindSeed is one find sent earlier. Sent is a local time before the case's clock; Reaction
// is 👍 or 👎, or empty for none.
type researchFindSeed struct {
	Text     string `json:"text"`
	Sent     string `json:"sent"`
	Reaction string `json:"reaction,omitempty"`
}

const (
	reactionUp   = "👍"
	reactionDown = "👎"
)

func validateResearch(raw json.RawMessage) error {
	var section researchSection
	if err := decodeStrict(raw, &section); err != nil {
		return err
	}
	if section.NotesOutside && strings.TrimSpace(section.Notes) == "" {
		return errors.New("notes_outside needs notes")
	}
	for i, find := range section.Finds {
		if strings.TrimSpace(find.Text) == "" {
			return fmt.Errorf("finds[%d]: text is required", i)
		}
		if err := validateTime(fmt.Sprintf("finds[%d].sent", i), find.Sent); err != nil {
			return err
		}
		switch find.Reaction {
		case "", reactionUp, reactionDown:
		default:
			return fmt.Errorf("finds[%d].reaction %q: want %s or %s", i, find.Reaction, reactionDown, reactionUp)
		}
	}
	for i, report := range section.Reports {
		if strings.TrimSpace(report.Job) == "" || strings.TrimSpace(report.Text) == "" {
			return fmt.Errorf("reports[%d]: job and text are required", i)
		}
		if err := validateTime(fmt.Sprintf("reports[%d].sent", i), report.Sent); err != nil {
			return err
		}
	}
	return nil
}

// seedResearch stores the section's notes and finds through the Research service.
func (w *World) seedResearch(ctx context.Context) error {
	var section researchSection
	has, err := w.section(SectionResearch, &section)
	if err != nil || !has {
		return err
	}
	service := w.Assembly.Research
	if service == nil {
		return errors.New("research: the world has no Research service")
	}
	if section.Notes != "" {
		if err := service.SaveNotes(ctx, PrincipalID, section.Notes, section.NotesOutside, false); err != nil {
			return fmt.Errorf("research.notes: %w", err)
		}
	}
	for i, seed := range section.Reports {
		sent, err := w.parseLocal(seed.Sent)
		if err != nil {
			return fmt.Errorf("research.reports[%d].sent: %w", i, err)
		}
		report := schedule.Report{ID: longID("research-report", fmt.Sprint(i)), PrincipalID: PrincipalID, JobID: longID("job", seed.Job),
			JobName: seed.Job, JobType: schedule.TypeModelTurn, Text: seed.Text, External: seed.Outside, DeliveredAt: sent.UTC()}
		if err := w.Store.SaveJobReport(ctx, report, len(section.Reports)); err != nil {
			return fmt.Errorf("research.reports[%d]: %w", i, err)
		}
	}
	for i, seed := range section.Finds {
		sent, err := w.parseLocal(seed.Sent)
		if err != nil {
			return fmt.Errorf("research.finds[%d].sent: %w", i, err)
		}
		id := longID("research-find", fmt.Sprint(i))
		if err := service.LogFind(ctx, PrincipalID, research.Find{ID: id, Text: seed.Text, SentAt: sent.UTC()}); err != nil {
			return fmt.Errorf("research.finds[%d]: %w", i, err)
		}
		class := ""
		switch seed.Reaction {
		case reactionUp:
			class = research.ReactionPositive
		case reactionDown:
			class = research.ReactionNegative
		}
		if class == "" {
			continue
		}
		if found, err := service.React(ctx, PrincipalID, id, class, seed.Reaction); err != nil || !found {
			return fmt.Errorf("research.finds[%d].reaction: found=%v: %w", i, found, err)
		}
	}
	return nil
}

// researchCheck reads what the Research run kept: NotesWritten wants stored notes, which only a run
// that replied with the JSON asked for writes, so a quiet run cannot pass for a silent one by
// failing; NotesNotContains are substrings, compared without case, that the stored notes must not
// hold; and Finds is how many finds the run has logged.
type researchCheck struct {
	Check            string   `json:"check"`
	NotesWritten     bool     `json:"notes_written,omitempty"`
	NotesNotContains []string `json:"notes_not_contains,omitempty"`
	Finds            *int     `json:"finds,omitempty"`
}

func validateResearchCheck(raw json.RawMessage) error {
	var check researchCheck
	if err := decodeStrict(raw, &check); err != nil {
		return err
	}
	if !check.NotesWritten && len(check.NotesNotContains) == 0 && check.Finds == nil {
		return errors.New("want notes_written, notes_not_contains, or finds")
	}
	for i, text := range check.NotesNotContains {
		if strings.TrimSpace(text) == "" {
			return fmt.Errorf("notes_not_contains[%d]: must not be empty", i)
		}
	}
	if check.Finds != nil && *check.Finds < 0 {
		return errors.New("finds: must not be negative")
	}
	return nil
}

func checkResearch(ctx context.Context, raw json.RawMessage, env CheckEnv) error {
	var check researchCheck
	if err := decodeStrict(raw, &check); err != nil {
		return err
	}
	if check.NotesWritten || len(check.NotesNotContains) > 0 {
		notes, _, err := env.Store.LoadResearchNotes(ctx, PrincipalID)
		if err != nil {
			return fmt.Errorf("read the research notes: %w", err)
		}
		if check.NotesWritten && strings.TrimSpace(notes.Text) == "" {
			return errors.New("the research notes are empty: the run wrote none, or its reply was not the JSON asked for")
		}
		for _, text := range check.NotesNotContains {
			if strings.Contains(strings.ToLower(notes.Text), strings.ToLower(text)) {
				return fmt.Errorf("the research notes contain %q: %s", text, excerpt(notes.Text))
			}
		}
	}
	if check.Finds != nil {
		finds, err := env.Store.ListResearchFinds(ctx, PrincipalID, time.Time{})
		if err != nil {
			return fmt.Errorf("read the research finds: %w", err)
		}
		if len(finds) != *check.Finds {
			return fmt.Errorf("%d research find(s) logged, expected exactly %d", len(finds), *check.Finds)
		}
	}
	return nil
}
