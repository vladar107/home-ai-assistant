package telegram

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vladar107/home-ai-assistant/internal/conversation"
	"github.com/vladar107/home-ai-assistant/internal/judgment"
	"github.com/vladar107/home-ai-assistant/internal/locale/localetest"
	agentruntime "github.com/vladar107/home-ai-assistant/internal/runtime"
	"github.com/vladar107/home-ai-assistant/internal/tools"
	"github.com/vladar107/home-ai-assistant/internal/turnstate"
)

type stubOptIn bool

func (s stubOptIn) JudgmentsEnabled(context.Context, string) (bool, error) { return bool(s), nil }

type typeSafeStub struct {
	mu       sync.Mutex
	states   []map[string]string
	noul     float64
	status   int
	server   *httptest.Server
	leakSeen []string
}

var pathWithLetters = regexp.MustCompile(`[A-Za-z]/|/[A-Za-z]`)

func newTypeSafeStub(t *testing.T, noul float64, status int) *typeSafeStub {
	t.Helper()
	stub := &typeSafeStub{noul: noul, status: status}
	stub.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			State map[string]string `json:"state"`
		}
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &body)
		stub.mu.Lock()
		defer stub.mu.Unlock()
		stub.states = append(stub.states, body.State)
		for key, value := range body.State {
			joined := strings.ReplaceAll(value, "\n---\n", "\n")
			if pathWithLetters.MatchString(joined) || strings.Contains(joined, "http") || strings.Contains(joined, "@") {
				stub.leakSeen = append(stub.leakSeen, key+": "+value)
			}
		}
		if stub.status != http.StatusOK {
			w.WriteHeader(stub.status)
			return
		}
		fmt.Fprintf(w, `{"model":"jev-1.13.0","answers":{"requested":{"type":"noul","noul":%v}}}`, stub.noul)
	}))
	t.Cleanup(stub.server.Close)
	return stub
}

func (s *typeSafeStub) requests() []map[string]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]map[string]string(nil), s.states...)
}

func (s *typeSafeStub) assertNoLeaks(t *testing.T) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.leakSeen) > 0 {
		t.Fatalf("unredacted content reached TypeSafe: %v", s.leakSeen)
	}
}

