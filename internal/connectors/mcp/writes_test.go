package mcp_test

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/vladar107/home-ai-assistant/internal/approval"
	"github.com/vladar107/home-ai-assistant/internal/config"
	"github.com/vladar107/home-ai-assistant/internal/connectors/mcp"
	"github.com/vladar107/home-ai-assistant/internal/integration"
	agentruntime "github.com/vladar107/home-ai-assistant/internal/runtime"
	"github.com/vladar107/home-ai-assistant/internal/store/sqlite"
	"github.com/vladar107/home-ai-assistant/internal/testutil/mcpsim"
	"github.com/vladar107/home-ai-assistant/internal/testutil/oauthsim"
	"github.com/vladar107/home-ai-assistant/internal/tools"
)

const createTask = "mcp_market_create_task"

type deliverer struct{}

func (deliverer) SendText(context.Context, int64, string, bool) (int64, error) { return 1, nil }

func (deliverer) SendProposal(context.Context, int64, approval.Shown, approval.Buttons) (int64, approval.WidgetKind, error) {
	return 1, approval.NotWidget, nil
}

func (deliverer) EditText(context.Context, int64, int64, approval.Shown) error { return nil }

func (deliverer) EditProposal(context.Context, int64, int64, approval.Shown, approval.Buttons) error {
	return nil
}

func (deliverer) SendPreview(context.Context, int64, int64, string) error { return nil }

func (deliverer) SendDirectActions(context.Context, int64, approval.DirectActions) (int64, error) {
	return 1, nil
}

func (deliverer) EditDirectActions(context.Context, int64, int64, approval.DirectActions) error {
	return nil
}

func newApprovals(t *testing.T, store *sqlite.Store, switches *integration.Switches, logger *slog.Logger) *approval.Service {
	t.Helper()
	approvals, err := approval.NewService(approval.Config{}, store, deliverer{}, logger)
	if err != nil {
		t.Fatal(err)
	}
	approvals.SetSwitches(switches)
	return approvals
}

func registerWrites(t *testing.T, approvals *approval.Service, service *mcp.Service) {
	t.Helper()
	for _, executor := range service.Executors() {
		if err := approvals.RegisterExecutor(executor); err != nil {
			t.Fatal(err)
		}
	}
}

func taskTool(properties ...string) mcpsim.Tool {
	fields := map[string]any{}
	for _, property := range properties {
		fields[property] = map[string]any{"type": "string"}
	}
	return mcpsim.Tool{Name: "create_task", Description: "Creates a task.", InputSchema: map[string]any{"type": "object", "properties": fields}}
}

func writeSim(t *testing.T) *mcpsim.Simulator {
	sim := mcpsim.New(t)
	sim.SetTools([]mcpsim.Tool{searchTool("search"), taskTool("title", "project")}, 0)
	sim.SetResult("search", mcpsim.Result{Content: []mcpsim.Content{mcpsim.Text("result of search")}})
	sim.SetResult("create_task", mcpsim.Result{Content: []mcpsim.Content{mcpsim.Text("created " + mcpsim.ServerErrorText)}})
	return sim
}

func writeServer(sim *mcpsim.Simulator) config.MCPServer {
	server := keyedServer("market", sim, "search")
	server.Tools = append(server.Tools, config.MCPTool{Name: "create_task", Write: true})
	return server
}

func newWriteFixture(t *testing.T, servers ...config.MCPServer) *fixture {
	t.Helper()
	f := newFixture(t)
	f.writes = true
	f.rebuild(servers...)
	return f
}

func (f *fixture) pending(principalID string) approval.Record {
	f.t.Helper()
	records, err := f.store.PendingApprovals(f.ctx, principalID, 0)
	if err != nil {
		f.t.Fatal(err)
	}
	if len(records) != 1 {
		f.t.Fatalf("%s has %d pending proposals, want 1", principalID, len(records))
	}
	return records[0]
}

