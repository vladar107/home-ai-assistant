package telegram

import (
	"context"
	"unicode/utf8"

	"github.com/vladar107/home-ai-assistant/internal/approval"
	"github.com/vladar107/home-ai-assistant/internal/clip"
	"github.com/vladar107/home-ai-assistant/internal/conversation"
	"github.com/vladar107/home-ai-assistant/internal/locale"
)

var (
	changesWarning   = locale.T("⚠️ A marked change carries a warning; open it before confirming.", "⚠️ У отмеченного изменения есть предупреждение; открой его, прежде чем подтверждать.")
	changesConfirm   = locale.T("Confirm %[1]s of %[2]s", "Подтвердить %[1]s из %[2]s")
	changesRejectAll = locale.T("Reject all", "Отклонить все")
)

// The view puts the numbers of its Confirm button where {1} and {2} stand.
func changesLabels(language locale.Language) map[string]any {
	words := make(map[string]string)
	for state, word := range approval.StateWords(language) {
		words[string(state)] = word
	}
	counts := make([]string, approval.MaximumBundleItems+1)
	for number := range counts {
		counts[number] = approval.ChangeCount.FormatIn(language, number)
	}
	return map[string]any{
		"words":     words,
		"counts":    counts,
		"warning":   changesWarning.In(language),
		"confirm":   changesConfirm.FormatIn(language, "{1}", "{2}"),
		"rejectAll": changesRejectAll.In(language),
		"preview":   locale.Preview.In(language),
	}
}

// A title cut below this is too short to tell its change apart.
const changesTitleFloor = 24

// changesData is what a changes widget shows: a proposal of several changes, each with its title,
// state, and once resolved its outcome, and the full texts when they fit beside the titles. Its
// keys are one letter each to keep the data small. Changes widgets already in chats read this
// shape, so it only grows: a view reads what it knows and ignores the rest, and a state code it
// does not know is drawn by its outcome line.
//
//	i  the approval ID the widget's taps name
//	h  the heading of an offered proposal
//	c  the changes, in the order the user sees them
//	s  where the proposal stands
//	p  true when Preview is offered
//	g  the language the widget draws its labels in, none for English
type changesData struct {
	ID      string        `json:"i"`
	Heading string        `json:"h,omitempty"`
	Changes []changesItem `json:"c"`
	Status  string        `json:"s,omitempty"`
	Preview bool          `json:"p,omitempty"`
	Lang    string        `json:"g,omitempty"`
}

// changesItem is one change of a changes widget.
//
//	t  the title, which may be shortened
//	s  the state code, as approval.ChangeState
//	w  true when the change's summary starts with a warning
//	o  what a done change says beyond its state word, or a failed change's whole line
//	x  the change's whole text, when every text fits the data
type changesItem struct {
	Title   string `json:"t"`
	State   string `json:"s"`
	Warned  bool   `json:"w,omitempty"`
	Outcome string `json:"o,omitempty"`
	Text    string `json:"x,omitempty"`
}

func changesDataFor(shown approval.Shown, preview bool) changesData {
	data := changesData{
		ID: shown.ID, Heading: plainWidgetText(shown.Heading), Status: plainWidgetText(shown.Status), Preview: preview, Lang: widgetLanguage(shown.Language),
		Changes: make([]changesItem, len(shown.Changes)),
	}
	for index, change := range shown.Changes {
		item := changesItem{Title: plainWidgetText(change.Title), State: string(change.State), Warned: change.Warned, Text: plainWidgetText(change.Text)}
		item.Outcome = plainWidgetText(outcomeOf(change))
		data.Changes[index] = item
	}
	return data
}

// A failed change's whole line is its advice when it has no outcome of its own, such as after a
// restart.
func outcomeOf(change approval.Change) string {
	switch change.State {
	case approval.ChangeDone:
		return change.Detail
	case approval.ChangeFailed:
		return change.Outcome
	default:
		return ""
	}
}

// Outcomes are shortened only after titles, and the status and heading as a last resort. The data
// is always updated, since the caption carries the tally.
func encodeChangesData(shown approval.Shown, preview bool) (data string, shortened, fits bool) {
	full := changesDataFor(shown, preview)
	maxTitle, maxOutcome := 0, 0
	for _, item := range full.Changes {
		maxTitle = max(maxTitle, utf8.RuneCountInString(item.Title))
		maxOutcome = max(maxOutcome, utf8.RuneCountInString(item.Outcome))
	}
	maxStatus, maxHeading := utf8.RuneCountInString(full.Status), utf8.RuneCountInString(full.Heading)
	type limits struct{ title, outcome, status, heading int }
	whole := limits{maxTitle, maxOutcome, maxStatus, maxHeading}
	encode := func(at limits, texts bool) (string, bool) {
		built := full
		built.Status, built.Heading = clip.Runes(full.Status, at.status), clip.Runes(full.Heading, at.heading)
		built.Changes = make([]changesItem, len(full.Changes))
		for index, item := range full.Changes {
			item.Title = clip.Runes(item.Title, max(at.title, min(changesTitleFloor, utf8.RuneCountInString(item.Title))))
			item.Outcome = clip.Runes(item.Outcome, at.outcome)
			if !texts {
				item.Text = ""
			}
			built.Changes[index] = item
		}
		encoded := marshalWidgetData(built)
		return encoded, len(encoded) <= widgetDataLimit
	}
	for _, texts := range []bool{true, false} {
		if encoded, ok := encode(whole, texts); ok {
			return encoded, false, true
		}
	}
	if longest := longestFit(maxTitle, func(limit int) bool {
		_, ok := encode(limits{limit, maxOutcome, maxStatus, maxHeading}, false)
		return ok
	}); longest >= 0 {
		encoded, _ := encode(limits{longest, maxOutcome, maxStatus, maxHeading}, false)
		return encoded, false, true
	}
	steps := []func(limit int) limits{
		func(limit int) limits { return limits{0, limit, maxStatus, maxHeading} },
		func(limit int) limits { return limits{0, 0, limit, maxHeading} },
		func(limit int) limits { return limits{0, 0, 0, limit} },
	}
	most := []int{maxOutcome, maxStatus, maxHeading}
	for index, step := range steps {
		longest := longestFit(most[index], func(limit int) bool {
			_, ok := encode(step(limit), false)
			return ok
		})
		if longest >= 0 {
			encoded, _ := encode(step(longest), false)
			return encoded, true, true
		}
	}
	return "", false, false
}

// A list sent with its status or heading cut is not worth drawing, so nothing is sent then.
func (c *Client) sendChangesWidget(ctx context.Context, chatID int64, shown approval.Shown, preview bool) (Message, bool, error) {
	data, shortened, fits := encodeChangesData(shown, preview)
	if !fits || shortened {
		return Message{}, false, nil
	}
	message, err := c.sendWidgetWith(ctx, chatID, changesWidget, data, shown.Caption, shown.Silent)
	return message, true, err
}

// Data already showing a shortened outcome is not modified, so it sends no second reply.
func (c *Client) editChangesWidget(ctx context.Context, chatID, messageID int64, shown approval.Shown, preview bool) error {
	data, shortened, fits := encodeChangesData(shown, preview)
	if !fits {
		data = ""
	}
	changed, err := c.editWidget(ctx, chatID, messageID, shown.Caption, data)
	var replyErr error
	if shortened && changed {
		for _, chunk := range conversation.SplitReply(shown.Text) {
			if replyErr = c.SendReply(ctx, chatID, messageID, chunk); replyErr != nil {
				break
			}
		}
	}
	if err != nil {
		return err
	}
	return replyErr
}
