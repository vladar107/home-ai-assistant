package telegram

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/vladar107/home-ai-assistant/internal/locale"
	"github.com/vladar107/home-ai-assistant/internal/locale/localetest"
	"github.com/vladar107/home-ai-assistant/internal/memory"
	"github.com/vladar107/home-ai-assistant/internal/parcel"
	"github.com/vladar107/home-ai-assistant/internal/personal"
	"github.com/vladar107/home-ai-assistant/internal/testutil/chatgptsim"
)

const (
	// personalPhone is in a range kept for fiction; personalPhoneNational is the same number
	// written without the country code.
	personalPhone         = "+44 20 7946 0958"
	personalPhoneNational = "020 7946 0958"
	personalEmail         = "Jane.Doe@example.com"
	personalAddress       = "Jane Example\nSamplestraat 12 B\n1234 ab Westfield"
)

func personalPage() string { return "accounts." + personalSectionPrefix }

func personalSaved(kind personal.Kind, masked string) string {
	return personalTexts[kind].saved.FormatIn(locale.English, masked)
}

func personalInvalid(hint locale.Text) string {
	return localetest.English(hint) + " " + localetest.English(personalRetry)
}

func personalAskText(kind personal.Kind) string {
	return personalTexts[kind].ask.FormatIn(locale.English, 10)
}

// setPersonal presses the detail's Set button on the open settings message and sends text as the
// next message, expecting it deleted.
func (h *conversationHarness) setPersonal(pressID, userID, settingsID int64, kind personal.Kind, text string) {
	h.t.Helper()
	h.press(pressID, userID, settingsID, personalCallback(personalSetVerb, kind))
	h.wantMessage(userID, personalAskText(kind))
	h.push(textUpdate(pressID+1, userID, text))
	h.wantDeleted(userID, pressID+1)
}

// A detail sent after its Set button is stored, deleted from the chat and answered masked, and no
// model run starts for it; the next ordinary message is a turn of its own. The page shows each
// detail masked, never whole, and another user's page shows nothing of them.
func TestPersonalDetailsAreSetThroughSettingsWithoutTheModel(t *testing.T) {
	t.Parallel()
	runtime := newControlledRuntime()
	h := newConversationHarness(t, runtime)
	h.provision("alice", "acct-alice")
	h.provision("bob", "acct-bob")
	h.start()

	h.requestSettings(1, 101)
	page := h.openSettingsPage(2, 101, settingsMessageID(1), personalPage())
	for _, want := range []string{localetest.English(personalLine), "Email: not set", "Phone: not set", "Address: not set"} {
		if !strings.Contains(page.text, want) {
			t.Fatalf("empty page = %q, want %q", page.text, want)
		}
	}
	if data := buttonData(page.keyboard); !slices.Equal(data, []string{"personal:set-email", "personal:set-phone", "personal:set-address", "nav:root"}) {
		t.Fatalf("empty page buttons = %v", data)
	}

	h.setPersonal(3, 101, settingsMessageID(1), personal.Phone, personalPhone)
	h.wantMessage(101, personalSaved(personal.Phone, "•••58"))
	h.setPersonal(5, 101, settingsMessageID(1), personal.Email, personalEmail)
	h.wantMessage(101, personalSaved(personal.Email, "j•••@example.com"))
	h.setPersonal(7, 101, settingsMessageID(1), personal.Address, personalAddress)
	h.wantMessage(101, personalSaved(personal.Address, "S•••, 1234 ••"))
	h.assertNothingReachedTheModel(runtime, 9)

	details, err := h.store.PersonalDetails(h.ctx, "alice")
	if err != nil {
		t.Fatal(err)
	}
	wantAddress := personal.PostalAddress{Text: personalAddress, Street: "Samplestraat", HouseNumber: "12", Addition: "B", Postcode: "1234AB"}
	if details.Email != "jane.doe@example.com" || details.Phone != "+442079460958" || details.Address != wantAddress {
		t.Fatalf("saved details = %+v", details)
	}

	if message := h.askTurn(runtime, 9, 101, "what is on today?"); message != "what is on today?" {
		t.Fatalf("the turn after the intake got %q", message)
	}

	page = h.openSettingsPage(10, 101, settingsMessageID(1), personalPage())
	for _, want := range []string{"Email: j•••@example.com", "Phone: •••58", "Address: S•••, 1234 ••"} {
		if !strings.Contains(page.text, want) {
			t.Fatalf("page = %q, want %q", page.text, want)
		}
	}
	for _, whole := range []string{"jane", "doe", "7946", "0958", "Samplestraat", "Westfield", "AB"} {
		if strings.Contains(page.text, whole) {
			t.Fatalf("page shows %q of a saved value: %q", whole, page.text)
		}
	}
	if data := buttonData(page.keyboard); !slices.Equal(data, []string{
		"personal:set-email", "personal:clear-email", "personal:set-phone", "personal:clear-phone", "personal:set-address", "personal:clear-address", "nav:root",
	}) {
		t.Fatalf("page buttons = %v", data)
	}
	overview := h.requestSettings(11, 101)
	if !strings.Contains(overview.text, "Accounts: Personal details 3 of 3 saved") {
		t.Fatalf("overview = %q", overview.text)
	}

	h.requestSettings(12, 202)
	bob := h.openSettingsPage(13, 202, settingsMessageID(12), personalPage())
	if !strings.Contains(bob.text, "Email: not set\nPhone: not set\nAddress: not set") || strings.Contains(bob.text, "•") {
		t.Fatalf("bob's page = %q", bob.text)
	}
	if logs := h.logs.String(); strings.Contains(logs, "7946") || strings.Contains(strings.ToLower(logs), "jane") || strings.Contains(logs, "Samplestraat") ||
		!strings.Contains(logs, "reason=personal_detail_saved") {
		t.Fatalf("logs hold a saved value or miss the intake: %s", logs)
	}
}

