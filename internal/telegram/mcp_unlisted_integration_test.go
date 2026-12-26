package telegram

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/vladar107/home-ai-assistant/internal/approval"
	"github.com/vladar107/home-ai-assistant/internal/config"
	agentruntime "github.com/vladar107/home-ai-assistant/internal/runtime"
	"github.com/vladar107/home-ai-assistant/internal/schedule"
	"github.com/vladar107/home-ai-assistant/internal/testutil/mcpsim"
	"github.com/vladar107/home-ai-assistant/internal/watch"
)

const (
	planksTask    = "tsk-7f3a91c2e4"
	varnishTask   = "tsk-0b6d28f5a9"
	gardenProject = "prj-55aa01bd37"
	deleteWarning = "Deletes or overwrites data; this may not be reversible."
	proposedText  = "awaiting the user's confirmation"
)

// The catalog lists one read and one change; the server marks two more reads and leaves three
// changes for the user to confirm.
func newProjectBoard(t *testing.T) (config.MCPServer, *mcpsim.Simulator) {
	t.Helper()
	sim := mcpsim.New(t)
	object := func(names ...string) map[string]any {
		properties := map[string]any{}
		for _, name := range names {
			properties[name] = map[string]any{"type": "string"}
		}
		return map[string]any{"type": "object", "properties": properties}
	}
	readOnly := map[string]any{"readOnlyHint": true}
	sim.SetTools([]mcpsim.Tool{
		{Name: "get_task", Description: "Reads one task.", InputSchema: object("task_id"), Annotations: readOnly},
		{Name: "move_task", Description: "Moves a task to another project.", InputSchema: object("task_id", "project_id")},
		{Name: "delete_task", Description: "Deletes a task.", InputSchema: object("task_id"), Annotations: map[string]any{"destructiveHint": true}},
		{Name: "list_tasks", Description: "Lists the tasks.", InputSchema: object("project_id"), Annotations: readOnly},
		{Name: "list_labels", Description: "Lists the labels.", InputSchema: object(), Annotations: readOnly},
		{Name: "create_label", Description: "Creates a label.", InputSchema: object("name")},
		{Name: "update_task", Description: "Edits a task.", InputSchema: object("task_id", "title")},
	}, 0)
	sim.SetResult("get_task", mcpsim.Result{Content: []mcpsim.Content{mcpsim.Text(`{"id":"` + planksTask + `","title":"Order oak planks","status":"open"}`)}})
	sim.SetResult("list_tasks", mcpsim.Result{Content: []mcpsim.Content{mcpsim.Text(
		`[{"id":"` + planksTask + `","title":"Order oak planks"},{"id":"` + varnishTask + `","title":"Buy varnish"}]`)}})
	for _, change := range []string{"move_task", "delete_task"} {
		sim.SetResult(change, mcpsim.Result{Content: []mcpsim.Content{mcpsim.Text(`{"ok":true}`)}})
	}
	return config.MCPServer{
		Name: "board", Title: "Board", Description: "A task board.", URL: sim.URL(), Auth: config.MCPAuthNone,
		Tools: []config.MCPTool{{Name: "list_tasks"}, {Name: "update_task", Write: true}},
	}, sim
}

func calledTools(t *testing.T, sim *mcpsim.Simulator) []string {
	t.Helper()
	var names []string
	for _, request := range sim.RequestsFor("tools/call") {
		var params struct {
			Name string `json:"name"`
		}
		if err := json.Unmarshal(request.Params, &params); err != nil {
			t.Fatal(err)
		}
		names = append(names, params.Name)
	}
	return names
}

func (h *conversationHarness) proposeOnBoard(runtime *controlledRuntime, updateID int64, tool, arguments string) sentMessage {
	h.t.Helper()
	call := h.mcpTurn(runtime, updateID, 101, "please change the board")
	if result := toolCaller(h.t, call)(tool, arguments); result.IsError || !strings.Contains(result.Text, proposedText) {
		h.t.Fatalf("%s = %+v", tool, result)
	}
	h.endTurn(call, updateID, 101, "Have a look at the card.")
	card := h.nextMessage()
	if card.chatID != 101 || !strings.Contains(card.text, "Expires in") {
		h.t.Fatalf("card = %+v", card)
	}
	return card
}

