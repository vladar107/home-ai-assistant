package judgment

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	agentruntime "github.com/vladar107/home-ai-assistant/internal/runtime"
)

func TestAServersUnlistedToolsGiveWayFirstInTheHint(t *testing.T) {
	var asked struct {
		Questions map[string]struct {
			Criteria map[string]string `json:"criteria"`
		} `json:"questions"`
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&asked); err != nil {
			t.Error(err)
		}
		_, _ = io.WriteString(w, `{"model":"jev-1.13.0","answers":{"tool":{"type":"choice","choice":"none","confidence":0.9,"probabilities":{"none":1}}},"usage":{"input_tokens":1,"output_tokens":1}}`)
	}))
	defer server.Close()

	kept := []agentruntime.ToolDefinition{
		{Name: "mcp_board_search", Description: "Listed."},
		{Name: "notes_archive", Description: "Deferred.", Group: "notes"},
	}
	for index := range 200 {
		kept = append(kept, agentruntime.ToolDefinition{Name: fmt.Sprintf("zz_%03d", index), Description: "Built in."})
	}
	tools := append([]agentruntime.ToolDefinition(nil), kept...)
	for index := range 64 {
		tools = append(tools, agentruntime.ToolDefinition{Name: fmt.Sprintf("mcp_board_extra_%02d", index), Description: "Unlisted.", Group: "mcp_board"})
	}
	hinter := NewToolHinter(newTestClient(t, server, io.Discard, &fakeRecorder{}), stubOptIn(true), nil)
	if _, _, err := hinter.Hint(context.Background(), "alice", "find my task", nil, tools); err != nil {
		t.Fatal(err)
	}
	options := asked.Questions["tool"].Criteria
	if len(options) != 255 {
		t.Fatalf("%d options, want 254 tools and none", len(options))
	}
	for _, tool := range kept {
		if _, offered := options[tool.Name]; !offered {
			t.Fatalf("%s gave way to an unlisted server tool", tool.Name)
		}
	}
}