// Clear removes the detail, and the page offers Set for it again.
// Clear removes the detail, and the page offers Set for it again. An email whose local part is
// shorter than three characters shows none of it.
func TestPersonalDetailIsCleared(t *testing.T) {
	t.Parallel()
	runtime := newControlledRuntime()
	h := newConversationHarness(t, runtime)
	h.provision("alice", "acct-alice")
	h.start()
	if err := h.store.SetPersonalDetail(h.ctx, "alice", personal.Phone, personalPhone); err != nil {
		t.Fatal(err)
	}
	if err := h.store.SetPersonalDetail(h.ctx, "alice", personal.Email, "jo@example.com"); err != nil {
		t.Fatal(err)
	}

	h.requestSettings(1, 101)
	h.openSettingsPage(2, 101, settingsMessageID(1), personalPage())
	cleared := h.press(3, 101, settingsMessageID(1), personalCallback(personalClearVerb, personal.Phone))
	if !strings.Contains(cleared.text, "Phone: not set") || !strings.Contains(cleared.text, "Email: •••@example.com") || !strings.HasSuffix(cleared.text, localetest.English(personalTexts[personal.Phone].cleared)) {
		t.Fatalf("page after clear = %q", cleared.text)
	}
	if data := buttonData(cleared.keyboard); !slices.Equal(data, []string{"personal:set-email", "personal:clear-email", "personal:set-phone", "personal:set-address", "nav:root"}) {
		t.Fatalf("buttons after clear = %v", data)
	}
	details, err := h.store.PersonalDetails(h.ctx, "alice")
	if err != nil {
		t.Fatal(err)
	}
	if details.Phone != "" || details.Email != "jo@example.com" {
		t.Fatalf("details after clearing the phone = %+v", details)
	}

	// A stale Clear changes nothing and says nothing.
	again := h.press(4, 101, settingsMessageID(1), personalCallback(personalClearVerb, personal.Phone))
	if strings.HasSuffix(again.text, localetest.English(personalTexts[personal.Phone].cleared)) {
		t.Fatalf("a stale clear = %q", again.text)
	}
}

