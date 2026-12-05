package telegram

import (
	"net/http"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"
)

func profileHarness(t *testing.T, profile Profile) *conversationHarness {
	t.Helper()
	return newConversationHarnessWithOptions(t, newControlledRuntime(), harnessOptions{
		deps: func(_ *conversationHarness, deps *Dependencies) { deps.Profile = profile },
	})
}

func (h *conversationHarness) profileState() (map[string]string, []string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	values := make(map[string]string, len(h.profile))
	for key, value := range h.profile {
		values[key] = value
	}
	return values, slices.Clone(h.profileCalls)
}

func countSets(calls []string) int {
	count := 0
	for _, call := range calls {
		if strings.HasPrefix(call, "set") {
			count++
		}
	}
	return count
}

func TestProfileWrittenInBothLanguages(t *testing.T) {
	t.Parallel()
	h := profileHarness(t, Profile{Name: "Nova", NameRU: "Нова"})
	h.start()
	values, _ := h.profileState()
	want := map[string]string{
		"name|":                "Nova",
		"name|ru":              "Нова",
		"short_description|":   "A personal AI assistant.",
		"short_description|ru": "Личный ИИ-ассистент.",
		"description|":         "Nova is a personal AI assistant: calendar, mail, the home, trips and reminders. Only invited people can use it.",
		"description|ru":       "Нова — личный ИИ-ассистент: календарь, почта, дом, поездки и напоминания. Пользоваться могут только приглашённые.",
	}
	for key, text := range want {
		if values[key] != text {
			t.Errorf("profile %q = %q, want %q", key, values[key], text)
		}
	}
	if len(values) != len(want) {
		t.Errorf("profile holds %d values, want %d: %v", len(values), len(want), values)
	}
	for _, key := range []string{"description|", "short_description|"} {
		if !strings.Contains(values[key], "AI") {
			t.Errorf("profile %q = %q does not say AI", key, values[key])
		}
	}
	for _, key := range []string{"description|ru", "short_description|ru"} {
		if !strings.Contains(values[key], "ИИ") {
			t.Errorf("profile %q = %q does not say ИИ", key, values[key])
		}
	}
}

func TestProfileUnchangedIsNotWrittenAgain(t *testing.T) {
	t.Parallel()
	h := profileHarness(t, Profile{Name: "Nova", NameRU: "Нова"})
	h.start()
	_, first := h.profileState()
	if got := countSets(first); got != 6 {
		t.Fatalf("first start made %d set calls, want 6: %v", got, first)
	}
	if err := h.service.Shutdown(h.ctx); err != nil {
		t.Fatal(err)
	}
	if err := h.service.Start(h.ctx); err != nil {
		t.Fatal(err)
	}
	_, calls := h.profileState()
	if got := countSets(calls); got != 6 {
		t.Fatalf("second start made set calls: %v", calls[len(first):])
	}
	if len(calls) != len(first)+6 {
		t.Fatalf("second start made %d profile calls, want 6 reads: %v", len(calls)-len(first), calls[len(first):])
	}
}

func TestProfileRateLimitOnNameKeepsStarting(t *testing.T) {
	t.Parallel()
	h := profileHarness(t, Profile{Name: "Nova", NameRU: "Нова"})
	h.setNameStatus = http.StatusTooManyRequests
	h.start()
	values, calls := h.profileState()
	if _, ok := values["name|"]; ok {
		t.Fatalf("a refused name was stored: %v", values)
	}
	for _, key := range []string{"short_description|", "short_description|ru", "description|", "description|ru"} {
		if values[key] == "" {
			t.Errorf("profile %q was not written after the name failed", key)
		}
	}
	if got := strings.Count(strings.Join(calls, " "), "setMyName"); got != 2 {
		t.Errorf("setMyName was called %d times, want one try per language: %v", got, calls)
	}
	logs := h.logs.String()
	if !strings.Contains(logs, "telegram.profile.sync_failed") || !strings.Contains(logs, "field=name") {
		t.Fatalf("name failure was not logged: %s", logs)
	}
	if strings.Contains(logs, "Nova") || strings.Contains(logs, "Нова") {
		t.Fatalf("logs contain the assistant's name: %s", logs)
	}
	h.push(textUpdate(1, 101, "/status"))
	h.wantStatusReply(101, 1)
}

func TestProfileUntouchedWithoutAName(t *testing.T) {
	t.Parallel()
	h := profileHarness(t, Profile{})
	h.start()
	h.push(textUpdate(1, 101, "/status"))
	h.wantStatusReply(101, 1)
	if values, calls := h.profileState(); len(calls) != 0 || len(values) != 0 {
		t.Fatalf("profile calls without a name: %v %v", calls, values)
	}
}

func TestProfileTextsFitTelegramLimitsWithLongestName(t *testing.T) {
	t.Parallel()
	name := strings.Repeat("Ю", 32)
	for _, texts := range (Profile{Name: name, NameRU: name}).texts() {
		for field, limit := range map[string]struct {
			text string
			max  int
		}{
			"name":              {texts.name, 64},
			"short description": {texts.shortDescription, 120},
			"description":       {texts.description, 512},
		} {
			if got := utf8.RuneCountInString(limit.text); got > limit.max {
				t.Errorf("%q %s is %d characters, limit %d", texts.languageCode, field, got, limit.max)
			}
		}
	}
}