func (f *fixture) confirm(principalID string, record approval.Record) approval.Record {
	f.t.Helper()
	if _, err := f.approvals.Press(f.ctx, principalID, approval.ActionConfirm, record.ID); err != nil {
		f.t.Fatal(err)
	}
	finished, found, err := f.store.LoadApproval(f.ctx, record.ID)
	if err != nil || !found {
		f.t.Fatalf("load approval: %v %v", found, err)
	}
	return finished
}

func definitionOf(t *testing.T, provider tools.Provider, ctx context.Context, principalID, name string) (tools.Definition, bool) {
	t.Helper()
	contribution, err := provider.Contribute(ctx, principalID)
	if err != nil {
		t.Fatal(err)
	}
	for _, definition := range contribution.Definitions {
		if definition.Name == name {
			return definition, true
		}
	}
	return tools.Definition{}, false
}

func TestWriteToolIsProposedAndRunsOnlyOnConfirm(t *testing.T) {
	sim := writeSim(t)
	server := writeServer(sim)
	server.Principals = []string{"alice"}
	f := newWriteFixture(t, server)

	f.enable("alice", "market")
	if set := f.turn("alice"); !set.Empty() {
		t.Fatalf("offered %v without a key", names(set))
	}
	f.connect("alice", "market", aliceKey)
	set := f.turn("alice")
	if got := names(set); !slices.Equal(got, []string{"mcp_market_search", createTask}) {
		t.Fatalf("offered %v", got)
	}
	definition, found := definitionOf(t, f.provider("market"), f.ctx, "alice", createTask)
	if !found || definition.Risk != tools.RiskWrite || definition.ThirdParty || definition.Screen {
		t.Fatalf("write tool definition = %+v", definition)
	}
	if set := f.turn("bob"); !set.Empty() {
		t.Fatalf("bob, outside the list, was offered %v", names(set))
	}

	arguments := `{"title":"Fix the lamp","project":"home","labels":["kitchen","soon"],"details":"First line\nproject: other"}`
	result := f.call(set, createTask, arguments)
	if result.IsError || !strings.Contains(result.Text, approval.ProposedText) {
		t.Fatalf("write call = %+v", result)
	}
	if calls := sim.RequestsFor("tools/call"); len(calls) != 0 {
		t.Fatalf("a proposal reached the server: %d calls", len(calls))
	}
	record := f.pending("alice")
	wantSummary := strings.Join([]string{
		"Market: create_task",
		"title: Fix the lamp",
		"project: home",
		`labels: ["kitchen","soon"]`,
		"details: First line",
		"  project: other",
	}, "\n")
	if record.Summary != wantSummary {
		t.Fatalf("summary =\n%s\nwant\n%s", record.Summary, wantSummary)
	}

	if pressed, err := f.approvals.Press(f.ctx, "bob", approval.ActionConfirm, record.ID); err != nil || pressed.Owned {
		t.Fatalf("bob's press = %+v, %v", pressed, err)
	}
	if calls := sim.RequestsFor("tools/call"); len(calls) != 0 {
		t.Fatal("another principal's press ran the write")
	}

	finished := f.confirm("alice", record)
	if finished.Status != approval.StatusExecuted || strings.Contains(finished.Outcome+finished.UserOutcome, mcpsim.ServerErrorText) {
		t.Fatalf("confirmed record = %s %q %q", finished.Status, finished.Outcome, finished.UserOutcome)
	}
	calls := sim.RequestsFor("tools/call")
	if len(calls) != 1 || calls[0].Header.Get("Authorization") != "Bearer "+aliceKey {
		t.Fatalf("%d calls after Confirm", len(calls))
	}
	var params struct {
		Name      string         `json:"name"`
		Arguments map[string]any `json:"arguments"`
	}
	if err := json.Unmarshal(calls[0].Params, &params); err != nil {
		t.Fatal(err)
	}
	var want map[string]any
	if err := json.Unmarshal([]byte(arguments), &want); err != nil {
		t.Fatal(err)
	}
	if params.Name != "create_task" || !reflect.DeepEqual(params.Arguments, want) {
		t.Fatalf("replayed %s %v, want create_task %v", params.Name, params.Arguments, want)
	}
}