// Text that is not a valid detail is deleted and refused with a hint that names the problem, and the
// saved value stays. The intake keeps waiting until a command ends it, after which the next message
// is an ordinary turn.
func TestPersonalDetailRefusesInvalidInputWithAHint(t *testing.T) {
	t.Parallel()
	runtime := newControlledRuntime()
	h := newConversationHarness(t, runtime)
	h.provision("alice", "acct-alice")
	h.start()
	if err := h.store.SetPersonalDetail(h.ctx, "alice", personal.Email, personalEmail); err != nil {
		t.Fatal(err)
	}

	h.requestSettings(1, 101)
	h.openSettingsPage(2, 101, settingsMessageID(1), personalPage())
	cases := []struct {
		kind personal.Kind
		text string
		want string
	}{
		{personal.Email, "jane at example dot com", personalInvalid(personalHints[0].hint)},
		{personal.Email, "Jane <jane@example.com>", personalInvalid(personalHints[0].hint)},
		{personal.Phone, personalPhoneNational, personalInvalid(personalHints[1].hint)},
		{personal.Phone, "call me later", personalInvalid(personalHints[2].hint)},
		{personal.Address, "Samplestraat 12B, Westfield", personalInvalid(personalHints[3].hint)},
		{personal.Address, "Samplestraat\n1234 AB Westfield", personalInvalid(personalHints[4].hint)},
	}
	for index, test := range cases {
		pressID := int64(3 + 2*index)
		h.setPersonal(pressID, 101, settingsMessageID(1), test.kind, test.text)
		h.wantMessage(101, test.want)
	}
	next := int64(3 + 2*len(cases))
	h.push(textUpdate(next, 101, "never mind"))
	h.wantDeleted(101, next)
	h.wantMessage(101, personalInvalid(personalHints[3].hint))
	h.assertNothingReachedTheModel(runtime, next+1)
	h.requestSettings(next+1, 101)
	if message := h.askTurn(runtime, next+2, 101, "never mind"); message != "never mind" {
		t.Fatalf("the turn after a refused detail got %q", message)
	}
	details, err := h.store.PersonalDetails(h.ctx, "alice")
	if err != nil {
		t.Fatal(err)
	}
	if details.Email != "jane.doe@example.com" || details.Phone != "" || details.Address.Text != "" {
		t.Fatalf("details after refused input = %+v", details)
	}
	if want := "The phone number needs its country code"; !strings.HasPrefix(cases[2].want, want) {
		t.Fatalf("the country code hint = %q", cases[2].want)
	}
}

// After invalid input the intake keeps waiting, so the corrected detail sent next is saved and
// deleted like the first, and neither reaches the model.
func TestPersonalDetailIntakeTakesTheCorrectionAfterInvalidInput(t *testing.T) {
	t.Parallel()
	runtime := newControlledRuntime()
	h := newConversationHarness(t, runtime)
	h.provision("alice", "acct-alice")
	h.start()

	h.requestSettings(1, 101)
	h.openSettingsPage(2, 101, settingsMessageID(1), personalPage())
	h.setPersonal(3, 101, settingsMessageID(1), personal.Phone, personalPhoneNational)
	h.wantMessage(101, personalInvalid(personalHints[1].hint))
	h.push(textUpdate(5, 101, personalPhone))
	h.wantDeleted(101, 5)
	h.wantMessage(101, personalSaved(personal.Phone, "•••58"))
	h.assertNothingReachedTheModel(runtime, 6)
	if details, err := h.store.PersonalDetails(h.ctx, "alice"); err != nil || details.Phone != "+442079460958" {
		t.Fatalf("details = %+v, %v", details, err)
	}
	if message := h.askTurn(runtime, 6, 101, "thanks"); message != "thanks" {
		t.Fatalf("the turn after the saved detail got %q", message)
	}
}

// When the message cannot be deleted, the detail is still saved and the reply asks the user to
// delete it themselves.
func TestPersonalDetailThatCannotBeDeletedIsLeftToTheUser(t *testing.T) {
	t.Parallel()
	runtime := newControlledRuntime()
	h := newConversationHarness(t, runtime)
	h.provision("alice", "acct-alice")
	h.start()

	h.requestSettings(1, 101)
	h.openSettingsPage(2, 101, settingsMessageID(1), personalPage())
	h.mu.Lock()
	h.deleteStatus = 400
	h.mu.Unlock()
	h.setPersonal(3, 101, settingsMessageID(1), personal.Phone, personalPhone)
	h.wantMessage(101, personalSaved(personal.Phone, "•••58")+" "+localetest.English(DeleteFailedLine))
	h.assertNothingReachedTheModel(runtime, 5)
	if details, err := h.store.PersonalDetails(h.ctx, "alice"); err != nil || details.Phone != "+442079460958" {
		t.Fatalf("details = %+v, %v", details, err)
	}
}

// A card number sent while the intake waits is caught by the card guard first, and the intake
// still takes the next message.
func TestCardGuardRunsBeforeThePersonalDetailIntake(t *testing.T) {
	t.Parallel()
	runtime := newControlledRuntime()
	h := newConversationHarness(t, runtime)
	h.provision("alice", "acct-alice")
	h.start()

	h.requestSettings(1, 101)
	h.openSettingsPage(2, 101, settingsMessageID(1), personalPage())
	h.setPersonal(3, 101, settingsMessageID(1), personal.Phone, "4111 1111 1111 1111")
	h.wantMessage(101, cardGuardReply(""))
	h.push(textUpdate(5, 101, personalPhone))
	h.wantDeleted(101, 5)
	h.wantMessage(101, personalSaved(personal.Phone, "•••58"))
	h.assertNothingReachedTheModel(runtime, 6)
}

