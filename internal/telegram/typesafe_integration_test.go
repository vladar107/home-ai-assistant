package telegram

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/vladar107/home-ai-assistant/internal/judgment"
	"github.com/vladar107/home-ai-assistant/internal/locale/localetest"
)

func TestTypeSafeSettingsToggleThroughTheSettingsFlow(t *testing.T) {
	t.Parallel()
	h := newConversationHarnessWithOptions(t, newControlledRuntime(), harnessOptions{typeSafe: true})
	optIn := judgment.NewOptIn(h.switches)
	h.provision("alice", "acct-alice-1111")
	h.start()

	enabled := func(principal string) bool {
		t.Helper()
		on, err := optIn.JudgmentsEnabled(context.Background(), principal)
		if err != nil {
			t.Fatal(err)
		}
		return on
	}
	if enabled("alice") {
		t.Fatal("safety checks are on by default")
	}
	overview := h.requestSettings(1, 101)
	if !strings.Contains(overview.text, "Safety &amp; privacy: Safety checks off, Photo checks off") || !slices.Equal(buttonData(overview.keyboard), []string{"nav:model", "nav:accounts", "nav:tools", "nav:memory", "nav:widgets", "nav:safety"}) {
		t.Fatalf("settings overview = %+v", overview)
	}
	settings := h.openSettingsPage(2, 101, settingsMessageID(1), "safety")
	if !strings.Contains(settings.text, "Safety checks (TypeSafe): off.") || !strings.Contains(settings.text, "never sent") ||
		!slices.Contains(buttonData(settings.keyboard), "typesafe:on") {
		t.Fatalf("default settings = %+v", settings)
	}

	on := h.press(3, 101, settingsMessageID(1), "typesafe:on")
	if !enabled("alice") || enabled("bob") || !strings.Contains(on.text, "Safety checks (TypeSafe): on.") || !slices.Contains(buttonData(on.keyboard), "typesafe:off") || !slices.Contains(buttonData(on.keyboard), "nav:root") {
		t.Fatalf("after turning on: %+v", on)
	}
	h.push(textUpdate(4, 101, "/privacy"))
	if privacy := h.nextMessage(); !strings.Contains(privacy.text, localetest.English(TypeSafePrivacyLine)) {
		t.Fatalf("privacy reply = %q", privacy.text)
	}

	off := h.press(5, 101, settingsMessageID(1), "typesafe:off")
	if enabled("alice") || !strings.Contains(off.text, "Safety checks (TypeSafe): off.") {
		t.Fatalf("after turning off: %+v", off)
	}
	logs := h.logs.String()
	if !strings.Contains(logs, "integration.switch.changed principal_id=alice integration=typesafe enabled=true") ||
		!strings.Contains(logs, "integration.switch.changed principal_id=alice integration=typesafe enabled=false") {
		t.Fatalf("logs lack the opt-in events: %s", logs)
	}
}

func TestPhotoChecksHaveTheirOwnSwitch(t *testing.T) {
	t.Parallel()
	h := newConversationHarnessWithOptions(t, newControlledRuntime(), harnessOptions{typeSafe: true})
	h.provision("alice", "acct-alice-1111")
	h.start()

	wantOn := func(principal string, want bool) {
		t.Helper()
		on, err := judgment.NewPhotoOptIn(h.switches).JudgmentsEnabled(h.ctx, principal)
		if err != nil || on != want {
			t.Fatalf("photo checks of %s = %v %v, want %v", principal, on, err, want)
		}
	}
	h.requestSettings(1, 101)
	page := h.openSettingsPage(2, 101, settingsMessageID(1), "safety")
	if !strings.Contains(page.text, "Safety checks (TypeSafe): off.") || !strings.Contains(page.text, "Photo checks (TypeSafe): off") ||
		!strings.Contains(page.text, "faces, addresses, and card numbers") || !strings.Contains(page.text, "Photos you send without forwarding are never sent") ||
		!slices.Contains(buttonData(page.keyboard), "typesafe:on") || !slices.Contains(buttonData(page.keyboard), "photocheck:on") {
		t.Fatalf("default page = %+v", page)
	}
	wantOn("alice", false)

	h.press(3, 101, settingsMessageID(1), "typesafe:on")
	wantOn("alice", false)
	h.press(4, 101, settingsMessageID(1), "typesafe:off")

	on := h.press(5, 101, settingsMessageID(1), "photocheck:on")
	if !strings.Contains(on.text, "Safety checks (TypeSafe): off.") || !strings.Contains(on.text, "Photo checks (TypeSafe): on.") ||
		!slices.Contains(buttonData(on.keyboard), "typesafe:on") || !slices.Contains(buttonData(on.keyboard), "photocheck:off") {
		t.Fatalf("after turning on: %+v", on)
	}
	wantOn("alice", true)
	wantOn("bob", false)
	if safety, err := judgment.NewOptIn(h.switches).JudgmentsEnabled(h.ctx, "alice"); err != nil || safety {
		t.Fatalf("photo checks turned the safety checks on: %v %v", safety, err)
	}
	if overview := h.openSettingsPage(6, 101, settingsMessageID(1), "root"); !strings.Contains(overview.text, "Safety &amp; privacy: Safety checks off, Photo checks on") {
		t.Fatalf("overview = %q", overview.text)
	}

	h.push(textUpdate(7, 101, "/privacy"))
	if privacy := h.nextMessage().text; strings.Count(privacy, localetest.English(PhotoCheckPage.PrivacyLine)) != 1 || strings.Contains(privacy, localetest.English(TypeSafePrivacyLine)) {
		t.Fatalf("/privacy = %q, want the photo line once and no line about safety checks", privacy)
	}

	off := h.press(8, 101, settingsMessageID(1), "photocheck:off")
	if !strings.Contains(off.text, "Photo checks (TypeSafe): off") || !slices.Contains(buttonData(off.keyboard), "photocheck:on") {
		t.Fatalf("after turning off: %+v", off)
	}
	wantOn("alice", false)
	h.push(textUpdate(9, 101, "/privacy"))
	if privacy := h.nextMessage().text; strings.Contains(privacy, localetest.English(PhotoCheckPage.PrivacyLine)) {
		t.Fatalf("/privacy with photo checks off = %q", privacy)
	}
}

func TestPhotoChecksReadInRussian(t *testing.T) {
	t.Parallel()
	h := newConversationHarnessWithOptions(t, newControlledRuntime(), harnessOptions{typeSafe: true, languages: true})
	h.chooseRussian("alice")
	h.provision("alice", "acct-alice-1111")
	h.start()

	h.ruSettings(1, 101)
	h.ruPress(2, 101, settingsMessageID(1), "nav:safety")
	on := h.ruPress(3, 101, settingsMessageID(1), "photocheck:on")
	if !strings.Contains(on.text, "Проверка фото (TypeSafe): включена.") || !strings.Contains(on.text, "Фото, которые ты отправляешь не пересылкой, не отправляются в TypeSafe никогда") {
		t.Fatalf("page = %q", on.text)
	}
	wantRussianPage(t, "the safety page", on.text)
	wantRussianPageButtons(t, "the safety page", on.keyboard)
	h.push(textUpdate(4, 101, "/privacy"))
	if privacy := h.nextMessage().text; strings.Count(privacy, "Проверка фото: каждое пересланное тобой фото уходит в TypeSafe") != 1 {
		t.Fatalf("/privacy = %q", privacy)
	}
}
