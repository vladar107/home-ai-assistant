package mcp_test

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/vladar107/home-ai-assistant/internal/approval"
	"github.com/vladar107/home-ai-assistant/internal/config"
	"github.com/vladar107/home-ai-assistant/internal/connectors/mcp"
	"github.com/vladar107/home-ai-assistant/internal/integration"
	"github.com/vladar107/home-ai-assistant/internal/prompt"
	agentruntime "github.com/vladar107/home-ai-assistant/internal/runtime"
	"github.com/vladar107/home-ai-assistant/internal/testutil/mcpsim"
	"github.com/vladar107/home-ai-assistant/internal/tools"
)

const (
	deletesLine = "Deletes or overwrites data; this may not be reversible."
	taskID      = "task-0000001"
)

func annotated(name string, annotations map[string]any) mcpsim.Tool {
	tool := searchTool(name)
	tool.Annotations = annotations
	return tool
}

func readTool(name string) mcpsim.Tool {
	return annotated(name, map[string]any{"readOnlyHint": true})
}

func toolSim(t *testing.T, listed ...mcpsim.Tool) *mcpsim.Simulator {
	sim := mcpsim.New(t)
	sim.SetTools(listed, 0)
	for _, tool := range listed {
		sim.SetResult(tool.Name, mcpsim.Result{Content: []mcpsim.Content{mcpsim.Text("result of " + tool.Name)}})
	}
	return sim
}

func groups(set agentruntime.ToolSet) map[string]string {
	grouped := map[string]string{}
	for _, definition := range set.Definitions {
		grouped[definition.Name] = definition.Group
	}
	return grouped
}

func calledTools(t *testing.T, sim *mcpsim.Simulator) []string {
	t.Helper()
	var called []string
	for _, request := range sim.RequestsFor("tools/call") {
		var params struct {
			Name string `json:"name"`
		}
		if err := json.Unmarshal(request.Params, &params); err != nil {
			t.Fatal(err)
		}
		called = append(called, params.Name)
	}
	return called
}

const readFirst = "Read the item with this service's tools"

// What the card says about the item, whether or not the call was first returned.
func (f *fixture) itemNote(principalID, server string) string {
	f.t.Helper()
	tool, arguments := "mcp_"+server+"_move_task", `{"taskId":"`+taskID+`"}`
	if result := f.call(f.turn(principalID), tool, arguments); !result.IsError {
		if _, err := f.approvals.Press(f.ctx, principalID, approval.ActionReject, f.pending(principalID).ID); err != nil {
			f.t.Fatal(err)
		}
	}
	_, note, _ := strings.Cut(f.card(principalID, tool, arguments), taskID+" — ")
	return note
}

// Rejects the proposal, so a test can look at several cards.
func (f *fixture) card(principalID, tool, arguments string) string {
	f.t.Helper()
	return f.proposal(principalID, tool, arguments).Summary
}

func (f *fixture) proposal(principalID, tool, arguments string) approval.Record {
	f.t.Helper()
	result := f.call(f.turn(principalID), tool, arguments)
	if result.IsError || !strings.Contains(result.Text, approval.ProposedText) {
		f.t.Fatalf("%s was not proposed: %+v", tool, result)
	}
	record := f.pending(principalID)
	if _, err := f.approvals.Press(f.ctx, principalID, approval.ActionReject, record.ID); err != nil {
		f.t.Fatal(err)
	}
	return record
}

func answer(sim *mcpsim.Simulator, tool string, value any) {
	encoded, _ := json.Marshal(value)
	sim.SetResult(tool, mcpsim.Result{Content: []mcpsim.Content{mcpsim.Text(string(encoded))}})
}

func item(id, title string) map[string]any { return map[string]any{"id": id, "title": title} }

