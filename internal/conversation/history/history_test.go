package history_test

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vladar107/home-ai-assistant/internal/conversation/history"
	"github.com/vladar107/home-ai-assistant/internal/prompt"
)

const photoSession = "11111111-1111-4111-8111-000000000001"

func recordedLine(role string, minute int, blocks ...string) string {
	return fmt.Sprintf(`{"type":"message","id":"e%d","timestamp":"2026-10-25T09:%02d:00.000Z","message":{"role":%q,"content":[%s],"stopReason":"stop"}}`,
		minute, minute, role, strings.Join(blocks, ","))
}

func textBlock(text string) string { return fmt.Sprintf(`{"type":"text","text":%q}`, text) }

func imageBlock(size int) string {
	return `{"type":"image","data":"` + strings.Repeat("A", size) + `","mimeType":"image/jpeg"}`
}

func checkExchanges(t *testing.T, lines []string, title string, want map[int]history.Exchange) {
	t.Helper()
	f, reader := newDayFixture(t)
	header := fmt.Sprintf(`{"type":"session","version":3,"id":%q,"timestamp":"2026-10-25T09:00:00.000Z"}`, photoSession)
	path := filepath.Join(f.directories["alice"], "2026-10-25T09-00-00-000Z_"+photoSession+".jsonl")
	if err := os.WriteFile(path, []byte(header+"\n"+strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := reader.Title(t.Context(), "alice", photoSession); err != nil || got != title {
		t.Errorf("title = %q %v, want %q", got, err, title)
	}
	minutes := slices.Sorted(maps.Keys(want))
	var sentAt []time.Time
	for _, minute := range minutes {
		sentAt = append(sentAt, time.Date(2026, 10, 25, 9, minute, 0, 0, time.UTC))
	}
	got, err := reader.Exchanges(t.Context(), "alice", photoSession, sentAt)
	if err != nil {
		t.Fatal(err)
	}
	for index, minute := range minutes {
		if got[index] != want[minute] {
			t.Errorf("exchange at minute %d = %.200q, want %q", minute, fmt.Sprint(got[index]), fmt.Sprint(want[minute]))
		}
	}
}

func TestMessagesWithLargePhotosAreRead(t *testing.T) {
	t.Parallel()
	const large = 5 << 20
	lines := []string{
		recordedLine("user", 1, textBlock("compare these jars"), imageBlock(large), imageBlock(large), textBlock("the left one first")),
		recordedLine("assistant", 2, textBlock("The left one is older.")),
	}
	want := map[int]history.Exchange{2: {User: "compare these jars\nthe left one first", Reply: "The left one is older.", Found: true}}
	// With these the file holds more than 32 MB of photos before its last messages.
	for minute := 3; minute < 9; minute++ {
		lines = append(lines, recordedLine("user", minute, textBlock("one more"), imageBlock(large)))
	}
	lines = append(lines,
		recordedLine("user", 9, textBlock("which would you keep?")),
		recordedLine("assistant", 10, textBlock("The newer one.")))
	want[10] = history.Exchange{User: "which would you keep?", Reply: "The newer one.", Found: true}
	checkExchanges(t, lines, "compare these jars the left one first", want)
}

func TestAnEntryWithTooMuchTextIsSkippedAlone(t *testing.T) {
	t.Parallel()
	checkExchanges(t, []string{
		recordedLine("user", 1, textBlock(strings.Repeat("long ", 1<<20))),
		recordedLine("user", 2, textBlock("the short version")),
		recordedLine("assistant", 3, textBlock("Thanks.")),
	}, "the short version", map[int]history.Exchange{3: {User: "the short version", Reply: "Thanks.", Found: true}})
}

// Only an image's bytes may be left out, not a tool argument also called data or a text that quotes
// an image block.
func TestTextAroundOtherDataIsKept(t *testing.T) {
	t.Parallel()
	quoted := `what does {"type":"image","data":"abc"} mean?`
	checkExchanges(t, []string{
		recordedLine("user", 1, textBlock(quoted)),
		recordedLine("assistant", 2, textBlock("Saving it."),
			`{"type":"toolCall","id":"call-1","name":"save_note","arguments":{"data":"a \"quoted\" path C:\\","title":"note"}}`,
			textBlock("Saved.")),
	}, quoted, map[int]history.Exchange{2: {User: quoted, Reply: "Saving it.\nSaved.", Found: true}})
}

func TestOnlyTheCommentOfAForwardIsKept(t *testing.T) {
	t.Parallel()
	message := "is this worth it?\n\n" + prompt.Prepend(prompt.ForwardedAlong, "Buy now and save.\n\nToday only.") +
		"\n\n[Attached by the user]\n- photo.jpg"
	checkExchanges(t, []string{
		recordedLine("user", 1, textBlock(message)),
		recordedLine("assistant", 2, textBlock("It is an advertisement.")),
	}, "is this worth it?", map[int]history.Exchange{2: {User: "is this worth it?", Reply: "It is an advertisement.", Found: true}})
}