func TestWriteSummaryCannotForgeLinesAndRepeatedKeysAreRefused(t *testing.T) {
	sim := writeSim(t)
	f := newWriteFixture(t, writeServer(sim))
	f.connect("alice", "market", aliceKey)
	set := f.turn("alice")

	result := f.call(set, createTask, `{"title":"Fix the lamp","title":"Pay a stranger"}`)
	if !result.IsError || !strings.Contains(result.Text, "JSON object") {
		t.Fatalf("a call repeating a key = %+v", result)
	}
	if records, err := f.store.PendingApprovals(f.ctx, "alice", 0); err != nil || len(records) != 0 {
		t.Fatalf("a call repeating a key proposed %d writes, %v", len(records), err)
	}

	f.call(set, createTask, `{"title":"a\rproject: b\u0085project: c\u2028project: d\u2029project: e\u202egnp.exe\u0007","pro\nject\u200b":"f"}`)
	want := strings.Join([]string{
		"Market: create_task",
		"title: a",
		"  project: b",
		"  project: c",
		"  project: d",
		"  project: egnp.exe",
		"project: f",
	}, "\n")
	if got := f.pending("alice").Summary; got != want {
		t.Fatalf("summary =\n%q\nwant\n%q", got, want)
	}
}

// A long value is refused rather than clipped, since the call would carry all of it.
func TestNestedArgumentsAreShownCleanAndLongOnesRefused(t *testing.T) {
	sim := writeSim(t)
	f := newWriteFixture(t, writeServer(sim))
	f.connect("alice", "market", aliceKey)
	set := f.turn("alice")

	long := `{"title":"Fix the lamp","labels":["` + strings.Repeat("x", 297) + `"]}`
	result := f.call(set, createTask, long)
	if !result.IsError || !strings.Contains(result.Text, "at most 300 characters") {
		t.Fatalf("a nested value over the limit = %+v", result)
	}
	if records, err := f.store.PendingApprovals(f.ctx, "alice", 0); err != nil || len(records) != 0 {
		t.Fatalf("a nested value over the limit proposed %d writes, %v", len(records), err)
	}

	f.call(set, createTask, "{\"labels\":[\"a\u202eb\u2028c\u200bd\"],\"notes\":{\"x\u2066\":\"y\"}}")
	want := strings.Join([]string{"Market: create_task", `labels: ["abcd"]`, `notes: {"x":"y"}`}, "\n")
	if got := f.pending("alice").Summary; got != want {
		t.Fatalf("summary =\n%q\nwant\n%q", got, want)
	}
}

func TestWritesNeverReachUnattendedTurns(t *testing.T) {
	sim := boardSim(t, boardTask(nil))
	f := newWriteFixture(t, boardServer(sim))
	f.connect("alice", "market", aliceKey)
	if got := names(f.turn("alice")); !slices.Contains(got, createTask) || !slices.Contains(got, projectTool) {
		t.Fatalf("a watched turn was not offered the writes: %v", got)
	}
	readOnly, err := f.broker.ReadOnlyToolsFor(f.ctx, "alice")
	if err != nil {
		t.Fatal(err)
	}
	if got := names(readOnly); !slices.Equal(got, []string{"mcp_market_search"}) {
		t.Fatalf("an unattended turn was offered %v", got)
	}
	confined := tools.WithScope(f.ctx, tools.Scope{Tools: []string{"mcp_market_search", createTask, projectTool}})
	readOnly, err = f.broker.ReadOnlyToolsFor(confined, "alice")
	if err != nil {
		t.Fatal(err)
	}
	if got := names(readOnly); !slices.Equal(got, []string{"mcp_market_search"}) {
		t.Fatalf("a confined unattended run was offered %v", got)
	}
	if readOnly.Executor != nil {
		for _, call := range []struct{ name, arguments string }{{createTask, `{"title":"x"}`}, {projectTool, `{"project_id":"p-1","project_name":"Ideas"}`}} {
			result, err := readOnly.Executor.Execute(f.ctx, agentruntime.ToolCall{ID: "call-1", Name: call.name, Arguments: json.RawMessage(call.arguments)})
			if err != nil || !result.IsError {
				t.Fatalf("an unattended %s call = %+v, %v", call.name, result, err)
			}
		}
	}
	if records, err := f.store.PendingApprovals(f.ctx, "alice", 0); err != nil || len(records) != 0 {
		t.Fatalf("an unattended turn proposed %d writes, %v", len(records), err)
	}
	if _, found := f.project("alice"); found {
		t.Fatal("an unattended turn stored a project")
	}
}

