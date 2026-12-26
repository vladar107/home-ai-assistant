package telegram

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/vladar107/home-ai-assistant/internal/config"
	"github.com/vladar107/home-ai-assistant/internal/integration"
	"github.com/vladar107/home-ai-assistant/internal/testutil/mcpsim"
)

func taskServer(t *testing.T) config.MCPServer {
	t.Helper()
	server, _ := newTaskServer(t)
	return server
}

func newTaskServer(t *testing.T) (config.MCPServer, *mcpsim.Simulator) {
	t.Helper()
	sim := newListingsServer(t)
	sim.SetTools([]mcpsim.Tool{
		{Name: "search", Description: "Search the tasks.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"query": map[string]any{"type": "string"}}}},
		{Name: "create_task", Description: "Creates a task.", InputSchema: map[string]any{
			"type": "object", "required": []any{"title", "project_id"},
			"properties": map[string]any{"title": map[string]any{"type": "string"}, "description": map[string]any{"type": "string"}, "project_id": map[string]any{"type": "string"}},
		}},
	}, 0)
	server := sharedServer("tasks", sim)
	server.Tools = append(server.Tools, config.MCPTool{Name: "create_task", Write: true})
	server.Suggestions = &config.MCPSuggestions{Tool: "create_task", Title: "title", Details: "description", Project: "project_id"}
	return server, sim
}

func (h *conversationHarness) saveSuggestionProject(principal, name string) {
	h.t.Helper()
	h.saveProjectFor(principal, "tasks", name)
}

func (h *conversationHarness) saveProjectFor(principal, server, name string) {
	h.t.Helper()
	if err := h.store.SaveMCPProject(h.ctx, integration.MCPProject{PrincipalID: principal, Server: server, ProjectID: "p-1", Name: name}); err != nil {
		h.t.Fatal(err)
	}
}

func TestServicesPageShowsWriteToolsAndTheSuggestionProject(t *testing.T) {
	t.Parallel()
	runtime := newControlledRuntime()
	h := newConversationHarnessWithOptions(t, runtime, harnessOptions{mcp: []config.MCPServer{taskServer(t)}})
	h.provision("alice", "account-alice")
	h.provision("bob", "account-bob")
	h.start()
	h.setMCP("alice", "tasks", true)
	h.setMCP("bob", "tasks", true)

	h.requestSettings(1, 101)
	page := h.openSettingsPage(2, 101, settingsMessageID(1), "services")
	if !strings.Contains(page.text, "Listings tasks: On\nSearch classified listings.\nReads: search.\nChanges, each one always asks for Confirm: create_task.") ||
		strings.Contains(page.text, "Suggestions go to") || !slices.Equal(buttonData(page.keyboard), []string{"mcp:off:tasks", "nav:root"}) {
		t.Fatalf("page without a project = %+v", page)
	}

	h.saveSuggestionProject("alice", "Ideas")
	h.saveSuggestionProject("bob", "Chores")
	page = h.openSettingsPage(3, 101, settingsMessageID(1), "services")
	if !strings.Contains(page.text, "Changes, each one always asks for Confirm: create_task.\nSuggestions go to: Ideas.") ||
		!slices.Equal(buttonData(page.keyboard), []string{"mcp:off:tasks", "mcp:unproject:tasks", "nav:root"}) {
		t.Fatalf("page with a project = %+v", page)
	}
	for _, button := range page.keyboard[0] {
		if len(button.CallbackData) > maximumCallbackDataBytes {
			t.Fatalf("callback %q is longer than %d bytes", button.CallbackData, maximumCallbackDataBytes)
		}
	}

	edit := h.press(4, 101, settingsMessageID(1), "mcp:unproject:tasks")
	if strings.Contains(edit.text, "Suggestions go to") || !slices.Equal(buttonData(edit.keyboard), []string{"mcp:off:tasks", "nav:root"}) {
		t.Fatalf("page after clearing = %+v", edit)
	}
	if _, found, err := h.store.LoadMCPProject(h.ctx, "alice", "tasks"); err != nil || found {
		t.Fatalf("alice's project after clearing: found=%v err=%v", found, err)
	}
	if project, found, err := h.store.LoadMCPProject(h.ctx, "bob", "tasks"); err != nil || !found || project.Name != "Chores" {
		t.Fatalf("bob's project = %+v found=%v err=%v", project, found, err)
	}
}

func TestServicesPageShowsAKeyedServersProjectBeforeAnyTurn(t *testing.T) {
	t.Parallel()
	server := taskServer(t)
	server.Auth, server.KeyHeader, server.KeyPrefix = config.MCPAuthKey, "Authorization", "Bearer "
	h := newConversationHarnessWithOptions(t, newControlledRuntime(), harnessOptions{mcp: []config.MCPServer{server}})
	h.provision("alice", "account-alice")
	h.start()
	if _, err := h.mcp.Connect(h.ctx, "alice", "tasks", aliceMCPKey); err != nil {
		t.Fatal(err)
	}
	h.saveSuggestionProject("alice", "Ideas")

	h.requestSettings(1, 101)
	page := h.openSettingsPage(2, 101, settingsMessageID(1), "services")
	if !strings.Contains(page.text, "Suggestions go to: Ideas.") ||
		!slices.Equal(buttonData(page.keyboard), []string{"mcp:off:tasks", "mcp:disconnect:tasks", "mcp:unproject:tasks", "nav:root"}) {
		t.Fatalf("page = %+v", page)
	}
	edit := h.press(3, 101, settingsMessageID(1), "mcp:unproject:tasks")
	if strings.Contains(edit.text, "Suggestions go to") {
		t.Fatalf("page after clearing = %+v", edit)
	}
	if _, found, err := h.store.LoadMCPProject(h.ctx, "alice", "tasks"); err != nil || found {
		t.Fatalf("alice's project after clearing: found=%v err=%v", found, err)
	}
}

func TestServicesPageWithEveryDetailFitsInRussian(t *testing.T) {
	t.Parallel()
	sim := newListingsServer(t)
	var catalog []config.MCPServer
	for i := range 12 {
		server := sharedServer(fmt.Sprintf("server%010d", i), sim)
		server.Title, server.Description = strings.Repeat("🛒", 48), strings.Repeat("🔎", 160)
		server.Tools = nil
		for j := range 16 {
			server.Tools = append(server.Tools, config.MCPTool{Name: fmt.Sprintf("%s_%02d", strings.Repeat("t", 125), j), Write: j%2 == 1})
		}
		server.Suggestions = &config.MCPSuggestions{Tool: server.Tools[1].Name, Title: "title", Details: "description", Project: "project_id"}
		catalog = append(catalog, server)
	}
	runtime := newControlledRuntime()
	h := newConversationHarnessWithOptions(t, runtime, harnessOptions{languages: true, clock: newTestClock(t, mondayMorning), mcp: catalog})
	h.chooseRussian("alice")
	h.provision("alice", "account-alice")
	h.start()
	for _, server := range catalog {
		h.setMCP("alice", server.Name, true)
		h.saveProjectFor("alice", server.Name, strings.Repeat("🗂", 200))
	}

	h.fetchMCPList(runtime, 1, 101)

	fits := func(text string) {
		t.Helper()
		if units := utf16Length(text); units > messageLimit {
			t.Fatalf("page of %d UTF-16 units", units)
		}
		if whole := strings.Count(text, strings.Repeat("🔎", 79)+"…"); whole != len(catalog) {
			t.Fatalf("%d descriptions clipped only to their own bound:\n%s", whole, text)
		}
	}
	h.ruSettings(2, 101)
	page := h.ruPress(3, 101, settingsMessageID(2), "nav:services")
	fits(page.text)
	edit := h.ruPress(4, 101, settingsMessageID(2), "mcp:unproject:"+catalog[0].Name)
	if !strings.Contains(edit.text, "больше нет проекта") {
		t.Fatalf("no note after clearing:\n%s", edit.text)
	}
	fits(edit.text)
}

func (h *conversationHarness) fetchMCPList(runtime *controlledRuntime, updateID, userID int64) {
	h.t.Helper()
	h.endTurn(h.mcpTurn(runtime, updateID, userID, "hello"), updateID, userID, "hi")
}

func TestServicesPageCountsTheToolsTheCatalogDoesNotList(t *testing.T) {
	t.Parallel()
	board, _ := newProjectBoard(t)
	strict, _ := newProjectBoard(t)
	strict.Name, strict.Title, strict.OnlyListed = "strict", "Strict", true
	bare, _ := newProjectBoard(t)
	bare.Name, bare.Title, bare.Tools = "bare", "Bare", nil
	outage, down := newProjectBoard(t)
	outage.Name, outage.Title = "outage", "Outage"
	down.SetDown(true)
	runtime := newControlledRuntime()
	h := newConversationHarnessWithOptions(t, runtime, harnessOptions{languages: true, mcp: []config.MCPServer{board, strict, bare, outage}})
	h.provision("alice", "account-alice")
	h.provision("bob", "account-bob")
	h.chooseRussian("bob")
	h.start()
	for _, principal := range []string{"alice", "bob"} {
		for _, server := range []string{"board", "strict", "bare", "outage"} {
			h.setMCP(principal, server, true)
		}
	}
	h.fetchMCPList(runtime, 1, 101)

	h.requestSettings(2, 101)
	page := h.openSettingsPage(3, 101, settingsMessageID(2), "services").text
	const listed = "\nA task board.\nReads: list_tasks.\nChanges, each one always asks for Confirm: update_task."
	for _, want := range []string{
		"Board: On" + listed + "\nIn chat also: 2 more to read and 3 more changes, which ask for Confirm too.\n",
		"Strict: On" + listed + "\n\n",
		"Bare: On\nA task board.\nIn chat also: 3 more to read and 4 more changes, which ask for Confirm too.\n",
		"Outage: On" + listed,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the page lacks %q:\n%s", want, page)
		}
	}
	if lines := strings.Count(page, "In chat also"); lines != 2 {
		t.Errorf("%d servers show more tools, want only the two whose list was fetched and is open:\n%s", lines, page)
	}

	h.ruSettings(4, 202)
	page = h.ruPress(5, 202, settingsMessageID(4), "nav:services").text
	if !strings.Contains(page, "Чтение: list_tasks.\nИзменения, каждое всегда спрашивает подтверждения: update_task.\nВ чате также: ещё 2 для чтения и 3 для изменений, которые тоже спрашивают подтверждения.\n") {
		t.Errorf("the Russian page lacks the board's tools:\n%s", page)
	}
	if lines := strings.Count(page, "В чате также"); lines != 2 {
		t.Errorf("%d servers show more tools in Russian:\n%s", lines, page)
	}
}