// After a detail is saved, the reply points to /memory when a memory entry or a procedure already
// holds it in another format, and says nothing of memory when none does.
func TestPersonalDetailWarnsWhenMemoryHoldsIt(t *testing.T) {
	t.Parallel()
	runtime := newControlledRuntime()
	h := newConversationHarness(t, runtime)
	h.provision("alice", "acct-alice")
	h.provision("bob", "acct-bob")
	h.start()
	h.seedMemory("alice", "aaaaaaa1", memory.KindFact, "Alice's mobile is "+personalPhoneNational+".")
	h.seedMemory("bob", "bbbbbbb1", memory.KindFact, "Bob's mail is jane.doe@EXAMPLE.com.")
	h.seedProcedure("alice", "ppppppp1", "Book the dentist", "Mail the clinic and give 020 7946 0958 as the number.")
	h.seedProcedure("bob", "ppppppp2", "Order groceries", "Deliver to Samplestraat 12B, 1234 AB.")

	h.requestSettings(1, 101)
	h.openSettingsPage(2, 101, settingsMessageID(1), personalPage())
	h.setPersonal(3, 101, settingsMessageID(1), personal.Phone, personalPhone)
	h.wantMessage(101, personalSaved(personal.Phone, "•••58")+" "+localetest.English(personalInMemory))
	h.setPersonal(5, 101, settingsMessageID(1), personal.Email, personalEmail)
	h.wantMessage(101, personalSaved(personal.Email, "j•••@example.com"))
	h.setPersonal(7, 101, settingsMessageID(1), personal.Address, personalAddress)
	h.wantMessage(101, personalSaved(personal.Address, "S•••, 1234 ••"))

	h.requestSettings(9, 202)
	h.openSettingsPage(10, 202, settingsMessageID(9), personalPage())
	h.setPersonal(11, 202, settingsMessageID(9), personal.Address, personalAddress)
	h.wantMessage(202, personalSaved(personal.Address, "S•••, 1234 ••")+" "+localetest.English(personalInMemory))
	h.assertNothingReachedTheModel(runtime, 13)
	if entries, err := h.store.ListMemory(h.ctx, "alice"); err != nil || len(entries) != 1 {
		t.Fatalf("alice's memory = %+v, %v; the page must not edit it", entries, err)
	}
}

// Through the real Pi adapter, the message holding the detail never becomes part of a run: the
// next turn's fixture sees only the next message, the session files hold no trace of the value,
// and app_help tells the model only whether a detail is set.
func TestPersonalDetailNeverReachesTheFixture(t *testing.T) {
	t.Parallel()
	h, profiles := newHistoryHarness(t)

	h.requestSettings(1, 101)
	h.openSettingsPage(2, 101, settingsMessageID(1), personalPage())
	h.setPersonal(3, 101, settingsMessageID(1), personal.Phone, personalPhone)
	h.wantMessage(101, personalSaved(personal.Phone, "•••58"))

	h.talk(5, 101, `fixture:relay app_help {"topic":"personal_details"}`)
	report := h.lastReport(profiles)
	if !strings.HasPrefix(report.Message, "fixture:relay app_help") {
		t.Fatalf("the fixture's message = %q", report.Message)
	}
	help := report.Results[0].Text
	if report.Results[0].IsError || !strings.Contains(help, "Phone: set") || !strings.Contains(help, "Email: not set") || strings.Contains(help, "•") ||
		!strings.Contains(help, "Pressing Set email sends: "+personalAskText(personal.Email)) {
		t.Fatalf("app_help = %q", help)
	}
	_, runtimeID := h.activeSession("alice")
	if _, files := sessionFiles(t, profiles, "alice", runtimeID); strings.Contains(files, "7946") || strings.Contains(files, "my-phone") {
		t.Fatalf("the session files hold the detail:\n%s", files)
	}
}

