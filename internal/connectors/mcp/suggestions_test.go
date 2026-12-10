package mcp_test

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vladar107/home-ai-assistant/internal/approval"
	"github.com/vladar107/home-ai-assistant/internal/config"
	"github.com/vladar107/home-ai-assistant/internal/integration"
	"github.com/vladar107/home-ai-assistant/internal/testutil/mcpsim"
	"github.com/vladar107/home-ai-assistant/internal/tools"
)

const projectTool = "mcp_market_set_suggestion_project"

// boardTask is a create tool shaped like a task board's: a title, a description, a project, and a
// required priority and status.
func boardTask(edit func(properties map[string]any, required []any) []any) mcpsim.Tool {
	properties := map[string]any{
		"title":       map[string]any{"type": "string"},
		"description": map[string]any{"type": "string"},
		"projectId":   map[string]any{"type": "string"},
		"priority":    map[string]any{"type": "string"},
		"status":      map[string]any{"type": "string"},
	}
	required := []any{"title", "projectId", "priority", "status"}
	if edit != nil {
		required = edit(properties, required)
	}
	return mcpsim.Tool{Name: "create_task", Description: "Creates a task.", InputSchema: map[string]any{
		"type": "object", "properties": properties, "required": required,
	}}
}

func boardSim(t *testing.T, task mcpsim.Tool) *mcpsim.Simulator {
	sim := mcpsim.New(t)
	sim.SetTools([]mcpsim.Tool{searchTool("search"), task}, 0)
	sim.SetResult("search", mcpsim.Result{Content: []mcpsim.Content{mcpsim.Text("Project p-1: Ideas")}})
	sim.SetResult("create_task", mcpsim.Result{Content: []mcpsim.Content{mcpsim.Text("created")}})
	return sim
}

func boardServer(sim *mcpsim.Simulator) config.MCPServer {
	server := writeServer(sim)
	server.Suggestions = &config.MCPSuggestions{
		Tool: "create_task", Title: "title", Details: "description", Project: "projectId",
		Constants: map[string]json.RawMessage{"status": json.RawMessage(`"to-do"`), "priority": json.RawMessage(`"low"`)},
	}
	return server
}

func (f *fixture) project(principalID string) (integration.MCPProject, bool) {
	f.t.Helper()
	project, found, err := f.store.LoadMCPProject(f.ctx, principalID, "market")
	if err != nil {
		f.t.Fatal(err)
	}
	return project, found
}

func (f *fixture) saveProject(principalID, projectID string) {
	f.t.Helper()
	if err := f.store.SaveMCPProject(f.ctx, integration.MCPProject{PrincipalID: principalID, Server: "market", ProjectID: projectID, Name: "Ideas of " + principalID}); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) suggest(principalID string) bool {
	f.t.Helper()
	proposed, err := f.service.SuggestTask(f.ctx, principalID, "Fix the lamp", "It flickers.\nSince Monday.")
	if err != nil {
		f.t.Fatal(err)
	}
	return proposed
}

func (f *fixture) pendingCount(principalID string) int {
	f.t.Helper()
	records, err := f.store.PendingApprovals(f.ctx, principalID, 0)
	if err != nil {
		f.t.Fatal(err)
	}
	return len(records)
}

