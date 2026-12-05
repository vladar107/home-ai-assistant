package telegram

import (
	"strings"
	"testing"

	"github.com/vladar107/home-ai-assistant/internal/locale/localetest"
	"github.com/vladar107/home-ai-assistant/internal/testutil/chatgptsim"
	"github.com/vladar107/home-ai-assistant/internal/testutil/googlesim"
)

// cardGuardReply is the guard's answer quoting the rest of the message, or only the refusal when
// nothing but the card number was sent.
func cardGuardReply(masked string) string {
	if masked == "" {
		return localetest.English(CardGuardReply)
	}
	return localetest.English(CardGuardReply) + "\n\n" + localetest.English(cardGuardQuote) + "\n\n" + masked
}

func editedTextUpdate(id, userID int64, text string) Update {
	update := textUpdate(id, userID, text)
	update.EditedMessage, update.Message = update.Message, nil
	return update
}

// A message holding a network test card number in any usual written form is deleted before any
// model run, and the reply quotes the rest of it with the number masked, so the user can resend it.
func TestCardNumberIsDeletedBeforeTheModel(t *testing.T) {
	t.Parallel()
	runtime := newControlledRuntime()
	h := newConversationHarness(t, runtime)
	h.provision("alice", "acct-alice")
	h.start()

	cases := []struct{ text, masked string }{
		{"Pay with 4111111111111111 please", "Pay with •••• 1111 please"},
		{"Pay with 4111 1111 1111 1111 please", "Pay with •••• 1111 please"},
		{"card 5555-5555-5555-4444, thanks", "card •••• 4444, thanks"},
		{"card 5555 5555 5555 4444", "card •••• 4444"},
		{"series two 2223 0031 2200 3222", "series two •••• 3222"},
		{"amex 378282246310005", "amex •••• 0005"},
		{"amex 3782 822463 10005", "amex •••• 0005"},
		{"amex 3782-822463-10005", "amex •••• 0005"},
		{"short visa 4222 2222 2222 2", "short visa •••• 2222"},
		{"long visa 4111111111111111110", "long visa •••• 1110"},
		{"long visa 4111 1111 1111 1111 110", "long visa •••• 1110"},
		{"use 4111 1111 1111 1111 12/27", "use •••• 1111 ••/••"},
		{"4111111111111111 12/27 123, thanks", "•••• 1111 ••/•• •••, thanks"},
		{"expires 4111 1111 1111 1111 1225 soon", "expires •••• 1111 •••• soon"},
		{"expires 4111-1111-1111-1111-1225 soon", "expires •••• 1111-•••• soon"},
		{"amex 3782 822463 10005 1234", "amex •••• 0005 ••••"},
		{"card 4111\u00a01111\u00a01111\u00a01111 ok", "card •••• 1111 ok"},
		{"amex 3782\u202f822463\u202f10005", "amex •••• 0005"},
		{"mir 2201382000000013", "mir •••• 0013"},
		{"mir 2201 3820 0000 0013", "mir •••• 0013"},
		{"4111 1111 1111 1111 1225", ""},
		{"4111111111111111, 5555-5555-5555-4444", "•••• 1111, •••• 4444"},
		{"4111111111111111 5555 5555 5555 4444", ""},
		{"old (4111111111111111) and new: 5555 5555 5555 4444", "old (•••• 1111) and new: •••• 4444"},
		{"4111111111111111", ""},
	}
	for index, test := range cases {
		updateID := int64(index + 1)
		h.push(textUpdate(updateID, 101, test.text))
		h.wantDeleted(101, updateID)
		h.wantMessage(101, cardGuardReply(test.masked))
	}
	h.assertNothingReachedTheModel(runtime, int64(len(cases)+1))
	if logs := h.logs.String(); strings.Contains(logs, "4111") || strings.Contains(logs, "5555") || !strings.Contains(logs, "reason=card_number_guard") {
		t.Fatalf("logs hold a card number or miss the guard's reason: %s", logs)
	}
}

// An edited message, a caption and a voice transcript are guarded like a message.
func TestCardNumberIsGuardedInEditsCaptionsAndTranscripts(t *testing.T) {
	t.Parallel()
	chatSim := chatgptsim.New(t)
	runtime := newControlledRuntime()
	h := newConversationHarnessWithOptions(t, runtime, harnessOptions{chatGPT: chatSim})
	h.provision("alice", "acct-alice")
	h.start()

	h.push(editedTextUpdate(1, 101, "booking for two, card 4111-1111-1111-1111"))
	h.wantDeleted(101, 1)
	h.wantMessage(101, cardGuardReply("booking for two, card •••• 1111"))

	picture := []byte("\xff\xd8\xff\xe0 a card photo")
	h.addFile("photo-1", "photos/file_1.jpg", picture)
	h.push(photoUpdate(2, 101, "this one: 378282246310005", "photo-1", int64(len(picture))))
	h.wantDeleted(101, 2)
	h.wantMessage(101, cardGuardReply("this one: •••• 0005"))

	h.addFile("voice-1", "voice/file_1.oga", []byte("OggS a spoken card"))
	chatSim.SetTranscript("my card is 5555 5555 5555 4444 for the hotel")
	h.push(voiceUpdate(3, 101))
	h.wantDeleted(101, 3)
	h.wantMessage(101, cardGuardReply("my card is •••• 4444 for the hotel"))

	chatSim.SetTranscript("about the trip")
	captioned := voiceUpdate(4, 101)
	captioned.Message.Caption = "4222 2222 2222 2"
	h.push(captioned)
	h.wantDeleted(101, 4)
	h.wantMessage(101, cardGuardReply(""))

	// Any other edit is ignored as before, and the next message is an ordinary turn.
	h.push(editedTextUpdate(5, 101, "order 123-4567890-1234567"))
	h.assertNothingReachedTheModel(runtime, 6)
	if message := h.askTurn(runtime, 6, 101, "hello"); !strings.Contains(message, "hello") {
		t.Fatalf("turn after an ignored edit = %q", message)
	}
	select {
	case deleted := <-h.deletes:
		t.Fatalf("an edit without a card number was deleted: %+v", deleted)
	default:
	}
}