func cardLine(t *testing.T, card, value string) string {
	t.Helper()
	for line := range strings.Lines(card) {
		if strings.Contains(line, value) {
			return strings.TrimSpace(line)
		}
	}
	t.Fatalf("the card does not show %q:\n%s", value, card)
	return ""
}

func TestUnlistedMCPToolsReadAtOnceAndChangeOnlyAfterConfirm(t *testing.T) {
	t.Parallel()
	server, sim := newProjectBoard(t)
	runtime := newControlledRuntime()
	h := newConversationHarnessWithOptions(t, runtime, harnessOptions{mcp: []config.MCPServer{server}})
	h.provision("alice", "account-alice")
	h.start()
	h.setMCP("alice", "board", true)

	const move = `{"task_id":"` + planksTask + `","project_id":"` + gardenProject + `"}`
	hasty := h.mcpTurn(runtime, 1, 101, "move the planks to the garden project")
	if result := toolCaller(t, hasty)("mcp_board_move_task", move); !result.IsError || !strings.Contains(result.Text, "Read the item") {
		t.Fatalf("a change of an item nobody read = %+v", result)
	}
	h.endTurn(hasty, 1, 101, "Let me look first.")
	if proposed := h.countRows(`SELECT count(*) FROM approvals`); proposed != 0 {
		t.Fatalf("a change of an item nobody read left %d proposals", proposed)
	}
	unread := h.proposeOnBoard(runtime, 2, "mcp_board_move_task", move)
	if line := cardLine(t, unread.text, planksTask); !strings.Contains(line, "name unknown") {
		t.Fatalf("an item nobody read is shown as %q", line)
	}
	if strings.Contains(unread.text, deleteWarning) {
		t.Fatalf("a move is announced as a deletion:\n%s", unread.text)
	}
	if called := calledTools(t, sim); len(called) != 0 {
		t.Fatalf("tools run before Confirm = %v", called)
	}
	confirm, _ := approvalButtons(t, unread.keyboard)
	h.push(callbackUpdate(3, 101, unread.messageID, confirm))
	h.wantAnswer(3)
	if edit := h.nextEdit(); edit.messageID != unread.messageID {
		t.Fatalf("edit after Confirm = %+v", edit)
	}
	h.continueTurn(runtime, 3)
	calls := sim.RequestsFor("tools/call")
	if called := calledTools(t, sim); !slices.Equal(called, []string{"move_task"}) {
		t.Fatalf("tools run after Confirm = %v", called)
	}
	var moved struct {
		Arguments map[string]string `json:"arguments"`
	}
	if err := json.Unmarshal(calls[0].Params, &moved); err != nil || len(moved.Arguments) != 2 || moved.Arguments["task_id"] != planksTask || moved.Arguments["project_id"] != gardenProject {
		t.Fatalf("move_task arguments = %v: %v", moved.Arguments, err)
	}
	if status, reason := h.approvalStatus(approvalID(confirm)); status != approval.StatusExecuted {
		t.Fatalf("confirmed proposal = %s/%s", status, reason)
	}

	reading := h.mcpTurn(runtime, 4, 101, "what is that task about?")
	groups := map[string]string{}
	for _, definition := range reading.request.Tools.Definitions {
		if strings.HasPrefix(definition.Name, "mcp_") {
			groups[definition.Name] = definition.Group
		}
	}
	for name, unlisted := range map[string]bool{
		"mcp_board_list_tasks": false, "mcp_board_update_task": false, "mcp_board_get_task": true, "mcp_board_list_labels": true,
		"mcp_board_move_task": true, "mcp_board_delete_task": true, "mcp_board_create_label": true,
	} {
		if group, offered := groups[name]; !offered || (group != "") != unlisted {
			t.Fatalf("%s: offered=%v group=%q, want a group only for an unlisted tool", name, offered, group)
		}
	}
	if result := toolCaller(t, reading)("mcp_board_get_task", `{"task_id":"`+planksTask+`"}`); result.IsError || !strings.Contains(result.Text, "Order oak planks") {
		t.Fatalf("an unlisted read = %+v", result)
	}
	h.endTurn(reading, 4, 101, "It is about oak planks.")
	if pending := h.countRows(`SELECT count(*) FROM approvals`); pending != 1 {
		t.Fatalf("a read left %d proposals, want only the move", pending)
	}

	card := h.proposeOnBoard(runtime, 5, "mcp_board_delete_task", `{"task_id":"`+planksTask+`"}`)
	if line := cardLine(t, card.text, planksTask); !strings.Contains(line, `"Order oak planks"`) {
		t.Fatalf("the item read earlier is shown as %q", line)
	}
	if !strings.Contains(card.text, "\n"+deleteWarning+"\n") {
		t.Fatalf("the delete card has no warning line:\n%s", card.text)
	}
	_, reject := approvalButtons(t, card.keyboard)
	h.push(callbackUpdate(6, 101, card.messageID, reject))
	h.wantAnswer(6)
	h.nextEdit()
	if status, _ := h.approvalStatus(approvalID(reject)); status != approval.StatusRejected {
		t.Fatalf("rejected deletion = %s", status)
	}
	if called := calledTools(t, sim); !slices.Equal(called, []string{"move_task", "get_task"}) {
		t.Fatalf("tools run after a rejected deletion = %v", called)
	}
}

