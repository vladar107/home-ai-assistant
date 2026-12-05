package pi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/vladar107/home-ai-assistant/internal/prompt"
	agentruntime "github.com/vladar107/home-ai-assistant/internal/runtime"
)

type unusedExecutor struct{}

func (unusedExecutor) Execute(context.Context, agentruntime.ToolCall) (agentruntime.ToolResult, error) {
	return agentruntime.ToolResult{Text: "unused"}, nil
}

// skipWithoutNode skips a test that needs Node, except in CI, which pins Node so the test must run.
func skipWithoutNode(t *testing.T, reason string) {
	t.Helper()
	if os.Getenv("CI") != "" {
		t.Fatal(reason + "; CI pins Node 24, so the test must run there")
	}
	t.Skip(reason)
}

// nodeWithTypeStripping returns a Node binary that imports .ts files as they are, or skips.
func nodeWithTypeStripping(t *testing.T) string {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		skipWithoutNode(t, "node is not installed, so bridge.ts cannot run")
	}
	probe := filepath.Join(t.TempDir(), "probe.ts")
	if err := os.WriteFile(probe, []byte("const value: number = 1;\nexport default value;\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := exec.Command(node, "-e", "import(require('node:url').pathToFileURL(process.argv[1]).href).then(m => process.exit(m.default === 1 ? 0 : 1))", probe).Run(); err != nil {
		skipWithoutNode(t, "node cannot import .ts files directly (needs Node 22.6+ with type stripping on by default)")
	}
	return node
}

type driverStep struct {
	Active        []string `json:"active,omitempty"`
	Load          *string  `json:"load,omitempty"`
	Branch        []any    `json:"branch,omitempty"`
	BrokenSession bool     `json:"brokenSession,omitempty"`
	Compact       bool     `json:"compact,omitempty"`
}

type driverResult struct {
	Text   string   `json:"text"`
	Error  string   `json:"error"`
	Sets   int      `json:"sets"`
	Active []string `json:"active"`
}