func TestProjectToolIsOfferedWithAMappingAndAConnectionAndStoresPerPrincipal(t *testing.T) {
	sim := boardSim(t, boardTask(nil))
	sim.RequireHeader("Authorization", "Bearer "+aliceKey, "Bearer "+bobKey)
	f := newWriteFixture(t, boardServer(sim))

	f.enable("alice", "market")
	if set := f.turn("alice"); !set.Empty() {
		t.Fatalf("offered %v without a key", names(set))
	}
	for _, user := range []struct{ principal, key, project string }{{"alice", aliceKey, "p-alice"}, {"bob", bobKey, "p-bob"}} {
		f.connect(user.principal, "market", user.key)
		set := f.turn(user.principal)
		if got := names(set); !slices.Equal(got, []string{"mcp_market_search", createTask, projectTool}) {
			t.Fatalf("%s was offered %v", user.principal, got)
		}
		result := f.call(set, projectTool, `{"project_id":"`+user.project+`","project_name":"Ideas"}`)
		if result.IsError || !strings.Contains(result.Text, approval.ProposedText) {
			t.Fatalf("%s's project call = %+v", user.principal, result)
		}
		record := f.pending(user.principal)
		if !strings.Contains(record.Summary, `"Ideas"`) || !strings.Contains(record.Summary, user.project) {
			t.Fatalf("summary %q", record.Summary)
		}
		if _, found := f.project(user.principal); found {
			t.Fatalf("%s's project was stored before Confirm", user.principal)
		}
		if finished := f.confirm(user.principal, record); finished.Status != approval.StatusExecuted {
			t.Fatalf("%s's project choice ended %s/%s", user.principal, finished.Status, finished.Reason)
		}
	}
	for _, user := range []struct{ principal, project string }{{"alice", "p-alice"}, {"bob", "p-bob"}} {
		if project, found := f.project(user.principal); !found || project.ProjectID != user.project || project.Name != "Ideas" {
			t.Fatalf("%s's project = %+v %v", user.principal, project, found)
		}
	}
	if calls := sim.RequestsFor("tools/call"); len(calls) != 0 {
		t.Fatalf("choosing a project called the server %d times", len(calls))
	}

	without := writeServer(sim)
	f.rebuild(without)
	if got := names(f.turn("alice")); slices.Contains(got, projectTool) {
		t.Fatalf("a server without suggestions offered %v", got)
	}
}

func TestProjectToolRefusesBadArguments(t *testing.T) {
	sim := boardSim(t, boardTask(nil))
	f := newWriteFixture(t, boardServer(sim))
	f.connect("alice", "market", aliceKey)
	set := f.turn("alice")
	for _, arguments := range []string{
		`{"project_id":" ","project_name":"Ideas"}`,
		`{"project_id":"p-1","project_name":"Two\nlines"}`,
		"{\"project_id\":\"p-1\",\"project_name\":\"Ide\u202eas\"}",
		"{\"project_id\":\"p\u200b-1\",\"project_name\":\"Ideas\"}",
		`{"project_id":"` + strings.Repeat("x", 257) + `","project_name":"Ideas"}`,
	} {
		if result := f.call(set, projectTool, arguments); !result.IsError {
			t.Fatalf("%s was accepted: %+v", arguments, result)
		}
	}
	if count := f.pendingCount("alice"); count != 0 {
		t.Fatalf("bad arguments made %d proposals", count)
	}
}

func TestBrokenSuggestionsMappingDisablesSuggestionsButKeepsTheWrite(t *testing.T) {
	for _, test := range []struct {
		name   string
		edit   func(map[string]any, []any) []any
		reason string
	}{
		{"argument missing", func(properties map[string]any, required []any) []any {
			delete(properties, "description")
			return required
		}, "argument_missing"},
		{"argument not a string", func(properties map[string]any, required []any) []any {
			properties["projectId"] = map[string]any{"type": "integer"}
			return required
		}, "argument_not_string"},
		{"required argument without a constant", func(properties map[string]any, required []any) []any {
			properties["assignee"] = map[string]any{"type": "string"}
			return append(required, "assignee")
		}, "required_without_constant"},
		{"constant missing", func(properties map[string]any, required []any) []any {
			delete(properties, "status")
			return []any{"title", "projectId", "priority"}
		}, "constant_missing"},
		{"constant of another type", func(properties map[string]any, required []any) []any {
			properties["priority"] = map[string]any{"type": []any{"integer", "null"}}
			return required
		}, "constant_mistyped"},
	} {
		t.Run(test.name, func(t *testing.T) {
			sim := boardSim(t, boardTask(test.edit))
			f := newWriteFixture(t, boardServer(sim))
			f.connect("alice", "market", aliceKey)
			f.saveProject("alice", "p-1")
			if got := names(f.turn("alice")); !slices.Equal(got, []string{"mcp_market_search", createTask}) {
				t.Fatalf("offered %v", got)
			}
			if f.suggest("alice") {
				t.Fatal("a broken mapping proposed a task")
			}
			if count := f.pendingCount("alice"); count != 0 {
				t.Fatalf("a broken mapping made %d proposals", count)
			}
			logs := f.logs.String()
			if strings.Count(logs, "mcp.suggestions.disabled") != 1 || !strings.Contains(logs, "reason="+test.reason) {
				t.Fatalf("logs:\n%s", logs)
			}
			for _, line := range strings.Split(logs, "\n") {
				if strings.Contains(line, "mcp.suggestions.disabled") && strings.Contains(line, "alice") {
					t.Fatalf("the warning names the principal: %s", line)
				}
			}
		})
	}
}