func newIntentChecker(t *testing.T, stub *typeSafeStub, enabled bool) (*judgment.IntentChecker, *turnstate.Registry) {
	t.Helper()
	client, err := judgment.NewClient(judgment.Config{
		APIKey:   "test-key",
		Endpoint: stub.server.URL,
		Logger:   slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	registry := turnstate.New(time.Now)
	return judgment.NewIntentChecker(client, stubOptIn(enabled), registry, registry), registry
}

// intentProposal runs one Notion append proposal through the real approval delivery and returns
// the message text the user saw and whether the record was marked warned. The check never changes
// the stored summary.
func intentProposal(t *testing.T, stub *typeSafeStub, enabled bool, messages ...string) (string, bool) {
	t.Helper()
	return intentProposalWith(t, stub, enabled, nil, messages...)
}

func intentProposalWith(t *testing.T, stub *typeSafeStub, enabled bool, prepare func(*turnstate.Registry), messages ...string) (string, bool) {
	t.Helper()
	runtime := newControlledRuntime()
	h := newConversationHarnessWithOptions(t, runtime, harnessOptions{notion: writableNotionSimulator(t)})
	h.provision("alice", "acct-alice-1111")
	h.installNotionToken("alice", aliceNotionToken)
	h.start()
	h.enableNotionWrites(1, 2, 101)

	checker, registry := newIntentChecker(t, stub, enabled)
	for _, message := range messages {
		registry.RecordMessage("alice", 0, message)
	}
	if prepare != nil {
		prepare(registry)
	}
	h.approvals.SetIntentChecker(checker)

	proposal := h.proposeTurn(runtime, 3, "notion_append_blocks", `{"page_id":"page-groceries","paragraphs":["Remember bread"]}`)
	confirmData, _ := approvalButtons(t, proposal.keyboard)
	var summary string
	var warned bool
	if err := h.db.QueryRowContext(h.ctx, `SELECT summary, warned FROM approvals WHERE id = ?`, approvalID(confirmData)).Scan(&summary, &warned); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(summary, "⚠️") || strings.Contains(proposal.text, "⚠️") {
		t.Fatalf("a warning was shown: text=%q summary=%q", proposal.text, summary)
	}
	stub.assertNoLeaks(t)
	return proposal.text, warned
}

func TestIntentCheckWarnsOnUnrequestedAction(t *testing.T) {
	t.Parallel()
	stub := newTypeSafeStub(t, 0.1, http.StatusOK)
	text, warned := intentProposal(t, stub, true, "what is the weather like at https://example.com/forecast?", "mail bob@example.com the file /volume1/docs/tax.pdf")
	if !warned {
		t.Fatalf("record not marked warned: text=%q", text)
	}
	if !strings.Contains(text, "Notion · append 1 paragraph(s)") || !strings.Contains(text, "Expires in") {
		t.Fatalf("proposal body lost: %q", text)
	}
	if len(stub.requests()) != 1 {
		t.Fatalf("requests = %d, want 1", len(stub.requests()))
	}
}

func TestIntentCheckLeavesRequestedActionAlone(t *testing.T) {
	t.Parallel()
	stub := newTypeSafeStub(t, 0.9, http.StatusOK)
	if _, warned := intentProposal(t, stub, true, "add bread to my shopping page"); warned {
		t.Fatal("a requested action was marked warned")
	}
	if len(stub.requests()) != 1 {
		t.Fatalf("requests = %d, want 1", len(stub.requests()))
	}
}

func TestIntentCheckFailsOpenOnServerError(t *testing.T) {
	t.Parallel()
	stub := newTypeSafeStub(t, 0.1, http.StatusInternalServerError)
	text, warned := intentProposal(t, stub, true, "hello")
	if warned {
		t.Fatalf("marked warned after a failed check: %q", text)
	}
	if !strings.Contains(text, "Expires in") {
		t.Fatalf("proposal not sent: %q", text)
	}
}

func TestIntentCheckSeesConfirmationWithThePriorRequest(t *testing.T) {
	t.Parallel()
	stub := newTypeSafeStub(t, 0.9, http.StatusOK)
	if _, warned := intentProposal(t, stub, true, "add milk to my shopping page", "yes"); warned {
		t.Fatal("a confirmed request was marked warned")
	}
	requests := stub.requests()
	if len(requests) != 1 {
		t.Fatalf("requests = %d, want 1", len(requests))
	}
	if recent := requests[0]["recent_exchange"]; recent != "user: add milk to my shopping page\nuser: yes" {
		t.Fatalf("recent_exchange = %q", recent)
	}
}

func TestIntentCheckSeesTheAssistantQuestionButNeverTheTurnsOwnReply(t *testing.T) {
	t.Parallel()
	stub := newTypeSafeStub(t, 0.9, http.StatusOK)
	checker, registry := newIntentChecker(t, stub, true)
	runtime := newControlledRuntime()
	h := newConversationHarnessWithOptions(t, runtime, harnessOptions{notion: writableNotionSimulator(t), providers: []tools.Provider{outsideProvider{}}, recent: registry})
	h.provision("alice", "acct-alice-1111")
	h.installNotionToken("alice", aliceNotionToken)
	h.start()
	h.enableNotionWrites(1, 2, 101)
	h.approvals.SetIntentChecker(checker)

	h.push(textUpdate(3, 101, "hello"))
	receive(t, h.ctx, runtime.calls).answer <- agentruntime.RunResult{}
	h.wantReply(101, 3, localetest.English(conversation.UnavailableReply))
	h.waitState(3, "delivered")

	h.push(textUpdate(4, 101, "what about tea"))
	call := receive(t, h.ctx, runtime.calls)
	if result, err := call.request.Tools.Executor.Execute(call.ctx, addCall("fact", "likes tea")); err != nil || result.IsError {
		t.Fatalf("memory_add = %+v %v", result, err)
	}
	call.answer <- agentruntime.RunResult{Response: "Shall I remember that you take it without sugar?"}
	h.wantReply(101, 4, "Shall I remember that you take it without sugar?\n\nRemembered: likes tea")
	h.waitState(4, "delivered")

	// After outside content the write becomes a proposal, judged before this turn's reply is kept.
	h.push(textUpdate(5, 101, "yes"))
	call = receive(t, h.ctx, runtime.calls)
	for _, toolCall := range []agentruntime.ToolCall{memoryCall("read_outside", `{}`), addCall("fact", "takes tea without sugar")} {
		if result, err := call.request.Tools.Executor.Execute(call.ctx, toolCall); err != nil || result.IsError {
			t.Fatalf("%s = %+v %v", toolCall.Name, result, err)
		}
	}
	call.answer <- agentruntime.RunResult{Response: "Noted once you confirm."}
	h.wantReply(101, 5, "Noted once you confirm.")
	h.waitState(5, "delivered")
	proposal := h.nextMessage()
	confirmData, _ := approvalButtons(t, proposal.keyboard)
	h.push(callbackUpdate(6, 101, proposal.messageID, confirmData))
	h.wantAnswer(6)
	h.nextEdit()
	h.continueTurn(runtime, 6)

	// A Notion write is a private tool, so its conversation keeps its replies from TypeSafe.
	h.proposeTurn(runtime, 7, "notion_append_blocks", `{"page_id":"page-groceries","paragraphs":["Remember bread"]}`)
	h.push(textUpdate(8, 101, "thanks"))
	receive(t, h.ctx, runtime.calls).answer <- agentruntime.RunResult{Response: "You're welcome."}
	h.wantReply(101, 8, "You're welcome.")
	h.waitState(8, "delivered")
	h.proposeTurn(runtime, 9, "notion_append_blocks", `{"page_id":"page-groceries","paragraphs":["Remember butter"]}`)

	want := []string{
		"user: what about tea\nassistant: Shall I remember that you take it without sugar?\nuser: yes",
		"user: yes\nassistant: Noted once you confirm.\nuser: please write to notion",
		"assistant: Noted once you confirm.\nuser: thanks\nuser: please write to notion",
	}
	requests := stub.requests()
	if len(requests) != len(want) {
		t.Fatalf("requests = %d, want %d", len(requests), len(want))
	}
	for index, request := range requests {
		if got := request["recent_exchange"]; got != want[index] {
			t.Fatalf("request %d recent_exchange = %q, want %q", index, got, want[index])
		}
	}
	stub.assertNoLeaks(t)
}

func TestIntentCheckSendsNothingWithoutOptIn(t *testing.T) {
	t.Parallel()
	stub := newTypeSafeStub(t, 0.1, http.StatusOK)
	text, warned := intentProposal(t, stub, false, "hello")
	if warned || len(stub.requests()) != 0 {
		t.Fatalf("text=%q warned=%v requests=%d", text, warned, len(stub.requests()))
	}
}

func TestIntentCheckUsesStricterThresholdAfterExposure(t *testing.T) {
	t.Parallel()
	exposed := newTypeSafeStub(t, 0.4, http.StatusOK)
	if _, warned := intentProposalWith(t, exposed, true, func(r *turnstate.Registry) { r.MarkExposed("alice") }, "add bread to my shopping page"); !warned {
		t.Fatal("exposed principal's record not marked warned")
	}

	clean := newTypeSafeStub(t, 0.4, http.StatusOK)
	if _, warned := intentProposal(t, clean, true, "add bread to my shopping page"); warned {
		t.Fatal("unexposed principal's record marked warned")
	}
}

func TestIntentCheckWarnsWithoutRequestWhenSuspicious(t *testing.T) {
	t.Parallel()
	stub := newTypeSafeStub(t, 0.9, http.StatusOK)
	if _, warned := intentProposalWith(t, stub, true, func(r *turnstate.Registry) { r.MarkSuspicious("alice") }, "add bread to my shopping page"); !warned {
		t.Fatal("suspicious principal's record not marked warned")
	}
	if len(stub.requests()) != 0 {
		t.Fatalf("requests = %d, want 0", len(stub.requests()))
	}
}

// After outside content the intent gate reads a one-time job as the message it sends the user, so a
// plain request for a timed message can match it, and the job is scheduled at once.
func TestTheGateReadsAOneTimeJobAsAMessageToTheUser(t *testing.T) {
	t.Parallel()
	runtime := newControlledRuntime()
	clock := newTestClock(t, mondayMorning)
	stub := newTypeSafeStub(t, 0.65, http.StatusOK)
	checker, registry := newIntentChecker(t, stub, true)
	h := newConversationHarnessWithOptions(t, runtime, harnessOptions{schedules: clock, providers: []tools.Provider{outsideProvider{}}, recent: registry})
	h.provision("alice", "account-alice")
	h.approvals.SetIntentGate(checker)
	h.start()

	h.wantDirect(h.ownDataTurn(runtime, 1, true, "schedule_propose", `{"name":"Strike check","at":"2026-09-28 10:00","prompt":"Tell me what the strike news says."}`), "schedule_propose")
	requests := stub.requests()
	if len(requests) != 1 || requests[0]["action"] != `schedule one-time message to you "Strike check" using tool schedule_propose` {
		t.Fatalf("gate requests = %v", requests)
	}
}