func TestBridgeExtensionDefersLoadsAndRestoresGroups(t *testing.T) {
	node := nodeWithTypeStripping(t)
	driver, err := filepath.Abs(filepath.Join("testdata", "bridge-driver.mjs"))
	if err != nil {
		t.Fatal(err)
	}

	// tools.json as the runtime writes it for a chat turn with two groups.
	object := json.RawMessage(`{"type":"object"}`)
	set := agentruntime.ToolSet{
		Definitions: []agentruntime.ToolDefinition{
			{Name: "echo_tool", Description: "Echo the text back.", InputSchema: json.RawMessage(echoSchema)},
			{Name: "archive_restore", Description: "Restore an item.", InputSchema: object, Group: "archive"},
			{Name: "archive_delete", Description: "Delete an item.", InputSchema: object, Group: "archive"},
			{Name: "chart_draw", Description: "Draw a chart.", InputSchema: object, Group: "charts"},
		},
		Groups: []agentruntime.ToolGroup{
			{Name: "archive", Summary: "Archived items.", Guidance: archiveGuidance},
			{Name: "charts", Summary: "Charts."},
		},
		Executor: unusedExecutor{},
	}
	cfg := config(t)
	r := newRuntime(t, cfg)
	runKind(t, r, "bridge", "hello", set, agentruntime.RunChat)
	directory := t.TempDir()
	toolsPath := filepath.Join(directory, "tools.json")
	if err := os.WriteFile(toolsPath, readReport(t, cfg, testPrincipal, "bridge").Tools, 0o600); err != nil {
		t.Fatal(err)
	}
	// A copy outside the module, as the runtime writes it, so no package.json decides how it loads.
	source, err := os.ReadFile("bridge.ts")
	if err != nil {
		t.Fatal(err)
	}
	extension := filepath.Join(directory, "bridge.ts")
	if err := os.WriteFile(extension, source, 0o600); err != nil {
		t.Fatal(err)
	}

	group := func(name string) *string { return &name }
	system := func(added ...any) map[string]any {
		return map[string]any{"type": "message", "message": map[string]any{"role": "system", "toolsAdded": added}}
	}
	call := func(id, group string) map[string]any {
		return map[string]any{"type": "message", "message": map[string]any{"role": "assistant", "content": []any{
			map[string]any{"type": "text", "text": "Loading."},
			map[string]any{"type": "toolCall", "id": id, "name": "load_tools", "arguments": map[string]any{"group": group}},
		}}}
	}
	result := func(id string, failed bool) map[string]any {
		return map[string]any{"type": "message", "message": map[string]any{"role": "toolResult", "toolCallId": id, "toolName": "load_tools", "isError": failed}}
	}
	steps := []driverStep{
		{Load: group("archive")},
		{Active: []string{"echo_tool", "load_tools", "archive_restore"}, Load: group("archive")},
		{Load: group("archive")},
		{Load: group("charts")},
		{Load: group("nonsense")},
		{Active: []string{"echo_tool", "load_tools"}, Branch: []any{
			call("before", "charts"), result("before", false),
			map[string]any{"type": "compaction"},
			system(map[string]any{"name": "chart_draw"}, "archive_restore"),
			call("failed", "charts"), result("failed", true),
			call("gone", "gone_group"), result("gone", false),
			call("loaded", "archive"), result("loaded", false),
		}},
		{Compact: true},
		{Active: []string{"echo_tool", "load_tools"}, BrokenSession: true},
	}
	input, err := json.Marshal(steps)
	if err != nil {
		t.Fatal(err)
	}
	command := exec.Command(node, driver, extension)
	command.Env = append(os.Environ(),
		"HOME_AGENT_TOOL_BRIDGE_URL=http://127.0.0.1:9/call",
		"HOME_AGENT_TOOL_BRIDGE_TOKEN=unused",
		"HOME_AGENT_TOOL_BRIDGE_TOOLS="+toolsPath,
	)
	command.Stdin = bytes.NewReader(input)
	var stderr bytes.Buffer
	command.Stderr = &stderr
	output, err := command.Output()
	if err != nil {
		t.Fatalf("driver: %v\n%s", err, stderr.String())
	}
	var raw []json.RawMessage
	if err := json.Unmarshal(output, &raw); err != nil || len(raw) != len(steps)+1 {
		t.Fatalf("driver output %s: %v", output, err)
	}
	var registered struct {
		Registered []struct{ Name, Exposure string } `json:"registered"`
	}
	if err := json.Unmarshal(raw[0], &registered); err != nil {
		t.Fatal(err)
	}
	results := make([]driverResult, len(steps))
	for i, entry := range raw[1:] {
		if err := json.Unmarshal(entry, &results[i]); err != nil {
			t.Fatal(err)
		}
	}

	exposures := map[string]string{}
	for _, tool := range registered.Registered {
		exposures[tool.Name] = tool.Exposure
	}
	if want := map[string]string{"echo_tool": "", "archive_restore": "deferred", "archive_delete": "deferred", "chart_draw": "deferred", "load_tools": ""}; !reflect.DeepEqual(exposures, want) {
		t.Errorf("registered = %v, want %v", exposures, want)
	}

	reloaded := prompt.ToolGroupAlreadyLoaded("archive", archiveGuidance)
	for i, want := range []driverResult{
		{Text: archiveGuidance, Sets: 1, Active: []string{"archive_delete", "archive_restore", "echo_tool", "load_tools"}},
		// Only the missing tool is added to what is active.
		{Text: archiveGuidance, Sets: 1, Active: []string{"archive_delete", "archive_restore", "echo_tool", "load_tools"}},
		{Text: reloaded, Sets: 0, Active: []string{"archive_delete", "archive_restore", "echo_tool", "load_tools"}},
		// A group without guidance answers that its tools are loaded.
		{Text: prompt.ToolGroupLoaded("charts"), Sets: 1, Active: []string{"archive_delete", "archive_restore", "chart_draw", "echo_tool", "load_tools"}},
		{Error: prompt.ToolGroupUnknown([]string{"archive", "charts"}), Sets: 0, Active: []string{"archive_delete", "archive_restore", "chart_draw", "echo_tool", "load_tools"}},
		// Only groups a successful load_tools call loaded after the last compaction come back, whole;
		// tools active without a load, as in a session written before deferral, stay deferred.
		{Sets: 1, Active: []string{"archive_delete", "archive_restore", "echo_tool", "load_tools"}},
		{Sets: 1, Active: []string{"echo_tool", "load_tools"}},
		{Sets: 0, Active: []string{"echo_tool", "load_tools"}},
	} {
		if !reflect.DeepEqual(results[i], want) {
			t.Errorf("step %d = %+v, want %+v", i, results[i], want)
		}
	}
}