func TestSuggestTaskProposesTheMappedWriteAndReplaysItWithTheUsersKey(t *testing.T) {
	sim := boardSim(t, boardTask(nil))
	sim.RequireHeader("Authorization", "Bearer "+aliceKey, "Bearer "+bobKey)
	f := newWriteFixture(t, boardServer(sim))

	if f.suggest("alice") {
		t.Fatal("proposed without a connection")
	}
	f.connect("alice", "market", aliceKey)
	if f.suggest("alice") {
		t.Fatal("proposed without a project")
	}
	f.saveProject("alice", "p-alice")
	f.connect("bob", "market", bobKey)
	if f.suggest("bob") || f.pendingCount("bob") != 0 {
		t.Fatal("bob was proposed a task into alice's project")
	}
	if !f.suggest("alice") {
		t.Fatal("no proposal with a connection and a project")
	}
	record := f.pending("alice")
	wantSummary := strings.Join([]string{
		"Market: create_task",
		"title: Fix the lamp",
		"description: It flickers.",
		"  Since Monday.",
		"projectId: p-alice",
		"priority: low",
		"status: to-do",
		"Project: Ideas of alice",
	}, "\n")
	if record.Summary != wantSummary {
		t.Fatalf("summary =\n%s\nwant\n%s", record.Summary, wantSummary)
	}
	var stored struct {
		Arguments  map[string]any `json:"arguments"`
		Schema     string         `json:"schema"`
		Suggestion bool           `json:"suggestion"`
	}
	if err := json.Unmarshal(record.Arguments, &stored); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"title": "Fix the lamp", "description": "It flickers.\nSince Monday.", "projectId": "p-alice", "priority": "low", "status": "to-do"}
	if !reflect.DeepEqual(stored.Arguments, want) || stored.Schema == "" || !stored.Suggestion {
		t.Fatalf("stored %+v", stored)
	}
	if calls := sim.RequestsFor("tools/call"); len(calls) != 0 {
		t.Fatalf("a suggestion reached the server before Confirm: %d calls", len(calls))
	}

	if pressed, err := f.approvals.Press(f.ctx, "bob", approval.ActionConfirm, record.ID); err != nil || pressed.Owned {
		t.Fatalf("bob's press on alice's suggestion = %+v, %v", pressed, err)
	}
	if calls := sim.RequestsFor("tools/call"); len(calls) != 0 {
		t.Fatal("another principal's press ran the suggestion")
	}
	if finished := f.confirm("alice", record); finished.Status != approval.StatusExecuted {
		t.Fatalf("confirmed suggestion ended %s/%s %q", finished.Status, finished.Reason, finished.UserOutcome)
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
	if params.Name != "create_task" || !reflect.DeepEqual(params.Arguments, want) {
		t.Fatalf("replayed %s %v, want create_task %v", params.Name, params.Arguments, want)
	}
}

func TestDisconnectClearsTheProject(t *testing.T) {
	sim := boardSim(t, boardTask(nil))
	f := newWriteFixture(t, boardServer(sim))
	f.connect("alice", "market", aliceKey)
	f.connect("bob", "market", bobKey)
	f.saveProject("alice", "p-alice")
	f.saveProject("bob", "p-bob")
	if _, err := f.service.Disconnect(f.ctx, "alice", "market"); err != nil {
		t.Fatal(err)
	}
	if _, found := f.project("alice"); found {
		t.Fatal("alice's project outlived her key")
	}
	if _, found := f.project("bob"); !found {
		t.Fatal("alice's disconnect cleared bob's project")
	}
	f.connect("alice", "market", aliceKey)
	if f.suggest("alice") {
		t.Fatal("a reconnect brought the old project back")
	}
}