func TestSeveralMCPDeletionsAreListedByNameAndMarked(t *testing.T) {
	t.Parallel()
	server, sim := newProjectBoard(t)
	runtime := newControlledRuntime()
	h := newConversationHarnessWithOptions(t, runtime, harnessOptions{mcp: []config.MCPServer{server}})
	h.provision("alice", "account-alice")
	h.start()
	h.setWidgets("alice", true)
	h.setMCP("alice", "board", true)
	reading := h.mcpTurn(runtime, 1, 101, "what is on the board?")
	if result := toolCaller(t, reading)("mcp_board_list_tasks", `{}`); result.IsError {
		t.Fatalf("list_tasks = %+v", result)
	}
	h.endTurn(reading, 1, 101, "Planks and varnish.")

	call := h.mcpTurn(runtime, 2, 101, "delete both tasks")
	for _, task := range []string{planksTask, varnishTask} {
		if result := toolCaller(t, call)("mcp_board_delete_task", `{"task_id":"`+task+`"}`); result.IsError || !strings.Contains(result.Text, proposedText) {
			t.Fatalf("delete_task %s = %+v", task, result)
		}
	}
	h.endTurn(call, 2, 101, "Have a look at the list.")
	widget := h.nextWidget()
	data := decodeChanges(t, widget.data)
	var titles []string
	for _, change := range data.Changes {
		titles = append(titles, change.Title)
	}
	if want := []string{`Board: delete_task (deletes data) — "Order oak planks"`, `Board: delete_task (deletes data) — "Buy varnish"`}; !slices.Equal(titles, want) {
		t.Fatalf("the list of changes = %q, want %q", titles, want)
	}

	h.push(widgetTap(3, 101, widget.messageID, keepTap(data.ID, "01")))
	h.continueTurn(runtime, 3)
	var deleted struct {
		Name      string            `json:"name"`
		Arguments map[string]string `json:"arguments"`
	}
	calls := sim.RequestsFor("tools/call")
	if called := calledTools(t, sim); !slices.Equal(called, []string{"list_tasks", "delete_task"}) {
		t.Fatalf("tools run = %v, want only the deletion the user kept", called)
	}
	if err := json.Unmarshal(calls[1].Params, &deleted); err != nil || deleted.Arguments["task_id"] != varnishTask {
		t.Fatalf("deleted %+v: %v, want the kept task", deleted, err)
	}
}