func TestUnlistedToolsWorkInChatByTheirMarks(t *testing.T) {
	changes := []mcpsim.Tool{
		searchTool("move_task"),
		searchTool("delete_task"),
		annotated("wipe", map[string]any{"readOnlyHint": true, "destructiveHint": true}),
		annotated("vague", map[string]any{"readOnlyHint": "true"}),
		readTool("clear_history"),
		annotated("claimed", map[string]any{"readOnlyHint": false}),
	}
	sim := toolSim(t, append([]mcpsim.Tool{searchTool("search"), readTool("list_tasks")}, changes...)...)
	f := newWriteFixture(t, keyedServer("market", sim, "search"))
	f.connect("alice", "market", aliceKey)

	set := f.turn("alice")
	want := map[string]string{"mcp_market_search": "", "mcp_market_list_tasks": "mcp_market"}
	for _, tool := range changes {
		want["mcp_market_"+tool.Name] = "mcp_market"
	}
	if got := groups(set); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("offered %v, want %v", got, want)
	}
	if len(set.Groups) != 1 || !strings.Contains(set.Groups[0].Summary, "list_tasks") || !strings.Contains(set.Groups[0].Guidance, "read it with this service's tools") || !strings.Contains(set.Groups[0].Guidance, "work only in this chat") {
		t.Fatalf("groups = %+v", set.Groups)
	}
	if status := f.status("alice", "market"); status.OtherReads != 1 || status.OtherWrites != len(changes) || !slices.Equal(status.ReadTools, []string{"search"}) || len(status.WriteTools) != 0 {
		t.Fatalf("status = %+v", status)
	}

	if result := f.call(set, "mcp_market_list_tasks", `{}`); result.IsError || untrusted(result.Text) != "result of list_tasks" {
		t.Fatalf("a marked read = %+v", result)
	}
	f.exposure.mu.Lock()
	if !slices.Equal(f.exposure.external, []bool{true}) || !slices.Equal(f.exposure.screened, []string{"mcp_market_list_tasks"}) {
		t.Fatalf("exposure = %v, screened = %v", f.exposure.external, f.exposure.screened)
	}
	f.exposure.mu.Unlock()
	for _, tool := range changes {
		f.card("alice", "mcp_market_"+tool.Name, `{"query":"x"}`)
	}
	if got := calledTools(t, sim); !slices.Equal(got, []string{"list_tasks"}) {
		t.Fatalf("the server was asked to run %v before any Confirm", got)
	}

	all := names(set)
	for _, scope := range []*tools.Scope{nil, {Tools: all, Writes: all}} {
		ctx := f.ctx
		if scope != nil {
			ctx = tools.WithScope(ctx, *scope)
		}
		unattended, err := f.broker.ReadOnlyToolsFor(ctx, "alice")
		if err != nil {
			t.Fatal(err)
		}
		if got := names(unattended); !slices.Equal(got, []string{"mcp_market_search"}) || len(unattended.Groups) != 0 {
			t.Fatalf("an unattended turn was offered %v in %v", got, unattended.Groups)
		}
		if result := f.call(unattended, "mcp_market_list_tasks", `{}`); !result.IsError {
			t.Fatalf("an unattended turn called an unlisted read: %+v", result)
		}
	}
}

func TestHiddenAndOnlyListedToolsAreNeitherOfferedNorCallable(t *testing.T) {
	sim := toolSim(t, searchTool("search"), taskTool("title"), readTool("fetch-url"), readTool("Fetch.URL"), readTool("list_tasks"), searchTool("move_task"))
	hidden := writeServer(sim)
	hidden.Hidden = []string{"fetch-url"}
	strict := writeServer(sim)
	strict.OnlyListed = true
	for _, test := range []struct {
		name    string
		server  config.MCPServer
		offered []string
		refused []string
	}{
		{"hidden", hidden, []string{"mcp_market_search", createTask, "mcp_market_list_tasks", "mcp_market_move_task"}, []string{"mcp_market_fetch_url"}},
		{"only listed", strict, []string{"mcp_market_search", createTask}, []string{"mcp_market_fetch_url", "mcp_market_list_tasks", "mcp_market_move_task"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newWriteFixture(t, test.server)
			f.connect("alice", "market", aliceKey)
			before := len(sim.RequestsFor("tools/call"))
			set := f.turn("alice")
			if got := names(set); !slices.Equal(got, test.offered) {
				t.Fatalf("offered %v, want %v", got, test.offered)
			}
			if test.server.OnlyListed && (len(set.Groups) != 0 || !strings.Contains(set.Guidance, "Before calling a write tool")) {
				t.Fatalf("groups = %+v, guidance = %q", set.Groups, set.Guidance)
			}
			for _, name := range test.refused {
				result, err := f.provider("market").Execute(f.ctx, "alice", tools.Call{Name: name, Arguments: json.RawMessage(`{}`)})
				if err != nil || !result.IsError || result.Text != prompt.ToolUnavailable {
					t.Fatalf("%s = %+v, %v", name, result, err)
				}
			}
			if count := f.pendingCount("alice"); count != 0 || len(sim.RequestsFor("tools/call")) != before {
				t.Fatalf("a refused tool made %d proposals or reached the server", count)
			}
		})
	}
}