func TestRejectedSuggestionSaysToPickTheProjectAgain(t *testing.T) {
	for _, test := range []struct {
		name   string
		answer func(*mcpsim.Simulator)
	}{
		{"error result", func(sim *mcpsim.Simulator) {
			sim.SetResult("create_task", mcpsim.Result{IsError: true, Content: []mcpsim.Content{mcpsim.Text("project " + mcpsim.ServerErrorText)}})
		}},
		{"protocol error", func(sim *mcpsim.Simulator) {
			sim.SetTools([]mcpsim.Tool{searchTool("search"), boardTask(nil)}, 0)
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			sim := mcpsim.New(t)
			sim.SetTools([]mcpsim.Tool{searchTool("search"), boardTask(nil)}, 0)
			test.answer(sim)
			f := newWriteFixture(t, boardServer(sim))
			f.connect("alice", "market", aliceKey)
			f.saveProject("alice", "p-gone")
			if !f.suggest("alice") {
				t.Fatal("no proposal")
			}
			finished := f.confirm("alice", f.pending("alice"))
			if finished.Status != approval.StatusFailed || finished.Reason != "refused" || !strings.Contains(finished.UserOutcome, "pick the project") {
				t.Fatalf("record ended %s/%s %q", finished.Status, finished.Reason, finished.UserOutcome)
			}
			if strings.Contains(finished.Outcome+finished.UserOutcome, mcpsim.ServerErrorText) {
				t.Fatal("the server's text reached the outcome")
			}

			f.call(f.turn("alice"), createTask, `{"title":"Fix the lamp","projectId":"p-gone","priority":"low","status":"to-do"}`)
			chat := f.confirm("alice", f.pending("alice"))
			if strings.Contains(chat.UserOutcome, "pick the project") {
				t.Fatalf("a chat write was told to pick the project: %q", chat.UserOutcome)
			}
		})
	}
}