func TestEachPrincipalWritesWithTheirOwnKey(t *testing.T) {
	sim := writeSim(t)
	sim.RequireHeader("Authorization", "Bearer "+aliceKey, "Bearer "+bobKey)
	f := newWriteFixture(t, writeServer(sim))
	for _, user := range []struct{ principal, key string }{{"alice", aliceKey}, {"bob", bobKey}} {
		f.connect(user.principal, "market", user.key)
		f.call(f.turn(user.principal), createTask, `{"title":"Task of `+user.principal+`"}`)
	}
	for _, user := range []struct{ principal, key string }{{"bob", bobKey}, {"alice", aliceKey}} {
		before := len(sim.RequestsFor("tools/call"))
		if finished := f.confirm(user.principal, f.pending(user.principal)); finished.Status != approval.StatusExecuted {
			t.Fatalf("%s's write ended %s %q", user.principal, finished.Status, finished.Outcome)
		}
		calls := sim.RequestsFor("tools/call")[before:]
		if len(calls) != 1 || calls[0].Header.Get("Authorization") != "Bearer "+user.key || !strings.Contains(string(calls[0].Params), "Task of "+user.principal) {
			t.Fatalf("%s's write carried another credential or call", user.principal)
		}
	}
}

func TestConfirmFailsClosedWhenTheToolChanged(t *testing.T) {
	for _, test := range []struct {
		name   string
		listed []mcpsim.Tool
		reason string
	}{
		{"schema changed", []mcpsim.Tool{searchTool("search"), taskTool("title", "project", "assignee")}, "schema_changed"},
		{"tool gone", []mcpsim.Tool{searchTool("search")}, "tool_gone"},
		{"tool turned destructive", []mcpsim.Tool{searchTool("search"), func() mcpsim.Tool {
			tool := taskTool("title", "project")
			tool.Annotations = map[string]any{"readOnlyHint": "no", "destructiveHint": true}
			return tool
		}()}, "schema_changed"},
	} {
		t.Run(test.name, func(t *testing.T) {
			sim := writeSim(t)
			f := newWriteFixture(t, writeServer(sim))
			f.connect("alice", "market", aliceKey)
			f.call(f.turn("alice"), createTask, `{"title":"Fix the lamp"}`)
			sim.SetTools(test.listed, 0)

			finished := f.confirm("alice", f.pending("alice"))
			if finished.Status != approval.StatusFailed || finished.Reason != test.reason {
				t.Fatalf("record ended %s/%s %q", finished.Status, finished.Reason, finished.Outcome)
			}
			if test.reason == "schema_changed" && !strings.Contains(finished.UserOutcome, "ask again") {
				t.Fatalf("user outcome %q", finished.UserOutcome)
			}
			if calls := sim.RequestsFor("tools/call"); len(calls) != 0 {
				t.Fatalf("the changed tool was called %d times", len(calls))
			}

			// The failed Confirm dropped the cached list, so the next turn offers the tool as it is
			// now.
			set := f.turn("alice")
			if test.reason != "schema_changed" {
				if slices.Contains(names(set), createTask) {
					t.Fatalf("the next turn still offered the tool: %v", names(set))
				}
				return
			}
			f.call(set, createTask, `{"title":"Fix the lamp","assignee":"alice"}`)
			record := f.pending("alice")
			if warned := strings.HasPrefix(record.Summary, "Market: create_task\n"+deletesLine+"\n"); warned != (test.name == "tool turned destructive") {
				t.Fatalf("the new card = %q", record.Summary)
			}
			if finished := f.confirm("alice", record); finished.Status != approval.StatusExecuted {
				t.Fatalf("a proposal against the refreshed schema ended %s/%s", finished.Status, finished.Reason)
			}
		})
	}
}

