package telegram

import (
	"slices"
	"strings"
	"testing"

	agentruntime "github.com/vladar107/home-ai-assistant/internal/runtime"
)

func TestUnconfiguredIntegrationsAreHidden(t *testing.T) {
	t.Parallel()
	runtime := newControlledRuntime()
	h := newConversationHarness(t, runtime)
	h.provision("alice", "account-alice")
	h.start()

	overview := h.requestSettings(1, 101)
	tools := h.openSettingsPage(2, 101, settingsMessageID(1), "tools")
	h.push(textUpdate(3, 101, "hello"))
	call := receive(t, h.ctx, runtime.calls)
	if call.request.WebSearch {
		t.Error("a turn asked for web search while web access is disabled")
	}
	offered := toolNames(call.request.Tools)
	call.answer <- agentruntime.RunResult{Response: "hi"}
	h.wantReply(101, 3, "hi")

	text := overview.text + "\n" + tools.text
	data := append(buttonData(overview.keyboard), buttonData(tools.keyboard)...)
	for _, hidden := range []struct {
		name    string
		labels  []string
		buttons []string
		tools   []string
	}{
		{"web access", []string{"Web"}, []string{webSectionPrefix + ":"}, []string{"fetch_page", "weather_forecast"}},
		{"trains", []string{"Trains"}, []string{nsSectionPrefix + ":"}, []string{"ns_"}},
		{"flights", []string{"Flight"}, []string{flightsSectionPrefix + ":"}, []string{"flight_status"}},
		{"buses", []string{"Buses"}, []string{busSectionPrefix + ":"}, []string{"bus_"}},
		{"home", []string{"Home"}, []string{homeAssistantSectionPrefix + ":", "nav:home"}, []string{"ha_"}},
		{"monitoring", []string{"Monitoring", "Grafana"}, []string{grafanaSectionPrefix + ":", "nav:monitoring"}, []string{"grafana_"}},
		{"TypeSafe", []string{"TypeSafe", "Safety"}, []string{typeSafeSectionPrefix + ":", "nav:safety"}, nil},
		{"photo checks", []string{"Photo"}, []string{photoCheckSectionPrefix + ":"}, nil},
	} {
		for _, label := range hidden.labels {
			if strings.Contains(text, label) {
				t.Errorf("settings name %s: %q", hidden.name, text)
			}
		}
		for _, button := range hidden.buttons {
			if slices.ContainsFunc(data, func(data string) bool { return strings.HasPrefix(data, button) }) {
				t.Errorf("settings buttons of %s: %v", hidden.name, data)
			}
		}
		for _, tool := range hidden.tools {
			if slices.ContainsFunc(offered, func(name string) bool { return strings.HasPrefix(name, tool) }) {
				t.Errorf("tools of %s: %v", hidden.name, offered)
			}
		}
	}
}