// When the reply to a taken message fails with a temporary error, the update is retried: the retry
// finds the intake closed but is consumed again, deleted and answered, and no model run starts.
func TestRetriedPersonalDetailNeverReachesTheModel(t *testing.T) {
	t.Parallel()
	runtime := newControlledRuntime()
	h := newConversationHarness(t, runtime)
	h.provision("alice", "acct-alice")
	h.start()

	h.requestSettings(1, 101)
	h.openSettingsPage(2, 101, settingsMessageID(1), personalPage())
	for _, test := range []struct {
		pressID int64
		kind    personal.Kind
		text    string
		reply   string
	}{
		{3, personal.Phone, personalPhone, personalSaved(personal.Phone, "•••58")},
		{5, personal.Address, "Samplestraat 12B, Westfield", personalInvalid(personalHints[3].hint)},
	} {
		h.press(test.pressID, 101, settingsMessageID(1), personalCallback(personalSetVerb, test.kind))
		h.wantMessage(101, personalAskText(test.kind))
		h.mu.Lock()
		h.sendStatuses = []int{http.StatusInternalServerError}
		h.mu.Unlock()
		h.push(textUpdate(test.pressID+1, 101, test.text))
		h.wantDeleted(101, test.pressID+1)
		if failed := h.nextMessage(); failed.status != http.StatusInternalServerError || failed.text != test.reply {
			t.Fatalf("first reply = %+v", failed)
		}
		// Telegram hands the uncommitted update out again.
		h.push(textUpdate(test.pressID+1, 101, test.text))
		h.wantDeleted(101, test.pressID+1)
		h.wantMessage(101, test.reply)
	}
	h.assertNothingReachedTheModel(runtime, 7)
}

// The answer to a taken detail is replayed only for a retry of its update. Once another message
// arrives, the same text sent again is an ordinary message, which the guard deletes with its own
// reply rather than the stale "saved" answer.
func TestReplayOfATakenDetailEndsWithTheNextMessage(t *testing.T) {
	t.Parallel()
	runtime := newControlledRuntime()
	h := newConversationHarness(t, runtime)
	h.provision("alice", "acct-alice")
	h.start()

	h.requestSettings(1, 101)
	h.openSettingsPage(2, 101, settingsMessageID(1), personalPage())
	h.setPersonal(3, 101, settingsMessageID(1), personal.Phone, personalPhone)
	h.wantMessage(101, personalSaved(personal.Phone, "•••58"))
	h.push(textUpdate(5, 101, personalPhone))
	h.wantDeleted(101, 5)
	h.wantMessage(101, personalSaved(personal.Phone, "•••58"))
	if message := h.askTurn(runtime, 6, 101, "what is on today?"); message != "what is on today?" {
		t.Fatalf("the turn after the intake got %q", message)
	}
	h.push(textUpdate(7, 101, personalPhone))
	h.wantDeleted(101, 7)
	h.wantMessage(101, localetest.English(personalGuard))
	h.assertNothingReachedTheModel(runtime, 8)
}

// Clear ends the replay of a taken detail: the same text sent next is not deleted with a Saved reply
// for a detail no longer saved, but goes on as an ordinary turn.
func TestClearEndsTheReplayOfATakenDetail(t *testing.T) {
	t.Parallel()
	runtime := newControlledRuntime()
	h := newConversationHarness(t, runtime)
	h.provision("alice", "acct-alice")
	h.start()

	h.requestSettings(1, 101)
	h.openSettingsPage(2, 101, settingsMessageID(1), personalPage())
	h.setPersonal(3, 101, settingsMessageID(1), personal.Phone, personalPhone)
	h.wantMessage(101, personalSaved(personal.Phone, "•••58"))
	cleared := h.press(5, 101, settingsMessageID(1), personalCallback(personalClearVerb, personal.Phone))
	if !strings.HasSuffix(cleared.text, localetest.English(personalTexts[personal.Phone].cleared)) {
		t.Fatalf("page after clear = %q", cleared.text)
	}
	if message := h.askTurn(runtime, 6, 101, personalPhone); message != personalPhone {
		t.Fatalf("the message after Clear reached the model as %q", message)
	}
	details, err := h.store.PersonalDetails(h.ctx, "alice")
	if err != nil {
		t.Fatal(err)
	}
	if details.Phone != "" {
		t.Fatalf("details after Clear = %+v", details)
	}
}

