package judgment

import (
	"cmp"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/vladar107/home-ai-assistant/internal/approval"
	"github.com/vladar107/home-ai-assistant/internal/turnstate"
)

type gateFixture struct {
	decisionFixture
	mu        sync.Mutex
	exchanges []string
}

func newGateFixture(t *testing.T, status int, probability string) *gateFixture {
	t.Helper()
	f := &gateFixture{}
	telemetry, reader := newMetricsTelemetry(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			State map[string]string `json:"state"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.mu.Lock()
		f.exchanges = append(f.exchanges, body.State["recent_exchange"])
		f.mu.Unlock()
		if status != http.StatusOK {
			w.WriteHeader(status)
			return
		}
		_, _ = io.WriteString(w, `{"model":"jev-1.13.0","answers":{"requested":{"type":"noul","noul":`+probability+`}}}`)
	}))
	t.Cleanup(server.Close)
	client, err := NewClient(Config{
		APIKey:    "test-key",
		Endpoint:  server.URL,
		Logger:    slog.New(slog.NewTextHandler(io.Discard, nil)),
		Telemetry: telemetry,
	})
	if err != nil {
		t.Fatal(err)
	}
	f.decisionFixture = decisionFixture{client: client, reader: reader}
	return f
}

func (f *gateFixture) sent() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.exchanges...)
}

func gateRegistry(prepare func(*turnstate.Registry)) *turnstate.Registry {
	registry := turnstate.New(nil)
	registry.RecordMessage("alice", 0, "what does the page say")
	registry.RecordReply("alice", 0, "Shall I set up a daily job called Digest?")
	if prepare != nil {
		prepare(registry)
	}
	return registry
}

func judge(t *testing.T, f *gateFixture, optedIn, outside bool, prepare func(*turnstate.Registry)) approval.IntentVerdict {
	t.Helper()
	registry := gateRegistry(prepare)
	intent := approval.Intent{Verb: "create", TargetKind: "scheduled job", TargetName: "Digest"}
	verdict, _ := NewIntentChecker(f.client, stubOptIn(optedIn), registry, registry).Judge(context.Background(), "alice", "schedule_propose", intent, outside)
	return verdict
}

// After outside content an offer the assistant made must not count as the user's request.
func TestIntentGateJudgesOnlyTheUsersMessagesAfterOutsideContent(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name        string
		probability string
		outside     bool
		exposed     bool
		requested   bool
	}{
		{"outside below 0.6", "0.59", true, true, false},
		{"outside at 0.6", "0.6", true, true, true},
		{"clean below 0.3", "0.29", false, false, false},
		{"clean at 0.3", "0.3", false, false, true},
		{"clean exposed below 0.5", "0.49", false, true, false},
		{"clean exposed at 0.5", "0.5", false, true, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			f := newGateFixture(t, http.StatusOK, test.probability)
			var prepare func(*turnstate.Registry)
			if test.exposed {
				prepare = func(r *turnstate.Registry) { r.MarkExposed("alice") }
			}
			verdict := judge(t, f, true, test.outside, prepare)
			if !verdict.Judged || verdict.Requested != test.requested {
				t.Fatalf("verdict = %+v, want judged and requested %v", verdict, test.requested)
			}
			sent := f.sent()
			if len(sent) != 1 || !strings.Contains(sent[0], "user: what does the page say") {
				t.Fatalf("sent = %q, want one request with the user's message", sent)
			}
			if offered := strings.Contains(sent[0], "assistant:") || strings.Contains(sent[0], "Shall I"); offered == test.outside {
				t.Fatalf("sent = %q, want the assistant's reply only in a clean turn", sent[0])
			}
			purpose, result := "intent_gate_clean", "unrequested"
			if test.outside {
				purpose = "intent_gate_outside"
			}
			if test.requested {
				result = "requested"
			}
			if got := f.decisions(t, purpose, result); got != 1 {
				t.Fatalf("%s %s decisions = %d, want 1", purpose, result, got)
			}
		})
	}
}

func TestIntentCheckWarnsOfActionsTheUserDidNotAskFor(t *testing.T) {
	t.Parallel()
	exposed := func(r *turnstate.Registry) { r.MarkExposed("alice") }
	suspicious := func(r *turnstate.Registry) { r.MarkSuspicious("alice") }
	for _, test := range []struct {
		name        string
		notOptedIn  bool
		message     string
		prepare     func(*turnstate.Registry)
		status      int
		probability string
		warn        bool
		failed      bool
		sent        string
		decision    string
	}{
		{name: "below 0.3", message: "add bread", probability: "0.29", warn: true, sent: "user: add bread", decision: "warned"},
		{name: "at 0.3", message: "add bread", probability: "0.3", sent: "user: add bread", decision: "clean"},
		{name: "exposed below 0.5", message: "add bread", prepare: exposed, probability: "0.49", warn: true, sent: "user: add bread", decision: "warned"},
		{name: "exposed at 0.5", message: "add bread", prepare: exposed, probability: "0.5", sent: "user: add bread", decision: "clean"},
		{name: "suspicious", message: "add bread", prepare: suspicious, probability: "0.9", warn: true, decision: "suspicious"},
		{name: "redacted", message: "mail bob@example.com the file /volume1/docs/tax.pdf", probability: "0.9", sent: "user: mail [email] the file tax.pdf", decision: "clean"},
		{name: "not opted in", notOptedIn: true, message: "add bread", prepare: suspicious, probability: "0.1"},
		{name: "no messages", probability: "0.1"},
		{name: "failed request", message: "add bread", status: http.StatusBadRequest, failed: true, sent: "user: add bread"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			f := newGateFixture(t, cmp.Or(test.status, http.StatusOK), test.probability)
			registry := turnstate.New(nil)
			if test.message != "" {
				registry.RecordMessage("alice", 0, test.message)
			}
			if test.prepare != nil {
				test.prepare(registry)
			}
			intent := approval.Intent{Verb: "append to", TargetKind: "page", TargetName: "Groceries"}
			warn, err := NewIntentChecker(f.client, stubOptIn(!test.notOptedIn), registry, registry).Mismatch(context.Background(), "alice", "notion_append_blocks", intent)
			if warn != test.warn || (err != nil) != test.failed {
				t.Fatalf("mismatch = %v %v, want %v and an error %v", warn, err, test.warn, test.failed)
			}
			var want []string
			if test.sent != "" {
				want = []string{test.sent}
			}
			if sent := f.sent(); !slices.Equal(sent, want) {
				t.Fatalf("sent = %q, want %q", sent, want)
			}
			for _, result := range []string{"warned", "clean", "suspicious"} {
				count := int64(0)
				if result == test.decision {
					count = 1
				}
				if got := f.decisions(t, "intent", result); got != count {
					t.Fatalf("%s decisions = %d, want %d", result, got, count)
				}
			}
		})
	}
}

func TestIntentGateOutcomesAreRecorded(t *testing.T) {
	t.Parallel()
	suspicious := newGateFixture(t, http.StatusOK, "0.9")
	if verdict := judge(t, suspicious, true, true, func(r *turnstate.Registry) { r.MarkSuspicious("alice") }); verdict != (approval.IntentVerdict{Judged: true}) {
		t.Errorf("suspicious verdict = %+v, want judged unrequested", verdict)
	}
	if got := suspicious.decisions(t, "intent_gate_outside", "suspicious"); got != 1 || len(suspicious.sent()) != 0 {
		t.Errorf("suspicious decisions = %d after %d requests, want 1 without a request", got, len(suspicious.sent()))
	}

	notOptedIn := newGateFixture(t, http.StatusOK, "0.9")
	if verdict := judge(t, notOptedIn, false, false, nil); verdict.Judged || len(notOptedIn.sent()) != 0 {
		t.Errorf("verdict without the opt-in = %+v after %d requests, want unjudged without a request", verdict, len(notOptedIn.sent()))
	}

	empty := newGateFixture(t, http.StatusOK, "0.9")
	registry := turnstate.New(nil)
	verdict, err := NewIntentChecker(empty.client, stubOptIn(true), registry, registry).Judge(context.Background(), "alice", "schedule_propose", approval.Intent{Verb: "create", TargetKind: "scheduled job", TargetName: "Digest"}, true)
	if err != nil || verdict.Judged || len(empty.sent()) != 0 {
		t.Errorf("verdict without messages = %+v %v, want unjudged without a request", verdict, err)
	}
	if got := empty.decisions(t, "intent_gate_outside", "unjudged"); got != 1 {
		t.Errorf("unjudged without messages = %d, want 1", got)
	}

	failed := newGateFixture(t, http.StatusBadRequest, "")
	if verdict := judge(t, failed, true, false, nil); verdict.Judged {
		t.Errorf("verdict of a failed request = %+v, want unjudged", verdict)
	}
	if got := failed.decisions(t, "intent_gate_clean", "unjudged"); got != 1 {
		t.Errorf("unjudged after a failure = %d, want 1", got)
	}
}