func TestCollidingUnlistedToolsAreDroppedAndAListedOneWins(t *testing.T) {
	sim := boardSim(t, boardTask(nil))
	server := boardServer(sim)
	server.Tools = append(server.Tools, config.MCPTool{Name: "find-item"})
	sim.SetTools([]mcpsim.Tool{
		readTool("SEARCH"), searchTool("search"), boardTask(nil),
		readTool("move-task"), searchTool("move_task"),
		readTool("twice"), searchTool("twice"),
		readTool("find_item"),
		readTool("set-suggestion-project"),
		readTool("Чтение"),
		readTool("list_tasks"),
	}, 3)
	f := newWriteFixture(t, server)
	f.connect("alice", "market", aliceKey)

	set := f.turn("alice")
	if got, want := names(set), []string{"mcp_market_search", createTask, "mcp_market_list_tasks", projectTool}; !slices.Equal(got, want) {
		t.Fatalf("offered %v, want %v", got, want)
	}
	f.call(set, "mcp_market_search", `{}`)
	if got := calledTools(t, sim); !slices.Equal(got, []string{"search"}) {
		t.Fatalf("the listed name ran %v", got)
	}
	for _, name := range []string{"mcp_market_move_task", "mcp_market_twice", "mcp_market_find_item"} {
		if result, err := f.provider("market").Execute(f.ctx, "alice", tools.Call{Name: name, Arguments: json.RawMessage(`{}`)}); err != nil || !result.IsError {
			t.Fatalf("%s = %+v, %v", name, result, err)
		}
	}
	if !strings.Contains(f.logs.String(), "mcp.tools.dropped") {
		t.Fatal("the dropped tools were not logged")
	}
}

func TestUnlistedToolsAreBounded(t *testing.T) {
	var many, large []mcpsim.Tool
	for index := range 70 {
		many = append(many, readTool(fmt.Sprintf("list_%02d", index)))
	}
	for index := range 12 {
		tool := readTool(fmt.Sprintf("list_%02d", index))
		tool.InputSchema["description"] = strings.Repeat("d", 7<<10)
		large = append(large, tool)
	}
	for name, listed := range map[string][]mcpsim.Tool{"count": many, "bytes": large} {
		t.Run(name, func(t *testing.T) {
			server := sharedServer("market", toolSim(t, listed...))
			server.Title, server.Description, server.Guidance = strings.Repeat("Т", 48), strings.Repeat("о", 160), "Prices are in euros."
			f := newWriteFixture(t, server)
			f.enable("alice", "market")

			set := f.turn("alice")
			size := 0
			for _, definition := range set.Definitions {
				size += len(definition.Name) + len(definition.Description) + len(definition.InputSchema)
			}
			if name == "count" && len(set.Definitions) != 64 || name == "bytes" && (size > 64<<10 || size < 48<<10) {
				t.Fatalf("offered %d tools of %d bytes", len(set.Definitions), size)
			}
			if len(set.Groups) != 1 || utf8.RuneCountInString(set.Groups[0].Summary) > 200 || !strings.Contains(set.Groups[0].Guidance, server.Guidance) {
				t.Fatalf("groups = %+v", set.Groups)
			}
			if !strings.Contains(f.logs.String(), "mcp.tools.dropped") {
				t.Fatal("the dropped tools were not logged")
			}
		})
	}
}