// The quote is left out when the masked text still holds a secret another guard would delete.
func TestCardGuardQuotesNoOtherSecret(t *testing.T) {
	t.Parallel()
	runtime := newControlledRuntime()
	h := newConversationHarnessWithOptions(t, runtime, harnessOptions{google: googleSimulator(t)})
	h.provision("alice", "acct-alice")
	h.start()

	h.push(textUpdate(1, 101, "card 4111111111111111 and "+googlesim.RedirectURL+"?state=x&code=4/inline"))
	h.wantDeleted(101, 1)
	h.wantMessage(101, cardGuardReply(""))
	h.assertNothingReachedTheModel(runtime, 2)
}

// When the message cannot be deleted, the reply asks the user to delete it.
func TestCardNumberThatCannotBeDeletedIsLeftToTheUser(t *testing.T) {
	t.Parallel()
	runtime := newControlledRuntime()
	h := newConversationHarness(t, runtime)
	h.provision("alice", "acct-alice")
	h.start()
	h.mu.Lock()
	h.deleteStatus = 400
	h.mu.Unlock()

	h.push(textUpdate(1, 101, "card 4111 1111 1111 1111 for the hotel"))
	h.wantDeleted(101, 1)
	h.wantMessage(101, localetest.English(CardGuardReply)+" "+localetest.English(DeleteFailedLine)+
		"\n\n"+localetest.English(cardGuardQuote)+"\n\n"+"card •••• 1111 for the hotel")

	h.push(editedTextUpdate(2, 101, "5555555555554444"))
	h.wantDeleted(101, 2)
	h.wantMessage(101, localetest.English(CardGuardReply)+" "+localetest.English(DeleteFailedLine))
	h.assertNothingReachedTheModel(runtime, 3)
}

// Numbers that are not card numbers reach the model unchanged: Luhn-valid numbers of the wrong
// length for their prefix, without a network prefix, or grouped unlike a card, and tracking codes,
// IBANs, order numbers, phone numbers and dates.
func TestNumbersThatAreNotCardsReachTheModel(t *testing.T) {
	t.Parallel()
	runtime := newControlledRuntime()
	h := newConversationHarness(t, runtime)
	h.provision("alice", "acct-alice")
	h.start()

	texts := []string{
		"visa prefix, 14 digits: 41111111111114",
		"amex prefix, 16 digits: 3782822463100003",
		"mastercard prefix, 15 digits: 555555555555442",
		"17 digits: 41111111111111111",
		"other network: 6011111111111117",
		"no prefix: 1234567812345670",
		"4111 11111111 1111",
		"41 1111 1111 1111 11",
		"4111 1111-1111 1111",
		"4111  1111  1111  1111",
		"3782 8224 6310 005",
		"4111-1111-1111-1111-11",
		"4111 1111 1111 1111 1311",
		"4111-1111-1111-1111-1311",
		"4111 1111 1111 1111 1225 7890",
		"4111\u00a01111 1111 1111",
		"13 digits: 4222222222222",
		"call 4915112345678",
		"barcode 4006381333924",
		"ref4111111111111111",
		"4111111111111111x",
		"code A-4111111111111111",
		"tracking 3SABCD0123456789",
		"tracking 1Z999AA10123456784",
		"tracking RR123456785NL",
		"tracking 00340434161094042557",
		"iban NL91 ABNA 0417 1643 00",
		"iban NL91ABNA0417164300",
		"iban DE89 3704 0044 0532 0130 00",
		"iban DE44 5555 5555 5555 4444 00",
		"order 123-4567890-1234567",
		"order #2024-4111111111111111",
		"call +31 6 12345678",
		"call +4915100000004",
		"call +7 912 345-67-89",
		"call 0612345678",
		"on 2026-12-05 or 05.12.2026, expires 12/27",
	}
	for index, text := range texts {
		if message := h.askTurn(runtime, int64(index+1), 101, text); !strings.Contains(message, text) {
			t.Fatalf("the model received %q, want %q unchanged", message, text)
		}
	}
	select {
	case deleted := <-h.deletes:
		t.Fatalf("a message without a card number was deleted: %+v", deleted)
	default:
	}
}