func TestUnattendedRunsGetOnlyTheListedMCPReads(t *testing.T) {
	t.Parallel()
	server, sim := newProjectBoard(t)
	runtime := newControlledRuntime()
	clock := newTestClock(t, mondayMorning)
	h := newConversationHarnessWithOptions(t, runtime, harnessOptions{schedules: clock, tasks: testTasks(), watches: &stubEvaluator{}, mcp: []config.MCPServer{server}})
	h.provision("alice", "account-alice")
	h.start()
	h.setMCP("alice", "board", true)

	unattended := func(name string, run runtimeCall) {
		t.Helper()
		if names := mcpTools(run); !slices.Equal(names, []string{"mcp_board_list_tasks"}) {
			t.Fatalf("%s: MCP tools = %v", name, names)
		}
		before := calledTools(t, sim)
		caller := toolCaller(t, run)
		for _, unlisted := range []string{"mcp_board_get_task", "mcp_board_move_task", "mcp_board_delete_task"} {
			if result := caller(unlisted, `{"task_id":"`+planksTask+`"}`); !result.IsError {
				t.Fatalf("%s: %s = %+v", name, unlisted, result)
			}
		}
		if result := caller("mcp_board_list_tasks", `{}`); result.IsError {
			t.Fatalf("%s: a listed read = %+v", name, result)
		}
		if called := calledTools(t, sim); !slices.Equal(called, append(before, "list_tasks")) {
			t.Fatalf("%s: tools run = %v after %v", name, called, before)
		}
	}

	chat, _, _ := h.startTask(runtime, 1, "Tidy the board", "Go through the board and list what is stale.")
	if names := mcpTools(chat); !slices.Contains(names, "mcp_board_get_task") || !slices.Contains(names, "mcp_board_move_task") {
		t.Fatalf("chat MCP tools = %v", names)
	}
	background := receive(t, h.ctx, runtime.calls)
	if !strings.Contains(background.request.Message, "You are a background task") {
		t.Fatalf("background run = %q", background.request.Message)
	}
	unattended("background task", background)
	h.endTurn(chat, 1, 101, "On it.")
	background.answer <- agentruntime.RunResult{Response: "Nothing is stale.", Final: "Nothing is stale."}
	if report := h.nextMessage(); !strings.Contains(report.text, "Nothing is stale.") {
		t.Fatalf("task report = %+v", report)
	}

	job := h.createJob("alice", "00000000000000d1", "Board", "0 9 * * *", "Say what is new on the board.")
	clock.Set(t, "2026-09-28T09:00:05+02:00")
	h.scheduler.Wake()
	scheduled := receive(t, h.ctx, runtime.calls)
	unattended("scheduled run", scheduled)
	scheduled.answer <- agentruntime.RunResult{Response: "Nothing new.", Final: "Nothing new."}
	h.wantMessage(101, "<b>Scheduled: Board</b>\n\nNothing new.")
	h.waitRun(job.ID, schedule.StatusDelivered)

	spec := agentWatch()
	spec.Target.Name = "Oak planks"
	spec.Check = &watch.Check{Instruction: "Read the board and look for the oak planks.", Condition: "the planks are ordered", IntervalMinutes: 60}
	h.createWatch("alice", "00000000000000c7", spec)
	if err := h.watches.Start(h.ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.watches.Shutdown(context.Background()) })
	check := receive(t, h.ctx, runtime.calls)
	if !strings.Contains(check.request.Message, `watch "Oak planks"`) {
		t.Fatalf("check turn = %q", check.request.Message)
	}
	unattended("agent watch", check)
	check.answer <- agentruntime.RunResult{Final: `{"met": false, "value": "not ordered", "headline": "", "details": ""}`}
	if pending := h.countRows(`SELECT count(*) FROM approvals`); pending != 0 {
		t.Fatalf("unattended runs left %d proposals", pending)
	}
}