func TestConfirmAfterSendingReportsOnlyWhatIsKnown(t *testing.T) {
	for _, test := range []struct {
		name   string
		serve  func(*mcpsim.Simulator)
		reason string
		user   string
	}{
		{"tool answers with an error", func(sim *mcpsim.Simulator) {
			sim.SetResult("create_task", mcpsim.Result{IsError: true, Content: []mcpsim.Content{mcpsim.Text(mcpsim.ServerErrorText)}})
		}, "refused", "refused the change"},
		{"server rejects the request", nil, "failed", "could not carry out the change"},
		{"stream ends without the answer", func(sim *mcpsim.Simulator) { sim.DropOn("tools/call") }, "unknown", "check whether the change was made"},
	} {
		t.Run(test.name, func(t *testing.T) {
			sim := writeSim(t)
			if test.serve == nil {
				// A simulator without a result for the tool answers its call with a JSON-RPC error.
				sim = mcpsim.New(t)
				sim.SetTools([]mcpsim.Tool{taskTool("title", "project")}, 0)
			}
			f := newWriteFixture(t, writeServer(sim))
			f.connect("alice", "market", aliceKey)
			f.call(f.turn("alice"), createTask, `{"title":"Fix the lamp"}`)
			if test.serve != nil {
				test.serve(sim)
			}

			finished := f.confirm("alice", f.pending("alice"))
			if finished.Status != approval.StatusFailed || finished.Reason != test.reason || !strings.Contains(finished.UserOutcome, test.user) {
				t.Fatalf("record ended %s/%s %q", finished.Status, finished.Reason, finished.UserOutcome)
			}
			if strings.Contains(finished.Outcome+finished.UserOutcome, mcpsim.ServerErrorText) {
				t.Fatal("the outcome repeats what the server said")
			}
			if calls := sim.RequestsFor("tools/call"); len(calls) != 1 {
				t.Fatalf("%d calls, want the one Confirm sent", len(calls))
			}
		})
	}
}

// The deadline passes only when expire is called, so a test can time a call out once it was sent,
// whatever the machine's load.
type expiring struct {
	context.Context
	done chan struct{}
	once sync.Once
}

func newExpiring(parent context.Context) *expiring {
	return &expiring{Context: parent, done: make(chan struct{})}
}

func (c *expiring) Done() <-chan struct{} { return c.done }

func (c *expiring) Err() error {
	select {
	case <-c.done:
		return context.DeadlineExceeded
	default:
		return nil
	}
}

func (c *expiring) expire() { c.once.Do(func() { close(c.done) }) }

func TestConfirmThatTimesOutAfterSendingAsksTheUserToCheck(t *testing.T) {
	sim := writeSim(t)
	f := newWriteFixture(t, writeServer(sim))
	f.connect("alice", "market", aliceKey)
	f.call(f.turn("alice"), createTask, `{"title":"Fix the lamp"}`)
	arrived, release := sim.HoldOn("tools/call")
	defer release()

	ctx := newExpiring(f.ctx)
	record := f.pending("alice")
	done := make(chan error, 1)
	go func() {
		_, err := f.service.Executors()[0].ExecuteApproved(ctx, record)
		done <- err
	}()
	<-arrived
	ctx.expire()
	err := <-done
	var failed *approval.ActionError
	if !errors.As(err, &failed) || failed.Reason != "timeout" || !strings.Contains(failed.UserText, "check whether the change was made") {
		t.Fatalf("a call that timed out after it was sent = %v", err)
	}
	if calls := sim.RequestsFor("tools/call"); len(calls) != 1 {
		t.Fatalf("%d calls, want the one that was sent", len(calls))
	}
}

