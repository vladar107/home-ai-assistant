package mcp_test

import (
	"strings"
	"testing"

	"github.com/vladar107/home-ai-assistant/internal/config"
	"github.com/vladar107/home-ai-assistant/internal/tools"
)

// The notice names a server the principal may use but has not connected, and drops it once it is
// connected; a principal outside the server's list never sees it.
func TestNoticeNamesAnAllowedServerUntilItIsConnected(t *testing.T) {
	sim := boardSim(t, boardTask(nil))
	sim.RequireHeader("Authorization", "Bearer "+aliceKey)
	shop := sharedServer("shop", newSim(t, "look"), "look")
	market := writeServer(sim)
	market.Title, market.Description, market.Principals = "Task board", "Tasks and projects.", []string{"alice"}
	f := newWriteFixture(t, shop, market)
	f.enable("alice", "shop")
	f.enable("bob", "shop")
	f.enable("alice", "market")

	const line = "Task board — Tasks and projects. — is available but not connected; if the user asks for it, say they can connect it in /settings."
	if set := f.turn("alice"); strings.Count(set.Guidance, line) != 1 {
		t.Fatalf("alice's guidance = %q", set.Guidance)
	}
	if set := f.turn("bob"); strings.Contains(set.Guidance, "Task board") || strings.Contains(set.Guidance, "not connected") {
		t.Fatalf("bob's guidance = %q", set.Guidance)
	}

	f.connect("alice", "market", aliceKey)
	if set := f.turn("alice"); strings.Contains(set.Guidance, "not connected") {
		t.Fatalf("alice's guidance after connecting = %q", set.Guidance)
	}
}

// One line names every such server.
func TestNoticeIsOneLineForSeveralServers(t *testing.T) {
	shop := sharedServer("shop", newSim(t, "look"), "look")
	first, second := keyedServer("first", newSim(t, "a"), "a"), keyedServer("second", newSim(t, "b"), "b")
	first.Title, first.Description = "First", "Does one thing."
	second.Title, second.Description = "Second", "Does another."
	f := newFixture(t, shop, first, second)
	f.enable("alice", "shop")

	set := f.turn("alice")
	if strings.Count(set.Guidance, "not connected") != 1 || !strings.Contains(set.Guidance, "First — Does one thing.; Second — Does another. — are available but not connected") {
		t.Fatalf("guidance = %q", set.Guidance)
	}
}

// The notice is for a turn the user watches in full: a read-only turn and a turn confined to a
// scope leave it out.
func TestNoticeIsLeftOutOfReadOnlyAndConfinedTurns(t *testing.T) {
	shop := sharedServer("shop", newSim(t, "look"), "look")
	board := keyedServer("board", newSim(t, "a"), "a")
	board.Title, board.Description = "Board", "Tasks."
	f := newFixture(t, shop, board)
	f.enable("alice", "shop")

	if set := f.turn("alice"); !strings.Contains(set.Guidance, "Board — Tasks. — is available but not connected") {
		t.Fatalf("a chat turn's guidance = %q", set.Guidance)
	}
	readOnly, err := f.broker.ReadOnlyToolsFor(f.ctx, "alice")
	if err != nil {
		t.Fatal(err)
	}
	if readOnly.Empty() || strings.Contains(readOnly.Guidance, "not connected") {
		t.Fatalf("a read-only turn offered %v with guidance %q", names(readOnly), readOnly.Guidance)
	}
	confined, err := f.broker.ToolsFor(tools.WithScope(f.ctx, tools.Scope{Tools: []string{"mcp_shop_look"}}), "alice")
	if err != nil {
		t.Fatal(err)
	}
	if confined.Empty() || strings.Contains(confined.Guidance, "not connected") {
		t.Fatalf("a confined turn offered %v with guidance %q", names(confined), confined.Guidance)
	}
}

// The write line appears only while the server offers a write tool.
func TestWriteGuidanceAppearsOnlyWithWriteToolsOffered(t *testing.T) {
	sim := boardSim(t, boardTask(nil))
	f := newWriteFixture(t, writeServer(sim))
	f.enable("alice", "market")
	f.connect("alice", "market", aliceKey)

	const sentence = "Before calling a write tool, put what the user said and why"
	if set := f.turn("alice"); !strings.Contains(set.Guidance, sentence) {
		t.Fatalf("guidance with writes = %q", set.Guidance)
	}
	readOnly, err := f.broker.ReadOnlyToolsFor(f.ctx, "alice")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(readOnly.Guidance, sentence) {
		t.Fatalf("read-only guidance = %q", readOnly.Guidance)
	}

	server := writeServer(sim)
	server.Tools = []config.MCPTool{{Name: "search"}}
	f.rebuild(server)
	f.enable("alice", "market")
	f.connect("alice", "market", aliceKey)
	if set := f.turn("alice"); strings.Contains(set.Guidance, sentence) {
		t.Fatalf("guidance without writes = %q", set.Guidance)
	}
}