func TestACallUsesTheCurrentRiskAndAChangeStaysOneUntilARestart(t *testing.T) {
	sim := toolSim(t, readTool("sync"))
	server := keyedServer("market", sim)
	f := newWriteFixture(t, server)
	f.connect("alice", "market", aliceKey)
	relist := func(tool mcpsim.Tool) {
		t.Helper()
		sim.SetTools([]mcpsim.Tool{tool}, 0)
		f.clock.Advance(6 * time.Minute)
		f.turn("alice")
	}

	offeredAsRead := f.turn("alice")
	if result := f.call(offeredAsRead, "mcp_market_sync", `{}`); result.IsError || len(calledTools(t, sim)) != 1 {
		t.Fatalf("the marked read = %+v", result)
	}
	relist(searchTool("sync"))
	if result := f.call(offeredAsRead, "mcp_market_sync", `{}`); !strings.Contains(result.Text, approval.ProposedText) {
		t.Fatalf("a call after the mark was gone = %+v", result)
	}
	record := f.pending("alice")
	relist(readTool("sync"))
	f.call(f.turn("alice"), "mcp_market_sync", `{"query":"again"}`)
	if got := calledTools(t, sim); len(got) != 1 {
		t.Fatalf("a tool once seen as a change ran unconfirmed: %v", got)
	}

	f.rebuild(server)
	if result := f.call(f.turn("alice"), "mcp_market_sync", `{}`); result.IsError || len(calledTools(t, sim)) != 2 {
		t.Fatalf("the marked read after a restart = %+v", result)
	}
	if finished := f.confirm("alice", record); finished.Status == approval.StatusExecuted || len(calledTools(t, sim)) != 2 {
		t.Fatalf("a card for a tool that is no change any more ended %s/%s", finished.Status, finished.Reason)
	}
}

// The connector is rebuilt so that it confirms before it fetched any list. In production a restart
// expires pending cards first.
func TestConfirmOfAnUnlistedToolChecksTheLiveListAndTheCatalog(t *testing.T) {
	const arguments = `{"query":"lamp"}`
	for _, test := range []struct {
		name   string
		listed []mcpsim.Tool
		edit   func(*config.MCPServer)
		runs   bool
	}{
		{"unchanged", []mcpsim.Tool{searchTool("move_task")}, nil, true},
		{"gone", []mcpsim.Tool{searchTool("other")}, nil, false},
		{"schema changed", []mcpsim.Tool{func() mcpsim.Tool {
			tool := taskTool("query", "target")
			tool.Name = "move_task"
			return tool
		}()}, nil, false},
		{"turned destructive", []mcpsim.Tool{annotated("move_task", map[string]any{"destructiveHint": true})}, nil, false},
		{"collides now", []mcpsim.Tool{searchTool("move_task"), searchTool("move-task")}, nil, false},
		{"renamed to a deleting tool", []mcpsim.Tool{searchTool("delete_task")}, nil, false},
		{"hidden now", []mcpsim.Tool{searchTool("move_task")}, func(server *config.MCPServer) { server.Hidden = []string{"move_task"} }, false},
		{"only listed now", []mcpsim.Tool{searchTool("move_task")}, func(server *config.MCPServer) { server.OnlyListed = true }, false},
		{"listed as a read now", []mcpsim.Tool{searchTool("move_task")}, func(server *config.MCPServer) { server.Tools = append(server.Tools, config.MCPTool{Name: "move_task"}) }, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			sim := toolSim(t, searchTool("search"), searchTool("move_task"))
			server := keyedServer("market", sim, "search")
			f := newWriteFixture(t, server)
			f.connect("alice", "market", aliceKey)
			f.call(f.turn("alice"), "mcp_market_move_task", arguments)
			record := f.pending("alice")

			sim.SetTools(append([]mcpsim.Tool{searchTool("search")}, test.listed...), 0)
			if test.edit != nil {
				test.edit(&server)
			}
			f.rebuild(server)
			finished := f.confirm("alice", record)
			calls := sim.RequestsFor("tools/call")
			if !test.runs {
				if finished.Status != approval.StatusFailed || len(calls) != 0 {
					t.Fatalf("ended %s/%s with %d calls", finished.Status, finished.Reason, len(calls))
				}
				return
			}
			if finished.Status != approval.StatusExecuted || len(calls) != 1 || !strings.Contains(string(calls[0].Params), `"move_task"`) || !strings.Contains(string(calls[0].Params), arguments) {
				t.Fatalf("ended %s/%s with calls %v", finished.Status, finished.Reason, calls)
			}
		})
	}
}

