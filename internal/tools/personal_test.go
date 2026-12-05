package tools_test

import (
	"bytes"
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
	"github.com/vladar107/home-ai-assistant/internal/store/sqlite"
	"github.com/vladar107/home-ai-assistant/internal/testutil"
	"github.com/vladar107/home-ai-assistant/internal/tools"
)

// detailsProvider offers one tool of the given risk class and flag, and keeps the arguments of the
// calls that reach it.
type detailsProvider struct {
	definition tools.Definition
	mu         sync.Mutex
	received   []string
}

func newDetailsProvider(name string, risk tools.RiskClass, use tools.PersonalDetailsUse) *detailsProvider {
	return &detailsProvider{definition: tools.Definition{
		Name: name, Description: "A test tool.", InputSchema: json.RawMessage(`{"type":"object"}`), Risk: risk, PersonalDetails: use,
	}}
}

func (p *detailsProvider) Contribute(context.Context, string) (tools.Contribution, error) {
	return tools.Contribution{Definitions: []tools.Definition{p.definition}}, nil
}

func (p *detailsProvider) Execute(_ context.Context, _ string, call tools.Call) (tools.Result, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.received = append(p.received, string(call.Arguments))
	return tools.Result{Text: "ran"}, nil
}

func (p *detailsProvider) calls() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.received...)
}

func detailsStore(t *testing.T) *sqlite.Store {
	t.Helper()
	store := testutil.OpenStore(t, filepath.Join(t.TempDir(), "assistant.sqlite"))
	t.Cleanup(func() { _ = store.Close() })
	if err := store.BootstrapConfiguredPrincipals(t.Context(), []identity.ConfiguredPrincipal{{ID: "alice", DisplayName: "Alice", TelegramUserID: 101}}); err != nil {
		t.Fatal(err)
	}
	for kind, text := range map[personal.Kind]string{
		personal.Email:   "pat.doe@example.com",
		personal.Phone:   "+31 6 12345678",
		personal.Address: "Exampleweg 12B\n1234 AB Sampleton",
	} {
		if err := store.SetPersonalDetail(t.Context(), "alice", kind, text); err != nil {
			t.Fatal(err)
		}
	}
	return store
}

func TestAPersonalDetailsFlagOnTheWrongRiskClassIsRefusedAtRegistration(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		risk tools.RiskClass
		use  tools.PersonalDetailsUse
		ok   bool
	}{
		{"share on a read tool", tools.RiskRead, tools.Share, false},
		{"lookup on a write tool", tools.RiskWrite, tools.Lookup, false},
		{"an unknown use", tools.RiskRead, tools.PersonalDetailsUse("store"), false},
		{"share on a write tool", tools.RiskWrite, tools.Share, true},
		{"lookup on a read tool", tools.RiskRead, tools.Lookup, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			broker, err := tools.NewBroker(slog.New(slog.DiscardHandler))
			if err != nil {
				t.Fatal(err)
			}
			if err := broker.Register(newDetailsProvider("flagged_tool", tc.risk, tc.use)); err != nil {
				t.Fatal(err)
			}
			_, err = broker.ToolsFor(t.Context(), "alice")
			if (err == nil) != tc.ok {
				t.Fatalf("ToolsFor = %v, want ok=%v", err, tc.ok)
			}
		})
	}
}