// A message that is only a saved detail, in any format, is deleted and kept from the model; a
// sentence holding it still reaches the model.
func TestMessageThatIsOnlyASavedDetailIsDeleted(t *testing.T) {
	t.Parallel()
	runtime := newControlledRuntime()
	h := newConversationHarness(t, runtime)
	h.provision("alice", "acct-alice")
	h.start()
	for kind, value := range map[personal.Kind]string{personal.Phone: personalPhone, personal.Email: personalEmail, personal.Address: personalAddress} {
		if err := h.store.SetPersonalDetail(h.ctx, "alice", kind, value); err != nil {
			t.Fatal(err)
		}
	}
	for index, text := range []string{personalPhone, " " + personalPhoneNational + "\n", "JANE.DOE@example.com", "jane example\nsamplestraat 12 b\n1234 AB  westfield"} {
		updateID := int64(index + 1)
		h.push(textUpdate(updateID, 101, text))
		h.wantDeleted(101, updateID)
		h.wantMessage(101, localetest.English(personalGuard))
	}
	h.assertNothingReachedTheModel(runtime, 5)
	if message := h.askTurn(runtime, 5, 101, "call me on "+personalPhone); !strings.HasPrefix(message, "call me on ") {
		t.Fatalf("the sentence reached the model as %q", message)
	}
}

// A voice message while the intake waits is deleted untranscribed and starts no turn; the intake
// still takes the text after it.
func TestVoiceMessageIsRefusedWhileAPersonalDetailIsAwaited(t *testing.T) {
	t.Parallel()
	chatSim := chatgptsim.New(t)
	runtime := newControlledRuntime()
	h := newConversationHarnessWithOptions(t, runtime, harnessOptions{chatGPT: chatSim})
	h.provision("alice", "acct-alice")
	h.start()
	chatSim.SetTranscript("plus four four, two zero, seven nine four six")

	h.requestSettings(1, 101)
	h.openSettingsPage(2, 101, settingsMessageID(1), personalPage())
	h.press(3, 101, settingsMessageID(1), personalCallback(personalSetVerb, personal.Phone))
	h.wantMessage(101, personalAskText(personal.Phone))
	h.addFile("voice-1", "voice/file_1.oga", []byte("OggS a spoken number"))
	h.push(voiceUpdate(4, 101))
	h.wantDeleted(101, 4)
	h.wantMessage(101, localetest.English(personalVoice))
	h.push(textUpdate(5, 101, personalPhone))
	h.wantDeleted(101, 5)
	h.wantMessage(101, personalSaved(personal.Phone, "•••58"))
	h.assertNothingReachedTheModel(runtime, 6)
	if requests := chatSim.Requests(); len(requests) != 0 {
		t.Fatalf("the voice message was transcribed: %+v", requests)
	}
}

// The newest Set press wins: a detail sent after Set postcode and then Set phone is saved as the
// phone and deleted, and a postcode sent after Set email and then Set postcode goes to Parcels.
func TestNewestIntakePressWins(t *testing.T) {
	t.Parallel()
	r := newParcelRig(t, false)
	if err := r.switches.SetEnabled(r.ctx, "alice", parcel.Switch, true); err != nil {
		t.Fatal(err)
	}
	settings := r.requestSettings(1, 101)
	r.parcelsPage(2, settings)
	r.press(3, 101, settings.messageID, "parcels:postcode")
	r.nextMessage()
	r.openSettingsPage(4, 101, settings.messageID, personalPage())
	r.press(5, 101, settings.messageID, personalCallback(personalSetVerb, personal.Phone))
	r.wantMessage(101, personalAskText(personal.Phone))
	r.push(textUpdate(6, 101, personalPhone))
	r.wantDeleted(101, 6)
	r.wantMessage(101, personalSaved(personal.Phone, "•••58"))
	if saved, err := r.store.LoadSettings(r.ctx, "alice"); err != nil || saved.Postcode != "" {
		t.Fatalf("parcels settings = %+v, %v", saved, err)
	}

	r.press(7, 101, settings.messageID, personalCallback(personalSetVerb, personal.Email))
	r.wantMessage(101, personalAskText(personal.Email))
	r.parcelsPage(8, settings)
	r.press(9, 101, settings.messageID, "parcels:postcode")
	r.nextMessage()
	r.push(textUpdate(10, 101, "1234 AB"))
	r.wantMessage(101, localetest.English(parcelsPostcodeSaved))
	if saved, err := r.store.LoadSettings(r.ctx, "alice"); err != nil || saved.Postcode != "1234 AB" {
		t.Fatalf("parcels settings = %+v, %v", saved, err)
	}
	if details, err := r.store.PersonalDetails(r.ctx, "alice"); err != nil || details.Email != "" {
		t.Fatalf("details = %+v, %v", details, err)
	}
	r.assertNothingReachedTheModel(r.runtime, 11)
}