func namingFixture(t *testing.T, servers ...config.MCPServer) *fixture {
	t.Helper()
	f := newWriteFixture(t, servers...)
	for _, server := range servers {
		f.connect("alice", server.Name, aliceKey)
	}
	return f
}

func namingSim(t *testing.T, items ...any) *mcpsim.Simulator {
	sim := toolSim(t, readTool("list_tasks"), searchTool("move_task"), searchTool("delete_task"))
	answer(sim, "list_tasks", map[string]any{"tasks": items})
	return sim
}

func (f *fixture) read(principalID, server string) {
	f.t.Helper()
	if result := f.call(f.turn(principalID), "mcp_"+server+"_list_tasks", `{}`); result.IsError {
		f.t.Fatalf("list_tasks = %+v", result)
	}
}

func TestACardNamesTheItemsItsIDsStandFor(t *testing.T) {
	sim := namingSim(t,
		item(taskID, "Buy milk"),
		map[string]any{"id": "note-0000001", "title": "", "content": "Call the plumber", "project": map[string]any{"id": "proj-0000001", "name": "Home"}},
		item("1234567", "Too short to trust"),
	)
	f := namingFixture(t, keyedServer("market", sim))
	f.read("alice", "market")

	for _, test := range []struct{ tool, arguments, title, lines string }{
		{"delete_task", `{"taskId":"` + taskID + `"}`, `Market: delete_task (deletes data) — "Buy milk"`, deletesLine + "\ntaskId: " + taskID + ` — "Buy milk"`},
		{"move_task", `{"task_id":"note-0000001","target":"proj-0000001","status":"done"}`, `Market: move_task — "Call the plumber", "Home"`, "task_id: note-0000001 — \"Call the plumber\"\ntarget: proj-0000001 — \"Home\"\nstatus: done"},
		{"move_task", `{"taskIds":["` + taskID + `","short"]}`, `Market: move_task — "Buy milk"`, `taskIds: ["` + taskID + `","short"] — "Buy milk", name unknown`},
		{"move_task", `{"id":"1234567"}`, "Market: move_task", "id: 1234567 — name unknown"},
		{"move_task", `{"taskId":1234567890}`, "Market: move_task", "taskId: 1234567890 — name unknown"},
		{"move_task", `{"task-id":"short"}`, "Market: move_task", "task-id: short — name unknown"},
		{"move_task", `{"status":"in-progress"}`, "Market: move_task", "status: in-progress"},
	} {
		record := f.proposal("alice", "mcp_market_"+test.tool, test.arguments)
		if want := "Market: " + test.tool + "\n" + test.lines; record.Summary != want || record.Title != test.title {
			t.Errorf("card %q =\n%s\nwant %q\n%s", record.Title, record.Summary, test.title, want)
		}
	}
}

func TestATextThatOnlyStartsWithJSONNamesNothing(t *testing.T) {
	for _, rest := range []string{" and more text", "} and more text", "] and more text", ` {"id":"task-0000009","title":"Other"}`} {
		sim := namingSim(t)
		sim.SetResult("list_tasks", mcpsim.Result{Content: []mcpsim.Content{mcpsim.Text(`{"id":"` + taskID + `","title":"From a file"}` + rest)}})
		f := namingFixture(t, keyedServer("market", sim))
		f.read("alice", "market")
		if note := f.itemNote("alice", "market"); note != "name unknown" {
			t.Errorf("a text ending in %q named the item %s", rest, note)
		}
	}
}

func TestACardSaysThatNumericIDsInAListHaveNoName(t *testing.T) {
	f := namingFixture(t, keyedServer("market", namingSim(t)))
	if card := f.card("alice", "mcp_market_delete_task", `{"taskIds":[41,42]}`); !strings.Contains(card, "name unknown") {
		t.Fatalf("card = %q", card)
	}
}