// The gate reads every string, number and key of the arguments at any depth, and calls of a
// flagged tool pass through unchanged.
func TestTheGateFindsASavedDetailAnywhereInTheArguments(t *testing.T) {
	t.Parallel()
	store := detailsStore(t)
	var logs bytes.Buffer
	broker, err := tools.NewBroker(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	if err != nil {
		t.Fatal(err)
	}
	broker.SetPersonalDetails(store)
	plain := newDetailsProvider("plain_tool", tools.RiskWrite, "")
	lookup := newDetailsProvider("lookup_tool", tools.RiskRead, tools.Lookup)
	for _, provider := range []tools.Provider{plain, lookup} {
		if err := broker.Register(provider); err != nil {
			t.Fatal(err)
		}
	}
	log := &tools.CallLog{}
	set, err := broker.ToolsFor(tools.WithCallLog(tools.WithCallBudget(t.Context(), 100), log), "alice")
	if err != nil {
		t.Fatal(err)
	}
	carrying := map[string]string{
		"raw":               `{"text":"+31612345678"}`,
		"mid-sentence":      `{"text":"Call me on 06-1234 5678 after five."}`,
		"JSON number":       `{"count":31612345678}`,
		"object key":        `{"contacts":{"0031 6 12345678":"mobile"}}`,
		"deep in an array":  `{"a":[{"b":[["x","mail Pat.Doe@Example.com"]]}]}`,
		"URL-encoded email": `{"url":"mailto:pat.doe%40example.com"}`,
		"street and number": `{"where":"Exampleweg 12 B"}`,
		"postcode, number":  `{"where":"number 12, 1234ab"}`,
		"split address":     `{"street":"Exampleweg","number":"12B","postcode":"1234 AB"}`,
		"split, number":     `{"address":{"postcode":"1234 AB","house":12}}`,
		"undecodable":       `{"text":"+31612345678"`,
	}
	for name, arguments := range carrying {
		result, err := set.Executor.Execute(t.Context(), agentruntime.ToolCall{ID: name, Name: "plain_tool", Arguments: json.RawMessage(arguments)})
		if err != nil {
			t.Fatal(err)
		}
		if !result.IsError || result.Text != prompt.ToolPersonalDetailsRefused {
			t.Errorf("%s: result = %+v, want the refusal", name, result)
		}
		if record, _ := log.Call(name); record.Outcome != "personal_details_refused" {
			t.Errorf("%s: outcome = %q", name, record.Outcome)
		}
		passed, err := set.Executor.Execute(t.Context(), agentruntime.ToolCall{ID: name + "-lookup", Name: "lookup_tool", Arguments: json.RawMessage(arguments)})
		if err != nil || passed.IsError {
			t.Errorf("%s: the lookup tool's call = %+v, %v", name, passed, err)
		}
	}
	if got := plain.calls(); len(got) != 0 {
		t.Fatalf("refused calls reached the tool: %q", got)
	}
	if got := lookup.calls(); len(got) != len(carrying) {
		t.Fatalf("the lookup tool received %d calls, want %d", len(got), len(carrying))
	}

	for name, arguments := range map[string]string{
		"other number":       `{"text":"Call +31 6 99345678 instead."}`,
		"other email":        `{"to":"someone@example.com"}`,
		"postcode alone":     `{"where":"1234 AB Sampleton"}`,
		"neighbour's number": `{"where":"Exampleweg 14, 1234 AB"}`,
	} {
		result, err := set.Executor.Execute(t.Context(), agentruntime.ToolCall{ID: name, Name: "plain_tool", Arguments: json.RawMessage(arguments)})
		if err != nil || result.IsError {
			t.Errorf("%s: result = %+v, %v, want the call to run", name, result, err)
		}
	}
	if strings.Contains(logs.String(), "12345678") || strings.Contains(logs.String(), "example.com") || strings.Contains(logs.String(), "Exampleweg") {
		t.Fatalf("the log holds a value:\n%s", logs.String())
	}
	if !strings.Contains(logs.String(), "outcome=personal_details_refused") {
		t.Fatalf("no refusal in the log:\n%s", logs.String())
	}
}

func TestAccountPathsAreRefusedOnAFlaggedToolOrWhenMalformed(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		use   tools.PersonalDetailsUse
		paths []string
		ok    bool
	}{
		{"on a lookup tool", tools.Lookup, []string{"account"}, false},
		{"malformed", "", []string{"anchor..account"}, false},
		{"an array step", "", []string{"items.*.account"}, false},
		{"on a checked tool", "", []string{"anchor.account", "anchor.calendar_id"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			broker, err := tools.NewBroker(slog.New(slog.DiscardHandler))
			if err != nil {
				t.Fatal(err)
			}
			provider := newDetailsProvider("anchored_tool", tools.RiskRead, tc.use)
			provider.definition.AccountPaths = tc.paths
			if err := broker.Register(provider); err != nil {
				t.Fatal(err)
			}
			if _, err := broker.ToolsFor(t.Context(), "alice"); (err == nil) != tc.ok {
				t.Fatalf("ToolsFor = %v, want ok=%v", err, tc.ok)
			}
		})
	}
}

