package telegram

import (
	"html"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/vladar107/home-ai-assistant/internal/config"
	"github.com/vladar107/home-ai-assistant/internal/connectors/assistantmail"
	"github.com/vladar107/home-ai-assistant/internal/connectors/mcp"
	"github.com/vladar107/home-ai-assistant/internal/dutchphrase"
	"github.com/vladar107/home-ai-assistant/internal/integration"
	"github.com/vladar107/home-ai-assistant/internal/judgment"
	"github.com/vladar107/home-ai-assistant/internal/locale"
	"github.com/vladar107/home-ai-assistant/internal/parcel"
	"github.com/vladar107/home-ai-assistant/internal/testutil/notionsim"
)

func TestPrivacyWithEverySectionOnArrivesInParts(t *testing.T) {
	t.Parallel()
	google := googleSimulator(t)
	h := newConversationHarnessWithOptions(t, newControlledRuntime(), harnessOptions{
		languages: true, schedules: newTestClock(t, mondayMorning), tasks: testTasks(), notion: notionsim.New(t), notionChatConnect: true,
		google: google, assistantMail: google, assistantMailToken: authorizeAssistantMail(t, google), nasRoots: nasRootsFor(t, true), locations: true, web: true,
		ns: nsGateway(t), flights: flightGateway(t, &atomic.Bool{}), homeAssistant: homeAssistantGateway(t), grafana: grafanaGateway(t),
		bus: nsGateway(t), busContact: "ops@example.org", typeSafe: true, parcels: true,
		mcp: []config.MCPServer{sharedServer("shop", newListingsServer(t))},
	})
	h.chooseRussian("alice")
	h.provision("alice", "acct-alice")
	for _, which := range []integration.Switch{
		judgment.OptInSwitch, judgment.PhotoSwitch, parcel.Switch, dutchphrase.Switch, integration.WidgetsSwitch, assistantmail.RoutineSwitch,
		{Integration: mcp.IntegrationName("shop"), Name: "shop"},
	} {
		if err := h.switches.SetEnabled(h.ctx, "alice", which, true); err != nil {
			t.Fatal(err)
		}
	}
	h.start()

	h.push(textUpdate(1, 101, "/privacy"))
	h.waitOffset(2)
	var parts []string
	for range h.sentTexts() {
		message := h.nextMessage()
		text := html.UnescapeString(message.text)
		if units := utf16Length(text); units > 4096 || message.chatID != 101 {
			t.Fatalf("part %d goes to chat %d with %d characters", len(parts)+1, message.chatID, units)
		}
		parts = append(parts, text)
	}
	if len(parts) < 2 {
		t.Fatalf("the reply came in %d parts, so nothing was too long: %q", len(parts), parts)
	}

	lines := []string{servicePrivacyLine.FormatIn(locale.Russian, "Listings shop")}
	for _, line := range []locale.Text{
		modelUsagePrivacyLine, AttachmentPrivacyLine, SentFilePrivacyLine, NotionPrivacyLine, GooglePrivacyLine, AssistantMailPrivacyLine, AssistantMailRepliesPrivacyLine,
		SchedulePrivacyLine, PhrasePrivacyLine, TaskPrivacyLine, WebPrivacyLine, NSPrivacyLine, FlightsPrivacyLine, HomeAssistantPrivacyLine, BusPrivacyLine,
		LocationPrivacyLine, VoicePrivacyLine, GrafanaPrivacyLine, MemoryPrivacyLine, TypeSafePrivacyLine, PhotoCheckPrivacyLine, WidgetPrivacyLine, ParcelsPrivacyLine,
	} {
		lines = append(lines, line.In(locale.Russian))
	}
	words := func(text string) string { return strings.Join(strings.Fields(text), " ") }
	whole := words(strings.Join(parts, "\n"))
	if !strings.HasPrefix(whole, words(ConversationPrivacyReply.In(locale.Russian))) {
		t.Errorf("the reply starts with %.100q", whole)
	}
	for _, line := range lines {
		if strings.Count(whole, words(line)) != 1 {
			t.Errorf("the reply does not have this line once: %q", line)
		}
	}
	if items := strings.Count(whole, strings.TrimSpace(privacyItem)); items != len(lines) {
		t.Errorf("the reply has %d lines, want %d: %s", items, len(lines), whole)
	}
}
