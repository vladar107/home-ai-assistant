package telegram

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vladar107/home-ai-assistant/internal/locale"
	"github.com/vladar107/home-ai-assistant/internal/locale/localetest"
	agentruntime "github.com/vladar107/home-ai-assistant/internal/runtime"
	"github.com/vladar107/home-ai-assistant/internal/testutil/notionsim"
)

// In the order the application registers them.
var coreToolNames = []string{
	"generate_image", "proposal_withdraw", "react", "conversation_language",
	"schedule_list", "schedule_get", "reminder_set", "reminder_cancel", "schedule_propose", "schedule_update", "schedule_remove",
	"memory_add", "memory_replace", "memory_remove", "procedure_save", "collection_create", "project_create",
	"intake_list", "intake_get", "intake_record", "intake_delete",
	"trip_list", "trip_add", "trip_update",
}

func chatTools(own []string, integrations ...string) []string {
	return slices.Concat(own, coreToolNames, integrations, []string{"chart", "app_help"})
}

func privacyLines(lines ...string) string {
	return localetest.English(ConversationPrivacyReply) + privacyItem + localetest.English(modelUsagePrivacyLine) + privacyItem + strings.Join(lines, privacyItem)
}

func onlyCoreTools(set agentruntime.ToolSet) bool {
	return slices.Equal(toolNames(set), chatTools(nil))
}

func TestHelpListsTheRegisteredCommands(t *testing.T) {
	t.Parallel()
	h := newConversationHarnessWithOptions(t, newControlledRuntime(), harnessOptions{schedules: newTestClock(t, mondayMorning)})
	h.start()
	registration := receive(t, h.ctx, h.registrations)

	want := localetest.English(HelpHeading)
	for _, command := range append(registration.commands, menuCommands(locale.English, typedCommands)...) {
		want += "\n/" + command.Command + ": " + command.Description
	}
	want += "\n\n" + localetest.English(HelpConversationLine)
	for _, line := range []string{"\n/jobs: ", "\n/memory: ", "\n/model: " + localetest.English(ModelCommandDescription)} {
		if !strings.Contains(want, line) {
			t.Fatalf("registered commands = %+v, want %q among them", registration.commands, line)
		}
	}
	h.push(textUpdate(1, 101, "/help"), textUpdate(2, 101, "/unknown"))
	h.wantReply(101, 1, want)
	h.wantReply(101, 2, want)
}

// Serial: runs inside a 300 ms Notion intake lifetime.
func TestAppHelpShowsTheSettingsPagesTheUserSees(t *testing.T) {
	runtime := newControlledRuntime()
	sim := notionsim.New(t)
	h := newConversationHarnessWithOptions(t, runtime, harnessOptions{
		ns: nsGateway(t), notion: sim, notionChatConnect: true, schedules: newTestClock(t, mondayMorning), notionIntakeTimeout: 300 * time.Millisecond,
	})
	h.provision("alice", "account-alice")
	h.start()

	h.requestSettings(1, 101)
	trains := h.openSettingsPage(2, 101, settingsMessageID(1), "tools")
	accounts := h.openSettingsPage(3, 101, settingsMessageID(1), "accounts.notion")

	h.push(textUpdate(4, 101, "how do I connect Notion?"))
	call := receive(t, h.ctx, runtime.calls)
	if !slices.Contains(toolNames(call.request.Tools), "app_help") || !strings.Contains(call.request.Tools.Guidance, "call app_help") {
		t.Fatalf("tools = %v", toolNames(call.request.Tools))
	}
	help := func(topic string) agentruntime.ToolResult {
		t.Helper()
		return h.callTool(call, "app_help", `{"topic":"`+topic+`"}`)
	}

	train := help("trains")
	if train.IsError || !strings.Contains(train.Text, `Where: send /settings, then press "Everyday tools".`) || !strings.Contains(train.Text, trains.text) || !strings.Contains(train.Text, "Buttons on it: ") {
		t.Fatalf("trains help = %+v\npage = %s", train, trains.text)
	}
	notion := help("notion")
	if notion.IsError || !strings.Contains(notion.Text, accounts.text) || !strings.Contains(notion.Text, "Pressing Connect Notion sends: "+localetest.English(NotionConnectInstructions)) {
		t.Fatalf("notion help = %+v\npage = %s", notion, accounts.text)
	}
	if commands := help("commands"); commands.IsError || !strings.Contains(commands.Text, "/jobs: Show and manage your reminders and scheduled jobs") || !strings.Contains(commands.Text, "/new: Start a fresh conversation") {
		t.Fatalf("commands help = %+v", commands)
	}
	if jobs := help("jobs"); jobs.IsError || !strings.Contains(jobs.Text, localetest.English(NoJobsReply)) {
		t.Fatalf("jobs help = %+v", jobs)
	}
	if search := help("web_search"); search.IsError || !strings.Contains(search.Text, "each query is checked") || !strings.Contains(search.Text, "Confirm and Reject") {
		t.Fatalf("web search help = %+v", search)
	}
	if model := help("model"); model.IsError || !strings.Contains(model.Text, "/model") || !strings.Contains(model.Text, localetest.English(ModelCommandLine)) {
		t.Fatalf("model help = %+v", model)
	}
	if missing := help("buses"); !missing.IsError || !strings.Contains(missing.Text, "topic must be one of") {
		t.Fatalf("help on a section the user does not have = %+v", missing)
	}
	call.answer <- agentruntime.RunResult{Response: "Press Connect Notion."}
	h.wantReply(101, 4, "Press Connect Notion.")
}