// The values at a tool's account paths are left out of the check, whole and joined, and the saved
// email anywhere else is still refused.
func TestTheGateLeavesOutTheAccountPaths(t *testing.T) {
	t.Parallel()
	store := detailsStore(t)
	broker, err := tools.NewBroker(slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	broker.SetPersonalDetails(store)
	anchored := newDetailsProvider("anchored_tool", tools.RiskWrite, "")
	anchored.definition.AccountPaths = []string{"anchor.account", "anchor.calendar_id"}
	if err := broker.Register(anchored); err != nil {
		t.Fatal(err)
	}
	set, err := broker.ToolsFor(tools.WithCallBudget(t.Context(), 100), "alice")
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		arguments string
		refused   bool
	}{
		"email as the account":      {`{"text":"Leave","anchor":{"kind":"calendar_event","account":"pat.doe@example.com","calendar_id":"pat.doe@example.com","event_id":"e1"}}`, false},
		"account beside a postcode": {`{"text":"1234 AB","anchor":{"account":"12"}}`, false},
		"email in the text":         {`{"text":"Mail pat.doe@example.com","anchor":{"account":"pat.doe@example.com"}}`, true},
		"email at another key":      {`{"anchor":{"title":"pat.doe@example.com"}}`, true},
		"email at a top account":    {`{"account":"pat.doe@example.com"}`, true},
	} {
		result, err := set.Executor.Execute(t.Context(), agentruntime.ToolCall{ID: name, Name: "anchored_tool", Arguments: json.RawMessage(tc.arguments)})
		if err != nil {
			t.Fatal(err)
		}
		if refused := result.Text == prompt.ToolPersonalDetailsRefused; refused != tc.refused {
			t.Errorf("%s: result = %+v, want refused=%v", name, result, tc.refused)
		}
	}
}

func TestAFailedDetailsReadFailsTheCallClosed(t *testing.T) {
	t.Parallel()
	store := detailsStore(t)
	var logs bytes.Buffer
	broker, err := tools.NewBroker(slog.New(slog.NewTextHandler(&logs, nil)))
	if err != nil {
		t.Fatal(err)
	}
	broker.SetPersonalDetails(store)
	plain := newDetailsProvider("plain_tool", tools.RiskWrite, "")
	if err := broker.Register(plain); err != nil {
		t.Fatal(err)
	}
	set, err := broker.ToolsFor(t.Context(), "alice")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	result, err := set.Executor.Execute(t.Context(), agentruntime.ToolCall{ID: "c1", Name: "plain_tool", Arguments: json.RawMessage(`{"text":"nothing personal"}`)})

	if err != nil || !result.IsError || result.Text != prompt.ToolPersonalDetailsUnchecked {
		t.Fatalf("result = %+v, %v, want the unchecked refusal", result, err)
	}
	if got := plain.calls(); len(got) != 0 {
		t.Fatalf("the call reached the tool: %q", got)
	}
	if !strings.Contains(logs.String(), "tools.personal_details.read_failed") || strings.Contains(logs.String(), "nothing personal") {
		t.Fatalf("log = %s", logs.String())
	}
}

func TestALookupCallsLabelHoldsTheFixedPlaceholder(t *testing.T) {
	t.Parallel()
	store := detailsStore(t)
	broker, err := tools.NewBroker(slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	broker.SetPersonalDetails(store)
	lookup := newDetailsProvider("lookup_tool", tools.RiskRead, tools.Lookup)
	lookup.definition.SourceLabel = tools.ArgumentLabel("query")
	if err := broker.Register(lookup); err != nil {
		t.Fatal(err)
	}
	set, err := broker.ToolsFor(tools.WithCallBudget(t.Context(), 100), "alice")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := set.Executor.Execute(t.Context(), agentruntime.ToolCall{ID: "c1", Name: "lookup_tool", Arguments: json.RawMessage(`{"query":"from:Pat.Doe@example.com to 06 1234 5678"}`)}); err != nil {
		t.Fatal(err)
	}
	logged, ok := set.Executor.(interface{ CallLog() *tools.CallLog })
	if !ok {
		t.Fatal("the executor keeps no call log")
	}
	record, found := logged.CallLog().Call("c1")
	if !found {
		t.Fatal("the call was not logged")
	}
	if want := "from:⟦my-email⟧ to ⟦my-phone⟧"; record.Label != want {
		t.Errorf("label = %q, want %q", record.Label, want)
	}
}