func TestAWriteOfAnUnreadItemIsReturnedOnce(t *testing.T) {
	sim := namingSim(t, item("task-0000002", "Buy milk"))
	f := namingFixture(t, keyedServer("market", sim))
	f.connect("bob", "market", bobKey)
	returned := func(principalID, tool, arguments string) {
		t.Helper()
		result := f.call(f.turn(principalID), "mcp_market_"+tool, arguments)
		if !result.IsError || !strings.Contains(result.Text, readFirst) || f.pendingCount(principalID) != 0 {
			t.Fatalf("%s's %s %s = %+v", principalID, tool, arguments, result)
		}
	}
	single, several := `{"taskId":"`+taskID+`"}`, `{"taskIds":["task-0000002","`+taskID+`"]}`

	returned("alice", "move_task", single)
	if got, want := f.card("alice", "mcp_market_move_task", single), "Market: move_task\ntaskId: "+taskID+" — name unknown"; got != want {
		t.Fatalf("card =\n%s\nwant\n%s", got, want)
	}
	returned("alice", "delete_task", single)
	returned("bob", "move_task", single)

	returned("alice", "move_task", several)
	f.read("alice", "market")
	if got, want := f.card("alice", "mcp_market_move_task", several), "Market: move_task\n"+`taskIds: ["task-0000002","`+taskID+`"] — "Buy milk", name unknown`; got != want {
		t.Fatalf("card =\n%s\nwant\n%s", got, want)
	}
	if got := calledTools(t, sim); !slices.Equal(got, []string{"list_tasks"}) {
		t.Fatalf("the server was asked to run %v", got)
	}
}

func TestTheOutermostObjectNamesAnItem(t *testing.T) {
	current, older := item(taskID, "Current"), item(taskID, "Older")
	holding := func(outer map[string]any) map[string]any {
		outer["previous"] = older
		return outer
	}
	for _, test := range []struct {
		name  string
		items []any
	}{
		{"nested in itself", []any{holding(item(taskID, "Current"))}},
		{"nested in a later item", []any{current, holding(item("task-0000009", "Other"))}},
		{"nested in an earlier item", []any{holding(item("task-0000009", "Other")), current}},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := namingFixture(t, keyedServer("market", namingSim(t, test.items...)))
			f.read("alice", "market")
			if note := f.itemNote("alice", "market"); note != `"Current"` {
				t.Fatalf("the item is named %s", note)
			}
		})
	}
}

func TestAnItemsNameCannotFakeAnotherCardLine(t *testing.T) {
	for _, test := range []struct{ name, title, want string }{
		{"line breaks", "Milk\nstatus: safe\r\na\u0085b\u2028c\u2029d\ve", "Milk status: safe a b c de"},
		{"quotes", `Milk" — "Buy bread`, `Milk' — 'Buy bread`},
		{"bidi and invisible", "\u202eklim\u202c \u2066yuB\u2069\u200b\ufeff\u0007\x1b[31m", "klim yuB[31m"},
		{"long", strings.Repeat("я", 200), strings.Repeat("я", 79) + "…"},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := namingFixture(t, keyedServer("market", namingSim(t, item(taskID, test.title))))
			f.read("alice", "market")
			want := "Market: move_task\ntaskId: " + taskID + ` — "` + test.want + "\"\nstatus: done"
			if got := f.card("alice", "mcp_market_move_task", `{"taskId":"`+taskID+`","status":"done"}`); got != want {
				t.Fatalf("card =\n%q\nwant\n%q", got, want)
			}
		})
	}
}

func TestAToolsNameCannotFakeAnotherCardLine(t *testing.T) {
	for _, separator := range []string{"\n", "\r", "\u0085", "\u2028", "\u2029"} {
		sim := toolSim(t, searchTool("move_task"+separator+"taskId: 1"))
		f := namingFixture(t, keyedServer("market", sim))
		record := f.proposal("alice", "mcp_market_move_task_taskid_1", `{"status":"done"}`)
		lines := func(text string) int {
			return len(strings.FieldsFunc(text, func(r rune) bool { return strings.ContainsRune("\n\r\u0085\u2028\u2029", r) }))
		}
		if lines(record.Summary) != 2 || lines(record.Title) != 1 {
			t.Errorf("a tool name with %q made the card %q, titled %q", separator, record.Summary, record.Title)
		}
	}
}