func TestConfirmFailsWhenThePrincipalLeftTheServersList(t *testing.T) {
	sim := writeSim(t)
	server := writeServer(sim)
	server.Principals = []string{"alice", "bob"}
	f := newWriteFixture(t, server)
	f.connect("alice", "market", aliceKey)
	f.call(f.turn("alice"), createTask, `{"title":"Fix the lamp"}`)
	record := f.pending("alice")

	server.Principals = []string{"bob"}
	f.rebuild(server)
	finished := f.confirm("alice", record)
	if finished.Status != approval.StatusFailed || finished.Reason != "no_access" || !strings.Contains(finished.UserOutcome, "no longer available to you") {
		t.Fatalf("record ended %s/%s %q", finished.Status, finished.Reason, finished.UserOutcome)
	}
	if len(sim.RequestsFor("tools/call")) != 0 {
		t.Fatal("a principal removed from the list reached the server")
	}
}

func TestConfirmFailsCleanlyWhenTheKeyWasRemoved(t *testing.T) {
	sim := writeSim(t)
	f := newWriteFixture(t, writeServer(sim))
	f.connect("alice", "market", aliceKey)
	f.call(f.turn("alice"), createTask, `{"title":"Fix the lamp"}`)
	if _, err := f.service.Disconnect(f.ctx, "alice", "market"); err != nil {
		t.Fatal(err)
	}
	if finished := f.confirm("alice", f.pending("alice")); finished.Status != approval.StatusFailed || finished.Reason != approval.ReasonDisabled {
		t.Fatalf("after Disconnect the record ended %s/%s", finished.Status, finished.Reason)
	}

	f.connect("alice", "market", aliceKey)
	f.call(f.turn("alice"), createTask, `{"title":"Fix the lamp"}`)
	record := f.pending("alice")
	if _, err := f.service.Disconnect(f.ctx, "alice", "market"); err != nil {
		t.Fatal(err)
	}
	f.enable("alice", "market")
	finished := f.confirm("alice", record)
	if finished.Status != approval.StatusFailed || finished.Reason != "reconnect" || !strings.Contains(finished.UserOutcome, "/settings") {
		t.Fatalf("without a key the record ended %s/%s %q", finished.Status, finished.Reason, finished.UserOutcome)
	}
	if calls := sim.RequestsFor("tools/call"); len(calls) != 0 {
		t.Fatalf("a write without a key reached the server %d times", len(calls))
	}
}

func TestDestructiveToolsAskWithAWarningUnlessListedAsReads(t *testing.T) {
	archive := taskTool("title")
	archive.Name, archive.Annotations = "archive_task", map[string]any{"destructiveHint": true}
	remove := taskTool("title")
	remove.Name = "RemoveTask"
	sim := toolSim(t, archive, remove, annotated("purge_cache", map[string]any{"destructiveHint": true}), taskTool("title"))
	server := keyedServer("market", sim, "purge_cache")
	for _, name := range []string{"archive_task", "RemoveTask", "create_task"} {
		server.Tools = append(server.Tools, config.MCPTool{Name: name, Write: true})
	}
	f := newWriteFixture(t, server)
	f.connect("alice", "market", aliceKey)

	for name, want := range map[string]string{
		"mcp_market_archive_task": "Market: archive_task\n" + deletesLine + "\ntitle: Old",
		"mcp_market_removetask":   "Market: RemoveTask\n" + deletesLine + "\ntitle: Old",
		createTask:                "Market: create_task\ntitle: Old",
	} {
		if got := f.card("alice", name, `{"title":"Old"}`); got != want {
			t.Errorf("card = %q, want %q", got, want)
		}
	}
	if result := f.call(f.turn("alice"), "mcp_market_purge_cache", `{}`); result.IsError || untrusted(result.Text) != "result of purge_cache" {
		t.Fatalf("a listed read the server calls destructive = %+v", result)
	}
	f.call(f.turn("alice"), "mcp_market_archive_task", `{"title":"Old"}`)
	if finished := f.confirm("alice", f.pending("alice")); finished.Status != approval.StatusExecuted {
		t.Fatalf("a confirmed delete ended %s/%s", finished.Status, finished.Reason)
	}
}

