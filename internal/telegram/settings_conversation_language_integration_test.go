package telegram

import (
	"strings"
	"testing"

	"github.com/vladar107/home-ai-assistant/internal/locale"
	"github.com/vladar107/home-ai-assistant/internal/locale/localetest"
)

// languagePage opens alice's Language page from /settings and returns its text.
func (h *conversationHarness) languagePage(updateID int64, title string) editedMessage {
	h.t.Helper()
	messageID := settingsMessageID(updateID)
	h.push(textUpdate(updateID, 101, "/settings"))
	h.nextMessage()
	h.push(callbackUpdate(updateID+1, 101, messageID, "nav:language"))
	h.wantAnswer(updateID + 1)
	page := h.nextEdit()
	if !strings.HasPrefix(page.text, title) {
		h.t.Fatalf("language page = %q, want it to start with %q", page.text, title)
	}
	return page
}

// pressLanguage presses a Language button and returns the redrawn page.
func (h *conversationHarness) pressLanguage(updateID, messageID int64, choice string) editedMessage {
	h.t.Helper()
	h.push(callbackUpdate(updateID, 101, messageID, "language:"+choice))
	h.wantAnswer(updateID)
	return h.nextEdit()
}

// A user who chose Russian, in a conversation set to English, sees the Language page in English
// with both lines; pressing English redraws it in English, and pressing Russian redraws it in
// Russian. Each press sets the conversation, and the setting line reads the choice.
func TestLanguagePressSetsTheConversationAndRedrawsInIt(t *testing.T) {
	t.Parallel()
	runtime := newControlledRuntime()
	h := newConversationHarnessWithOptions(t, runtime, harnessOptions{languages: true})
	h.provision("alice", "account-alice")
	h.start()
	h.chooseRussian("alice")
	h.openConversation(runtime, 1)
	h.setLaneLanguage("en")

	page := h.languagePage(2, "Settings › Language\n\n")
	if !strings.Contains(page.text, "Setting: Russian.") || !strings.Contains(page.text, "This conversation: English.") {
		t.Fatalf("language page = %q, want the Russian setting and the English conversation", page.text)
	}
	messageID := settingsMessageID(2)

	english := h.pressLanguage(4, messageID, "en")
	if !strings.HasPrefix(english.text, "Settings › Language\n\nSetting: English.") || !strings.Contains(english.text, "This conversation: English.") || cyrillic.MatchString(english.text) {
		t.Fatalf("page after pressing English = %q", english.text)
	}
	if held := h.laneLanguage(); held.Tag != "en" || held.Fixed != locale.English {
		t.Fatalf("conversation after English = %+v", held)
	}

	russian := h.pressLanguage(5, messageID, "ru")
	if !strings.HasPrefix(russian.text, "Настройки › Язык\n\nНастройка: русский.") || !strings.Contains(russian.text, "Этот разговор: русский.") || len(localetest.Latin(russian.text)) != 0 {
		t.Fatalf("page after pressing Russian = %q", russian.text)
	}
	if held := h.laneLanguage(); held.Tag != "ru" || held.Fixed != locale.Russian {
		t.Fatalf("conversation after Russian = %+v", held)
	}
	if language, found, err := h.store.LoadLanguage(h.ctx, "alice"); err != nil || !found || language != locale.Russian {
		t.Fatalf("stored language = %v %v %v", language, found, err)
	}
}

// A tab without a conversation only changes the choice; the page then names the choice for the
// conversation to come, and the next conversation starts from it.
func TestLanguagePressWithoutAConversationOnlyChangesTheChoice(t *testing.T) {
	t.Parallel()
	runtime := newControlledRuntime()
	h := newConversationHarnessWithOptions(t, runtime, harnessOptions{languages: true})
	h.provision("alice", "account-alice")
	h.start()

	h.languagePage(1, "Settings › Language\n\n")
	russian := h.pressLanguage(3, settingsMessageID(1), "ru")
	if !strings.HasPrefix(russian.text, "Настройки › Язык\n\nНастройка: русский.") || !strings.Contains(russian.text, "Этот разговор: русский.") {
		t.Fatalf("page after pressing Russian = %q", russian.text)
	}
	h.openConversation(runtime, 4)
	if started := h.laneLanguage(); started.Tag != "ru" || started.Fixed != locale.Russian {
		t.Fatalf("the first conversation = %+v, want the Russian choice", started)
	}
}

// Both lines are written in both languages, and a conversation in a language the catalog does not
// have shows its tag while the page keeps its last English or Russian.
func TestLanguagePageShowsTheSettingAndTheConversationInBothLanguages(t *testing.T) {
	t.Parallel()
	runtime := newControlledRuntime()
	h := newConversationHarnessWithOptions(t, runtime, harnessOptions{languages: true})
	h.provision("alice", "account-alice")
	h.start()
	h.chooseRussian("alice")
	h.openConversation(runtime, 1)

	if page := h.languagePage(2, "Настройки › Язык\n\n"); !strings.Contains(page.text, "Настройка: русский.") || !strings.Contains(page.text, "Этот разговор: русский.") {
		t.Fatalf("Russian page = %q", page.text)
	}
	h.setLaneLanguage("en")
	if page := h.languagePage(4, "Settings › Language\n\n"); !strings.Contains(page.text, "Setting: Russian.") || !strings.Contains(page.text, "This conversation: English.") {
		t.Fatalf("English page = %q", page.text)
	}
	h.setLaneLanguage("nl")
	if page := h.languagePage(6, "Settings › Language\n\n"); !strings.Contains(page.text, "This conversation: nl.") {
		t.Fatalf("page of an nl conversation = %q", page.text)
	}

	h.push(textUpdate(8, 101, "/settings"))
	if overview := h.nextMessage(); !strings.HasPrefix(overview.text, localetest.English(SettingsTitle)+"\n\nLanguage: Russian\n") {
		t.Fatalf("overview = %q, want the saved choice", overview.text)
	}
}

// /new answers in the language of the conversation it closes, and the next conversation starts
// from the choice.
func TestNewAnswersInTheClosingConversationsLanguage(t *testing.T) {
	t.Parallel()
	runtime := newControlledRuntime()
	h := newConversationHarnessWithOptions(t, runtime, harnessOptions{languages: true})
	h.provision("alice", "account-alice")
	h.start()
	h.chooseRussian("alice")
	h.openConversation(runtime, 1)
	h.setLaneLanguage("en")

	h.push(textUpdate(2, 101, "/new"))
	h.wantReply(101, 2, localetest.English(NewSessionReply))
	h.openConversation(runtime, 3)
	if next := h.laneLanguage(); next.Tag != "ru" || next.Fixed != locale.Russian {
		t.Fatalf("the conversation after /new = %+v, want the Russian choice", next)
	}
}