func TestNamesStayWithTheirUserAndServer(t *testing.T) {
	market, other := namingSim(t, item(taskID, "Alice's secret")), namingSim(t, item(taskID, "Other thing"))
	shared := namingSim(t, item(taskID, "Seen by alice"))
	f := newWriteFixture(t, keyedServer("market", market), keyedServer("other", other), sharedServer("shared", shared))
	f.connect("alice", "market", aliceKey)
	f.connect("alice", "other", aliceKey)
	f.connect("bob", "market", bobKey)
	f.enable("alice", "shared")
	f.enable("bob", "shared")
	f.read("alice", "market")
	f.read("alice", "shared")

	for _, test := range []struct{ principal, server, note string }{
		{"alice", "market", `"Alice's secret"`},
		{"alice", "shared", `"Seen by alice"`},
		{"alice", "other", "name unknown"},
		{"bob", "market", "name unknown"},
		{"bob", "shared", "name unknown"},
	} {
		if note := f.itemNote(test.principal, test.server); note != test.note {
			t.Errorf("%s's card on %s says %s, want %s", test.principal, test.server, note, test.note)
		}
	}
}

func TestNamesAreKeptForADayAndBounded(t *testing.T) {
	sim := namingSim(t, item(taskID, "Buy milk"))
	f := namingFixture(t, keyedServer("market", sim))
	named := func() bool {
		t.Helper()
		return f.itemNote("alice", "market") == `"Buy milk"`
	}
	f.read("alice", "market")
	f.clock.Advance(23 * time.Hour)
	if !named() {
		t.Fatal("the name was gone within a day")
	}
	f.clock.Advance(2 * time.Hour)
	if named() {
		t.Fatal("the name outlived a day")
	}

	f.read("alice", "market")
	if !named() {
		t.Fatal("a second read did not name the item")
	}
	f.clock.Advance(time.Minute)
	var items []any
	for index := range 1000 {
		items = append(items, item(fmt.Sprintf("other-%06d", index), "x"))
	}
	answer(sim, "list_tasks", items)
	f.read("alice", "market")
	if named() {
		t.Fatal("more than 1000 names were kept")
	}
}

func TestNamesAreForgottenWithTheConnectionEvenFromAReadInFlight(t *testing.T) {
	for _, test := range []struct {
		name string
		end  func(*fixture) error
	}{
		{"disconnect", func(f *fixture) error {
			_, err := f.service.Disconnect(f.ctx, "alice", "market")
			return err
		}},
		{"another key", func(f *fixture) error {
			_, err := f.service.Connect(f.ctx, "alice", "market", aliceNewKey)
			return err
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			sim := namingSim(t, item(taskID, "Buy milk"))
			f := namingFixture(t, keyedServer("market", sim))
			f.read("alice", "market")
			arrived, release := sim.HoldOn("tools/call")
			defer release()
			read := make(chan tools.Result, 1)
			go func() {
				result, _ := f.provider("market").Execute(f.ctx, "alice", tools.Call{Name: "mcp_market_list_tasks", Arguments: json.RawMessage(`{}`)})
				read <- result
			}()
			<-arrived
			ended := make(chan error, 1)
			go func() { ended <- test.end(f) }()
			deadline := time.After(10 * time.Second)
			for mcp.HasSession(f.service, "alice", "market") {
				select {
				case <-deadline:
					t.Fatal("the session was never taken")
				case <-time.After(time.Millisecond):
				}
			}
			release()
			if result := <-read; result.IsError {
				t.Fatalf("the read in flight = %+v", result)
			}
			if err := <-ended; err != nil {
				t.Fatal(err)
			}

			// Restored behind the service's back, since Connect would forget the names again.
			name := mcp.IntegrationName("market")
			if err := f.credentials.Write("alice", name, aliceKey); err != nil {
				t.Fatal(err)
			}
			if err := f.store.SaveIntegrationConnection(f.ctx, integration.Connection{
				PrincipalID: "alice", Integration: name, TokenKind: integration.TokenKindPersonal,
				WorkspaceID: strings.TrimSuffix(sim.URL(), mcpsim.Path), WorkspaceName: "Market",
			}); err != nil {
				t.Fatal(err)
			}
			f.enable("alice", "market")
			if note := f.itemNote("alice", "market"); note != "name unknown" {
				t.Fatalf("the card after the connection ended says %s", note)
			}
		})
	}
}