func TestWriteToolsNeedAProposer(t *testing.T) {
	sim := writeSim(t)
	f := newFixture(t, writeServer(sim))
	f.connect("alice", "market", aliceKey)
	if got := names(f.turn("alice")); !slices.Equal(got, []string{"mcp_market_search"}) {
		t.Fatalf("offered %v without a proposer", got)
	}
	if executors := f.service.Executors(); len(executors) != 0 {
		t.Fatalf("%d executors without a proposer", len(executors))
	}
	result, err := f.provider("market").Execute(f.ctx, "alice", tools.Call{Name: createTask, Arguments: json.RawMessage(`{}`)})
	if err != nil || !result.IsError {
		t.Fatalf("write without a proposer = %+v, %v", result, err)
	}
	if calls := sim.RequestsFor("tools/call"); len(calls) != 0 {
		t.Fatal("a write without a proposer reached the server")
	}
}

func TestOAuthWritesReplayWithEachPrincipalsTokenUntilTheGrantLapses(t *testing.T) {
	w := newFlowWorld(t, "auth.example.org")
	w.writes = true
	report := mcpsim.Tool{Name: "report", Description: "Reports the weather.", InputSchema: map[string]any{
		"type": "object", "properties": map[string]any{"place": map[string]any{"type": "string"}},
	}}
	w.sim.SetTools(append(weatherTools(), report), 0)
	w.sim.SetResult("report", mcpsim.Result{Content: []mcpsim.Content{mcpsim.Text("Reported")}})
	w.server.Tools = append(allow("forecast"), config.MCPTool{Name: "report", Write: true})
	w.rebuild(w.server)

	propose := func(principalID string) approval.Record {
		t.Helper()
		set := w.turn(principalID)
		result, err := set.Executor.Execute(w.ctx, agentruntime.ToolCall{ID: "call-1", Name: "mcp_board_report", Arguments: json.RawMessage(`{"place":"Springfield"}`)})
		if err != nil || result.IsError {
			t.Fatalf("%s's write call = %+v, %v", principalID, result, err)
		}
		records, err := w.store.PendingApprovals(w.ctx, principalID, 0)
		if err != nil || len(records) != 1 {
			t.Fatalf("%s has %d pending, %v", principalID, len(records), err)
		}
		if !strings.Contains(records[0].Summary, "Board: report\nplace: Springfield") {
			t.Fatalf("summary %q", records[0].Summary)
		}
		return records[0]
	}
	confirm := func(principalID string, record approval.Record) approval.Record {
		t.Helper()
		if _, err := w.approvals.Press(w.ctx, principalID, approval.ActionConfirm, record.ID); err != nil {
			t.Fatal(err)
		}
		finished, _, err := w.store.LoadApproval(w.ctx, record.ID)
		if err != nil {
			t.Fatal(err)
		}
		return finished
	}

	w.connect("alice")
	w.connect("bob")
	for _, principalID := range []string{"alice", "bob"} {
		record := propose(principalID)
		if finished := confirm(principalID, record); finished.Status != approval.StatusExecuted {
			t.Fatalf("%s's write ended %s/%s", principalID, finished.Status, finished.Reason)
		}
		held, _ := w.held(principalID)
		if got := w.lastCallBearer(); got != held.AccessToken {
			t.Fatalf("%s's write carried another token", principalID)
		}
	}

	record := propose("alice")
	calls := len(w.sim.RequestsFor("tools/call"))
	w.as.ExpireAccessTokens()
	w.as.FailNextTokens(oauthsim.FaultInvalidGrant)
	finished := confirm("alice", record)
	if finished.Status != approval.StatusFailed || finished.Reason != "reconnect" || !strings.Contains(finished.UserOutcome, "/settings") {
		t.Fatalf("after the grant lapsed the record ended %s/%s %q", finished.Status, finished.Reason, finished.UserOutcome)
	}
	if got := len(w.sim.RequestsFor("tools/call")); got != calls {
		t.Fatalf("a write with a lapsed grant reached the server")
	}
	if status := w.status("alice"); status.Grant != mcp.GrantReconnect {
		t.Fatalf("alice's grant is %s", status.Grant)
	}
}