func TestOAuthDisconnectClearsTheProject(t *testing.T) {
	w := newFlowWorld(t, "auth.example.org")
	w.server.Suggestions = &config.MCPSuggestions{Tool: "forecast", Title: "title", Details: "details", Project: "project"}
	w.rebuild(w.server)
	w.connect("alice")
	if err := w.store.SaveMCPProject(w.ctx, integration.MCPProject{PrincipalID: "alice", Server: w.server.Name, ProjectID: "p-1", Name: "Ideas"}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.service.DisconnectOAuth(w.ctx, "alice", w.server.Name); err != nil {
		t.Fatal(err)
	}
	if _, found, err := w.store.LoadMCPProject(w.ctx, "alice", w.server.Name); err != nil || found {
		t.Fatalf("alice's project outlived her grant: %v %v", found, err)
	}
}

// hookedProjects runs beforeSave, when set, right before a project is saved.
type hookedProjects struct {
	integration.MCPProjects
	mu         sync.Mutex
	beforeSave func()
}

func (h *hookedProjects) SaveMCPProject(ctx context.Context, project integration.MCPProject) error {
	h.mu.Lock()
	hook := h.beforeSave
	h.mu.Unlock()
	if hook != nil {
		hook()
	}
	return h.MCPProjects.SaveMCPProject(ctx, project)
}

// cleanChat reports every call as made in a chat turn that read nothing from outside.
type cleanChat struct{}

func (cleanChat) UserChatRequest(context.Context) (string, bool) { return "request-1", true }
func (cleanChat) External(context.Context, string) bool          { return false }
func (cleanChat) Exposed(context.Context, string) bool           { return false }
func (cleanChat) Suspicious(context.Context, string) bool        { return false }

func TestProjectIsStoredAtOnceInACleanChatTurn(t *testing.T) {
	sim := boardSim(t, boardTask(nil))
	f := newWriteFixture(t, boardServer(sim))
	f.approvals.SetExposure(cleanChat{})
	f.connect("alice", "market", aliceKey)
	result := f.call(f.turn("alice"), projectTool, `{"project_id":"p-1","project_name":"Ideas"}`)
	if result.IsError || strings.Contains(result.Text, approval.ProposedText) {
		t.Fatalf("project call in a clean turn = %+v", result)
	}
	if project, found := f.project("alice"); !found || project.ProjectID != "p-1" {
		t.Fatalf("alice's project = %+v %v", project, found)
	}
	if count := f.pendingCount("alice"); count != 0 {
		t.Fatalf("a clean turn left %d proposals", count)
	}
}

func TestProjectToolRefusesAPrincipalOutsideTheList(t *testing.T) {
	sim := boardSim(t, boardTask(nil))
	server := boardServer(sim)
	server.Principals = []string{"alice"}
	f := newWriteFixture(t, server)
	f.connect("alice", "market", aliceKey)
	f.turn("alice")
	result, err := f.provider("market").Execute(f.ctx, "bob", tools.Call{Name: projectTool, Arguments: json.RawMessage(`{"project_id":"p-1","project_name":"Ideas"}`)})
	if err != nil || !result.IsError {
		t.Fatalf("bob's project call = %+v, %v", result, err)
	}
	if count := f.pendingCount("bob"); count != 0 {
		t.Fatalf("bob was proposed %d project choices", count)
	}
	if _, found, _ := f.store.LoadMCPProject(f.ctx, "bob", "market"); found {
		t.Fatal("bob's project was stored")
	}
}

func TestProjectConfirmedAcrossADisconnectIsNotKept(t *testing.T) {
	sim := boardSim(t, boardTask(nil))
	f := newWriteFixture(t, boardServer(sim))
	f.connect("alice", "market", aliceKey)
	f.call(f.turn("alice"), projectTool, `{"project_id":"p-1","project_name":"Ideas"}`)
	record := f.pending("alice")
	f.projects.mu.Lock()
	f.projects.beforeSave = func() {
		if _, err := f.service.Disconnect(f.ctx, "alice", "market"); err != nil {
			t.Error(err)
		}
	}
	f.projects.mu.Unlock()
	if finished := f.confirm("alice", record); finished.Status != approval.StatusFailed || finished.Reason != "reconnect" {
		t.Fatalf("the choice ended %s/%s", finished.Status, finished.Reason)
	}
	if _, found := f.project("alice"); found {
		t.Fatal("a project saved across the disconnect was kept")
	}
}

func TestSuggestionLeavesOutEmptyDetailsUnlessRequired(t *testing.T) {
	for _, test := range []struct {
		name     string
		task     mcpsim.Tool
		included bool
	}{
		{"optional", boardTask(nil), false},
		{"required", boardTask(func(_ map[string]any, required []any) []any { return append(required, "description") }), true},
	} {
		t.Run(test.name, func(t *testing.T) {
			sim := boardSim(t, test.task)
			f := newWriteFixture(t, boardServer(sim))
			f.connect("alice", "market", aliceKey)
			f.saveProject("alice", "p-1")
			proposed, err := f.service.SuggestTask(f.ctx, "alice", "Fix the lamp", "  ")
			if err != nil || !proposed {
				t.Fatalf("SuggestTask = %v, %v", proposed, err)
			}
			var stored struct {
				Arguments map[string]any `json:"arguments"`
			}
			if err := json.Unmarshal(f.pending("alice").Arguments, &stored); err != nil {
				t.Fatal(err)
			}
			if details, included := stored.Arguments["description"]; included != test.included || (included && details != "") {
				t.Fatalf("arguments %v", stored.Arguments)
			}
		})
	}
}

func TestSuggestionsWarningRearmsOnceTheMappingHoldsAgain(t *testing.T) {
	broken := boardTask(func(properties map[string]any, required []any) []any {
		delete(properties, "description")
		return required
	})
	sim := boardSim(t, broken)
	f := newWriteFixture(t, boardServer(sim))
	f.connect("alice", "market", aliceKey)
	warnings := func() int { return strings.Count(f.logs.String(), "mcp.suggestions.disabled") }
	refresh := func() {
		f.clock.Advance(6 * time.Minute)
		f.turn("alice")
	}
	f.turn("alice")
	refresh()
	if got := warnings(); got != 1 {
		t.Fatalf("%d warnings for a list that stayed broken", got)
	}
	sim.SetTools([]mcpsim.Tool{searchTool("search"), boardTask(nil)}, 0)
	refresh()
	if got := names(f.turn("alice")); !slices.Contains(got, projectTool) {
		t.Fatalf("the mapping holds again but offered %v", got)
	}
	sim.SetTools([]mcpsim.Tool{searchTool("search"), broken}, 0)
	refresh()
	if got := warnings(); got != 2 {
		t.Fatalf("%d warnings after the mapping broke again, want 2", got)
	}
}
