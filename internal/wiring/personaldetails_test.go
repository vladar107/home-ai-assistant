package wiring

import (
	"context"
	"encoding/json"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/vladar107/home-ai-assistant/internal/identity"
	"github.com/vladar107/home-ai-assistant/internal/personal"
	"github.com/vladar107/home-ai-assistant/internal/prompt"
	agentruntime "github.com/vladar107/home-ai-assistant/internal/runtime"
	"github.com/vladar107/home-ai-assistant/internal/testutil"
	"github.com/vladar107/home-ai-assistant/internal/tools"
)

// recordingProvider offers a plain write tool and a lookup read tool, and keeps the arguments that
// reach each.
type recordingProvider struct {
	mu       sync.Mutex
	received map[string][]string
}

func (p *recordingProvider) Contribute(context.Context, string) (tools.Contribution, error) {
	schema := json.RawMessage(`{"type":"object"}`)
	return tools.Contribution{Definitions: []tools.Definition{
		{Name: "note_save", Description: "Save a note.", InputSchema: schema, Risk: tools.RiskWrite},
		{Name: "mail_lookup", Description: "Search the user's mail.", InputSchema: schema, Risk: tools.RiskRead, PersonalDetails: tools.Lookup},
	}}, nil
}

func (p *recordingProvider) Execute(_ context.Context, _ string, call tools.Call) (tools.Result, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.received[call.Name] = append(p.received[call.Name], string(call.Arguments))
	return tools.Result{Text: "done"}, nil
}

// tokenCaller plays a model that sends the same arguments, holding a vault token, to each tool.
type tokenCaller struct {
	arguments string
	results   map[string]agentruntime.ToolResult
}

func (c *tokenCaller) Run(ctx context.Context, request agentruntime.RunRequest, _ agentruntime.EventSink) (agentruntime.RunResult, error) {
	for _, name := range []string{"note_save", "mail_lookup"} {
		result, err := request.Tools.Executor.Execute(ctx, agentruntime.ToolCall{ID: name, Name: name, Arguments: json.RawMessage(c.arguments)})
		if err != nil {
			return agentruntime.RunResult{}, err
		}
		c.results[name] = result
	}
	return agentruntime.RunResult{Response: "ok", Final: "ok"}, nil
}

type discardEvents struct{}

func (discardEvents) Emit(context.Context, agentruntime.Event) error { return nil }

// An ordinary vault token for the user's saved number resolves through the placeholder layer, and
// the broker behind it refuses the call, whether hiding is on or off.
func TestAVaultTokenForTheSavedNumberIsRefusedBehindThePlaceholderLayer(t *testing.T) {
	t.Parallel()
	for _, hide := range []bool{true, false} {
		t.Run(map[bool]string{true: "hiding on", false: "hiding off"}[hide], func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			store := testutil.OpenStore(t, filepath.Join(t.TempDir(), "assistant.sqlite"))
			t.Cleanup(func() { _ = store.Close() })
			if err := store.BootstrapConfiguredPrincipals(ctx, []identity.ConfiguredPrincipal{{ID: "alice", DisplayName: "Alice", TelegramUserID: 101}}); err != nil {
				t.Fatal(err)
			}
			if err := store.SetPersonalDetail(ctx, "alice", personal.Phone, "+31 6 12345678"); err != nil {
				t.Fatal(err)
			}
			// The number as a mail signature would write it, tokenized as plan 0170 does.
			suffix, err := store.PlaceholderToken(ctx, "alice", "phone", "06-1234 5678")
			if err != nil {
				t.Fatal(err)
			}
			logger := slog.New(slog.DiscardHandler)
			broker, err := tools.NewBroker(logger)
			if err != nil {
				t.Fatal(err)
			}
			broker.SetPersonalDetails(store)
			provider := &recordingProvider{received: map[string][]string{}}
			if err := broker.Register(provider); err != nil {
				t.Fatal(err)
			}
			set, err := broker.ToolsFor(ctx, "alice")
			if err != nil {
				t.Fatal(err)
			}
			caller := &tokenCaller{arguments: `{"text":"Ring ⟦phone-` + suffix + `⟧ tomorrow"}`, results: map[string]agentruntime.ToolResult{}}

			if _, err := PlaceholderRuntime(store, caller, hide, logger).Run(ctx, agentruntime.RunRequest{PrincipalID: "alice", Message: "hello", Tools: set}, discardEvents{}); err != nil {
				t.Fatal(err)
			}

			if result := caller.results["note_save"]; !result.IsError || result.Text != prompt.ToolPersonalDetailsRefused {
				t.Fatalf("note_save = %+v, want the refusal", result)
			}
			if got := provider.received["note_save"]; len(got) != 0 {
				t.Fatalf("note_save ran with %q", got)
			}
			if got := provider.received["mail_lookup"]; len(got) != 1 || !strings.Contains(got[0], "06-1234 5678") {
				t.Fatalf("mail_lookup received %q, want the resolved number", got)
			}
		})
	}
}
