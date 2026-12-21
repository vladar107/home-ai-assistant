package approval_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vladar107/home-ai-assistant/internal/approval"
	"github.com/vladar107/home-ai-assistant/internal/identity"
	"github.com/vladar107/home-ai-assistant/internal/locale"
	"github.com/vladar107/home-ai-assistant/internal/store/sqlite"
	"github.com/vladar107/home-ai-assistant/internal/testutil"
)

type userChat struct{}

func (userChat) UserChatRequest(context.Context) (string, bool) { return "request-1", true }
func (userChat) External(context.Context, string) bool          { return false }
func (userChat) Exposed(context.Context, string) bool           { return false }
func (userChat) Suspicious(context.Context, string) bool        { return false }

// cancellingDeliverer ends the delivery the way a newer turn of the tab does, right after the
// "Done" message went out.
type cancellingDeliverer struct {
	quietDeliverer
	cancel context.CancelFunc
	sent   int
}

func (d *cancellingDeliverer) SendDirectActions(context.Context, int64, approval.DirectActions) (int64, error) {
	d.sent++
	d.cancel()
	return 7, nil
}

// A "Done" message that went out is recorded even when the delivery is cancelled right after the
// send, so the next delivery does not post it again.
func TestDoneMessageIsRecordedWhenTheDeliveryIsCancelled(t *testing.T) {
	t.Parallel()
	store := testutil.OpenStore(t, filepath.Join(t.TempDir(), "assistant.sqlite"))
	t.Cleanup(func() { _ = store.Close() })
	if err := store.BootstrapConfiguredPrincipals(t.Context(), []identity.ConfiguredPrincipal{{ID: "alice", DisplayName: "Alice", TelegramUserID: 101}}); err != nil {
		t.Fatal(err)
	}
	deliverer := &cancellingDeliverer{}
	service, err := approval.NewService(approval.Config{}, store, deliverer, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	if err := service.RegisterExecutor(chooseExecutor{}); err != nil {
		t.Fatal(err)
	}
	service.SetExposure(userChat{})
	if text, err := service.Act(t.Context(), "alice", chooseProposal("Save the note A")); err != nil {
		t.Fatalf("act = %q %v", text, err)
	}

	delivery, cancel := context.WithCancel(t.Context())
	deliverer.cancel = cancel
	_ = service.AfterDelivery(delivery, "alice", 101)
	if err := service.AfterDelivery(t.Context(), "alice", 101); err != nil {
		t.Fatal(err)
	}
	if deliverer.sent != 1 {
		t.Fatalf("%d Done messages sent, want the one", deliverer.sent)
	}
}

// gatedDeliverer holds the first "Done" message until it is released.
type gatedDeliverer struct {
	quietDeliverer
	release chan struct{}
	once    sync.Once
}

func (d *gatedDeliverer) SendDirectActions(context.Context, int64, approval.DirectActions) (int64, error) {
	d.once.Do(func() { <-d.release })
	return 7, nil
}

// listingRepository reports each finished listing of the unsent direct records.
type listingRepository struct {
	approval.Repository
	listed chan struct{}
}

func (r listingRepository) UnsentDirectApprovals(ctx context.Context, principalID string, threadID int64, now time.Time) ([]approval.Record, error) {
	records, err := r.Repository.UnsentDirectApprovals(ctx, principalID, threadID, now)
	r.listed <- struct{}{}
	return records, err
}

// A delivery that finds the records another delivery sent while it waited for the principal's lock
// sends nothing, and does not fail on the empty list.
func TestDoneMessageDeliveryFindsTheRecordsAlreadySent(t *testing.T) {
	t.Parallel()
	store := testutil.OpenStore(t, filepath.Join(t.TempDir(), "assistant.sqlite"))
	t.Cleanup(func() { _ = store.Close() })
	if err := store.BootstrapConfiguredPrincipals(t.Context(), []identity.ConfiguredPrincipal{{ID: "alice", DisplayName: "Alice", TelegramUserID: 101}}); err != nil {
		t.Fatal(err)
	}
	listed := make(chan struct{}, 8)
	deliverer := &gatedDeliverer{release: make(chan struct{})}
	service, err := approval.NewService(approval.Config{}, listingRepository{Repository: store, listed: listed}, deliverer, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	if err := service.RegisterExecutor(chooseExecutor{}); err != nil {
		t.Fatal(err)
	}
	service.SetExposure(userChat{})
	if text, err := service.Act(t.Context(), "alice", chooseProposal("Save the note A")); err != nil {
		t.Fatalf("act = %q %v", text, err)
	}

	var deliveries sync.WaitGroup
	for range 2 {
		deliveries.Add(1)
		go func() {
			defer deliveries.Done()
			if err := service.AfterDelivery(t.Context(), "alice", 101); err != nil {
				t.Error(err)
			}
		}()
	}
	// Both deliveries list the record as unsent, and the first lists it again under the lock, before
	// the first one is let finish.
	for range 3 {
		select {
		case <-listed:
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for the deliveries to list the records")
		}
	}
	close(deliverer.release)
	deliveries.Wait()
}

// unrecordedRepository fails to record every message that shows records.
type unrecordedRepository struct{ approval.Repository }

func (unrecordedRepository) SetApprovalShownMessage(context.Context, string, string, []string, int64, int64, approval.WidgetKind) error {
	return errors.New("database is locked")
}

// A "Done" message whose recording fails is still sent without failing the delivery; its records
// stay unsent, so the next delivery sends it again.
func TestDoneMessageIsSentWhenItsRecordingFails(t *testing.T) {
	t.Parallel()
	store := testutil.OpenStore(t, filepath.Join(t.TempDir(), "assistant.sqlite"))
	t.Cleanup(func() { _ = store.Close() })
	if err := store.BootstrapConfiguredPrincipals(t.Context(), []identity.ConfiguredPrincipal{{ID: "alice", DisplayName: "Alice", TelegramUserID: 101}}); err != nil {
		t.Fatal(err)
	}
	deliverer := &countingDeliverer{}
	var logs bytes.Buffer
	service, err := approval.NewService(approval.Config{}, unrecordedRepository{Repository: store}, deliverer, slog.New(slog.NewTextHandler(&logs, nil)))
	if err != nil {
		t.Fatal(err)
	}
	if err := service.RegisterExecutor(chooseExecutor{}); err != nil {
		t.Fatal(err)
	}
	service.SetExposure(userChat{})
	if text, err := service.Act(t.Context(), "alice", chooseProposal("Save the note A")); err != nil {
		t.Fatalf("act = %q %v", text, err)
	}

	for range 2 {
		if err := service.AfterDelivery(t.Context(), "alice", 101); err != nil {
			t.Fatal(err)
		}
	}
	if deliverer.done != 2 {
		t.Fatalf("%d Done messages sent, want one per delivery", deliverer.done)
	}
	if got := strings.Count(logs.String(), "approval.direct.unrecorded"); got != 2 || !strings.Contains(logs.String(), "database is locked") {
		t.Fatalf("logs = %q, want two unrecorded warnings with the error", logs.String())
	}
}

// A card whose recording fails returns the error from the delivery and leaves its records without a
// message, so the card is sent again.
func TestCardWhoseRecordingFailsStaysUnrecorded(t *testing.T) {
	t.Parallel()
	store := testutil.OpenStore(t, filepath.Join(t.TempDir(), "assistant.sqlite"))
	t.Cleanup(func() { _ = store.Close() })
	if err := store.BootstrapConfiguredPrincipals(t.Context(), []identity.ConfiguredPrincipal{{ID: "alice", DisplayName: "Alice", TelegramUserID: 101}}); err != nil {
		t.Fatal(err)
	}
	service, err := approval.NewService(approval.Config{}, unrecordedRepository{Repository: store}, quietDeliverer{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	if err := service.RegisterExecutor(chooseExecutor{}); err != nil {
		t.Fatal(err)
	}
	record, err := service.Propose(t.Context(), "alice", chooseProposal("Save the note A"))
	if err != nil {
		t.Fatal(err)
	}

	if err := service.AfterDelivery(t.Context(), "alice", 101); err == nil || !strings.Contains(err.Error(), "database is locked") {
		t.Fatalf("delivery = %v, want the recording error", err)
	}
	if loaded, _, err := store.LoadApproval(t.Context(), record.ID); err != nil || loaded.MessageID != 0 {
		t.Fatalf("record = %+v %v, want it without a message", loaded, err)
	}
}

// chatRequest is the chat request openChatRequestStore records for Alice.
const chatRequest = "33333333-3333-4333-8333-333333333333"

// openChatRequestStore opens a store with Alice and one chat request of hers in a conversation.
func openChatRequestStore(t *testing.T) *sqlite.Store {
	t.Helper()
	path := filepath.Join(t.TempDir(), "assistant.sqlite")
	store := testutil.OpenStore(t, path)
	t.Cleanup(func() { _ = store.Close() })
	if err := store.BootstrapConfiguredPrincipals(t.Context(), []identity.ConfiguredPrincipal{{ID: "alice", DisplayName: "Alice", TelegramUserID: 101}}); err != nil {
		t.Fatal(err)
	}
	const sessionID = "11111111-1111-4111-8111-111111111111"
	db := testutil.OpenDB(t, path)
	for _, statement := range []string{
		`INSERT INTO conversation_sessions (id, principal_id, runtime_session_id) VALUES ('` + sessionID + `', 'alice', 'aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa')`,
		`INSERT INTO conversation_requests (id, bot_user_id, telegram_update_id, telegram_message_id, principal_id, chat_id, session_id, message)
		 VALUES ('` + chatRequest + `', 999, 7, 1007, 'alice', 101, '` + sessionID + `', 'save the notes')`,
	} {
		if _, err := db.ExecContext(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}
	return store
}

// chatTurn names one chat request for every call.
type chatTurn struct{ requestID string }

func (t chatTurn) ChatRequest(context.Context) (string, bool) { return t.requestID, true }

// sentMessage is one message a numberingDeliverer posted.
type sentMessage struct {
	id      int64
	text    string
	buttons bool
}

// numberingDeliverer gives every message it posts the next message ID and keeps it.
type numberingDeliverer struct {
	quietDeliverer
	sent []sentMessage
}

func (d *numberingDeliverer) post(text string, buttons bool) int64 {
	id := int64(100 + len(d.sent))
	d.sent = append(d.sent, sentMessage{id: id, text: text, buttons: buttons})
	return id
}

func (d *numberingDeliverer) SendText(_ context.Context, _ int64, text string, _ bool) (int64, error) {
	return d.post(text, false), nil
}

func (d *numberingDeliverer) SendProposal(_ context.Context, _ int64, shown approval.Shown, _ approval.Buttons) (int64, approval.WidgetKind, error) {
	return d.post(shown.Text, true), approval.NotWidget, nil
}

// secondUnrecordedRepository fails to record the second message that shows records.
type secondUnrecordedRepository struct {
	approval.Repository
	calls int
}

func (r *secondUnrecordedRepository) SetApprovalShownMessage(ctx context.Context, principalID, requestID string, ids []string, chatID, messageID int64, widget approval.WidgetKind) error {
	r.calls++
	if r.calls == 2 {
		return errors.New("database is locked")
	}
	return r.Repository.SetApprovalShownMessage(ctx, principalID, requestID, ids, chatID, messageID, widget)
}

// A bundle split over several messages whose second part fails to record returns the error after
// that part, keeps the first part recorded as a reply, and the next delivery sends the bundle again
// from the unrecorded part on.
func TestSplitBundleWhoseSecondPartFailsToRecordIsResentFromThatPart(t *testing.T) {
	t.Parallel()
	store := openChatRequestStore(t)
	deliverer := &numberingDeliverer{}
	service, err := approval.NewService(approval.Config{}, &secondUnrecordedRepository{Repository: store}, deliverer, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	if err := service.RegisterExecutor(chooseExecutor{}); err != nil {
		t.Fatal(err)
	}
	service.SetConversations(nil, chatTurn{requestID: chatRequest})
	for _, name := range []string{"A", "B", "C"} {
		if _, err := service.Propose(t.Context(), "alice", chooseProposal("Save the note "+name+" "+strings.Repeat(name, 1500))); err != nil {
			t.Fatal(err)
		}
	}
	origin := func(messageID int64) (string, bool) {
		t.Helper()
		origin, found, err := store.ReplyOrigin(t.Context(), "alice", messageID)
		if err != nil {
			t.Fatal(err)
		}
		return origin.RequestID, found
	}

	if err := service.AfterDelivery(t.Context(), "alice", 101); err == nil || !strings.Contains(err.Error(), "database is locked") {
		t.Fatalf("first delivery = %v, want the recording error", err)
	}
	if len(deliverer.sent) != 2 {
		t.Fatalf("first delivery sent %d messages, want it stopped after the second part", len(deliverer.sent))
	}
	if request, found := origin(deliverer.sent[0].id); !found || request != chatRequest {
		t.Fatalf("first part's origin = %q %v, want request %s", request, found, chatRequest)
	}
	if _, found := origin(deliverer.sent[1].id); found {
		t.Fatal("the unrecorded second part is a reply")
	}

	if err := service.AfterDelivery(t.Context(), "alice", 101); err != nil {
		t.Fatal(err)
	}
	resent := deliverer.sent[2:]
	if len(resent) != 2 || resent[0].text != deliverer.sent[1].text || resent[0].buttons || !resent[1].buttons || !strings.Contains(resent[1].text, "Save the note C") {
		t.Fatalf("second delivery sent %+v, want the second part again and the last part with the buttons", resent)
	}
	for _, message := range resent {
		if request, found := origin(message.id); !found || request != chatRequest {
			t.Fatalf("origin of resent message %d = %q %v, want request %s", message.id, request, found, chatRequest)
		}
	}
}

// cancellingCards ends the delivery the way a newer turn of the tab does, right after a card went
// out.
type cancellingCards struct {
	numberingDeliverer
	cancel context.CancelFunc
}

func (d *cancellingCards) SendProposal(_ context.Context, _ int64, shown approval.Shown, buttons approval.Buttons) (int64, approval.WidgetKind, error) {
	d.cancel()
	return d.post(shown.Text, true), buttons.Kind, nil
}

type widgetsOn struct{}

func (widgetsOn) Enabled(context.Context, string) (bool, error) { return true, nil }

// A card or a change set that went out is recorded on its records and as a reply even when the
// delivery is cancelled right after the send, so the next delivery does not post it again.
func TestCardIsRecordedWhenTheDeliveryIsCancelled(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name    string
		widgets bool
		notes   []string
		kind    approval.WidgetKind
	}{
		{"card", false, []string{"A"}, approval.NotWidget},
		{"change set", true, []string{"A", "B"}, approval.ChangesWidget},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			store := openChatRequestStore(t)
			deliverer := &cancellingCards{}
			service, err := approval.NewService(approval.Config{}, store, deliverer, slog.New(slog.NewTextHandler(io.Discard, nil)))
			if err != nil {
				t.Fatal(err)
			}
			if err := service.RegisterExecutor(chooseExecutor{}); err != nil {
				t.Fatal(err)
			}
			service.SetConversations(nil, chatTurn{requestID: chatRequest})
			if test.widgets {
				service.SetWidgets(widgetsOn{})
			}
			var records []approval.Record
			for _, note := range test.notes {
				record, err := service.Propose(t.Context(), "alice", chooseProposal("Save the note "+note))
				if err != nil {
					t.Fatal(err)
				}
				records = append(records, record)
			}

			delivery, cancel := context.WithCancel(t.Context())
			deliverer.cancel = cancel
			if err := service.AfterDelivery(delivery, "alice", 101); err != nil {
				t.Fatal(err)
			}
			if len(deliverer.sent) != 1 {
				t.Fatalf("%d messages sent, want the one card", len(deliverer.sent))
			}
			card := deliverer.sent[0].id
			for _, record := range records {
				if loaded, _, err := store.LoadApproval(t.Context(), record.ID); err != nil || loaded.MessageID != card || loaded.Widget != test.kind {
					t.Fatalf("record = %+v %v, want it shown by message %d as %q", loaded, err, card, test.kind)
				}
			}
			if origin, found, err := store.ReplyOrigin(t.Context(), "alice", card); err != nil || !found || origin.RequestID != chatRequest {
				t.Fatalf("card origin = %+v %v %v, want request %s", origin, found, err, chatRequest)
			}
		})
	}
}

const undoTool = "undo_write"

// undoExecutor can undo its actions and keeps whether each ran after outside content.
type undoExecutor struct {
	mu      sync.Mutex
	origins []bool
}

func (e *undoExecutor) ActionTools() []string { return []string{undoTool} }

func (e *undoExecutor) ExecuteApproved(ctx context.Context, _ approval.Record) (approval.Outcome, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.origins = append(e.origins, approval.OutsideOrigin(ctx))
	return approval.Outcome{Text: "Saved.", Undo: []byte(`{"name":"a"}`)}, nil
}

func (e *undoExecutor) Undo(context.Context, approval.Record, json.RawMessage) (approval.Outcome, error) {
	return approval.Outcome{Text: "Removed."}, nil
}

func (e *undoExecutor) ran() []bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]bool(nil), e.origins...)
}

// turnExposure is a user's chat turn whose exposure a test sets.
type turnExposure struct {
	external   atomic.Bool
	exposed    atomic.Bool
	suspicious atomic.Bool
}

func (*turnExposure) UserChatRequest(context.Context) (string, bool) { return "request-1", true }
func (e *turnExposure) External(context.Context, string) bool        { return e.external.Load() }
func (e *turnExposure) Exposed(context.Context, string) bool {
	return e.exposed.Load() || e.external.Load()
}
func (e *turnExposure) Suspicious(context.Context, string) bool { return e.suspicious.Load() }

// fakeGate answers every judgment with one verdict and keeps the mode of each call.
type fakeGate struct {
	verdict approval.IntentVerdict
	during  func()
	mu      sync.Mutex
	modes   []bool
}

func (g *fakeGate) Judge(_ context.Context, _, _ string, _ approval.Intent, outside bool) (approval.IntentVerdict, error) {
	g.mu.Lock()
	g.modes = append(g.modes, outside)
	g.mu.Unlock()
	if g.during != nil {
		g.during()
	}
	return g.verdict, nil
}

func (g *fakeGate) calls() []bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]bool(nil), g.modes...)
}

// countingChecker counts the intent checks after delivery.
type countingChecker struct{ checks atomic.Int32 }

func (c *countingChecker) Mismatch(context.Context, string, string, approval.Intent) (bool, error) {
	c.checks.Add(1)
	return false, nil
}

type gateFixture struct {
	service  *approval.Service
	store    *sqlite.Store
	exposure *turnExposure
	gate     *fakeGate
	checker  *countingChecker
	undoer   *undoExecutor
}

func newGateFixture(t *testing.T, verdict approval.IntentVerdict) gateFixture {
	t.Helper()
	store := testutil.OpenStore(t, filepath.Join(t.TempDir(), "assistant.sqlite"))
	t.Cleanup(func() { _ = store.Close() })
	if err := store.BootstrapConfiguredPrincipals(t.Context(), []identity.ConfiguredPrincipal{{ID: "alice", DisplayName: "Alice", TelegramUserID: 101}}); err != nil {
		t.Fatal(err)
	}
	service, err := approval.NewService(approval.Config{}, store, quietDeliverer{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	f := gateFixture{service: service, store: store, exposure: &turnExposure{}, gate: &fakeGate{verdict: verdict}, checker: &countingChecker{}, undoer: &undoExecutor{}}
	for _, executor := range []approval.Executor{chooseExecutor{}, f.undoer} {
		if err := service.RegisterExecutor(executor); err != nil {
			t.Fatal(err)
		}
	}
	service.SetExposure(f.exposure)
	service.SetIntentGate(f.gate)
	service.SetIntentChecker(f.checker)
	return f
}

func gatedProposal(tool string, afterOutside bool) approval.Proposal {
	return approval.Proposal{
		Tool:            tool,
		Arguments:       json.RawMessage(`{"name":"a"}`),
		Summary:         "Save the note A",
		Intent:          approval.Intent{Verb: "save", TargetKind: "note", TargetName: "A"},
		ActAfterOutside: afterOutside,
	}
}

var (
	requested   = approval.IntentVerdict{Judged: true, Requested: true}
	unrequested = approval.IntentVerdict{Judged: true}
	unjudged    = approval.IntentVerdict{}
)

// The gate decides a direct action: in a clean turn only a judged unrequested action proposes, marked
// warned with its summary as it was; after outside content only an opted-in, undoable action judged
// requested acts, and its executor learns it was made after outside content. A record the gate
// judged is not checked again after delivery.
func TestIntentGateDecidesDirectActions(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name         string
		verdict      approval.IntentVerdict
		outside      bool
		tool         string
		afterOutside bool
		acts         bool
		gated        []bool
		checks       int32
	}{
		{"clean unjudged acts", unjudged, false, undoTool, false, true, []bool{false}, 1},
		{"clean requested acts", requested, false, chooseTool, false, true, []bool{false}, 0},
		{"clean unrequested proposes", unrequested, false, undoTool, false, false, []bool{false}, 0},
		{"outside requested acts", requested, true, undoTool, true, true, []bool{true}, 0},
		{"outside without the flag proposes", requested, true, undoTool, false, false, nil, 1},
		{"outside without undo proposes", requested, true, chooseTool, true, false, nil, 1},
		{"outside unjudged proposes", unjudged, true, undoTool, true, false, []bool{true}, 1},
		{"outside unrequested proposes", unrequested, true, undoTool, true, false, []bool{true}, 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			f := newGateFixture(t, test.verdict)
			f.exposure.external.Store(test.outside)
			text, record, err := f.service.ActRecord(t.Context(), "alice", gatedProposal(test.tool, test.afterOutside))
			if err != nil {
				t.Fatal(err)
			}
			if acted := strings.HasPrefix(text, "Done:"); acted != test.acts || acted != (record == nil) {
				t.Fatalf("result = %q with record %v, want acted %v", text, record, test.acts)
			}
			if !test.acts && text != approval.ProposedText {
				t.Fatalf("result = %q, want a proposal", text)
			}
			if fmt.Sprint(f.gate.calls()) != fmt.Sprint(test.gated) {
				t.Fatalf("gate calls in outside mode = %v, want %v", f.gate.calls(), test.gated)
			}
			if test.acts && test.tool == undoTool && fmt.Sprint(f.undoer.ran()) != fmt.Sprint([]bool{test.outside}) {
				t.Fatalf("executor origins = %v, want outside %v", f.undoer.ran(), test.outside)
			}
			if !test.acts && len(f.undoer.ran()) != 0 {
				t.Fatal("a proposal ran its executor")
			}
			if record != nil {
				stored, _, err := f.store.LoadApproval(t.Context(), record.ID)
				warned := test.name == "clean unrequested proposes"
				if err != nil || stored.Warned != warned || stored.Summary != "Save the note A" {
					t.Fatalf("proposal = %+v %v, want warned %v", stored, err, warned)
				}
			}
			if err := f.service.AfterDelivery(t.Context(), "alice", 101); err != nil {
				t.Fatal(err)
			}
			if got := f.checker.checks.Load(); got != test.checks {
				t.Fatalf("intent checks after delivery = %d, want %d", got, test.checks)
			}
		})
	}
}

// A run that turns external while the gate judges proposes, and its executor never runs.
func TestARunThatTurnsExternalDuringTheGateProposes(t *testing.T) {
	t.Parallel()
	f := newGateFixture(t, requested)
	f.gate.during = func() { f.exposure.external.Store(true) }
	text, record, err := f.service.ActRecord(t.Context(), "alice", gatedProposal(undoTool, true))
	if err != nil || text != approval.ProposedText || record == nil {
		t.Fatalf("result = %q %v %v, want a proposal", text, record, err)
	}
	if fmt.Sprint(f.gate.calls()) != fmt.Sprint([]bool{false}) || len(f.undoer.ran()) != 0 {
		t.Fatalf("gate calls = %v, executor runs = %v, want one clean judgment and no run", f.gate.calls(), f.undoer.ran())
	}
}

// After outside content a suspicious conversation proposes without asking the gate, and one that
// turns suspicious while the gate judges proposes too.
func TestASuspiciousConversationProposesAfterOutsideContent(t *testing.T) {
	t.Parallel()
	f := newGateFixture(t, requested)
	f.exposure.external.Store(true)
	f.exposure.suspicious.Store(true)
	if text, err := f.service.Act(t.Context(), "alice", gatedProposal(undoTool, true)); err != nil || text != approval.ProposedText {
		t.Fatalf("result = %q %v, want a proposal", text, err)
	}
	if len(f.gate.calls()) != 0 || len(f.undoer.ran()) != 0 {
		t.Fatalf("gate calls = %v, executor runs = %v, want neither", f.gate.calls(), f.undoer.ran())
	}

	during := newGateFixture(t, requested)
	during.exposure.external.Store(true)
	during.gate.during = func() { during.exposure.suspicious.Store(true) }
	if text, err := during.service.Act(t.Context(), "alice", gatedProposal(undoTool, true)); err != nil || text != approval.ProposedText {
		t.Fatalf("result = %q %v, want a proposal", text, err)
	}
	if fmt.Sprint(during.gate.calls()) != fmt.Sprint([]bool{true}) || len(during.undoer.ran()) != 0 {
		t.Fatalf("gate calls = %v, executor runs = %v, want one outside judgment and no run", during.gate.calls(), during.undoer.ran())
	}
}

// A proposal in a conversation the screener flagged ends its summary with a line that says so, in
// the user's language, even when the summary takes all the room a summary may; one in a conversation
// that was never flagged has no such line.
func TestASuspiciousConversationsProposalEndsWithTheSuspicionLine(t *testing.T) {
	t.Parallel()
	const line = "This conversation read text that tried to instruct the assistant."
	longest := strings.Repeat("a", 2500)
	for !approval.SummaryFits(longest) {
		longest = longest[1:]
	}
	for _, summary := range []string{"Save the note A", longest} {
		f := newGateFixture(t, requested)
		f.exposure.external.Store(true)
		f.exposure.suspicious.Store(true)
		proposal := gatedProposal(undoTool, true)
		proposal.Summary = summary
		text, record, err := f.service.ActRecord(t.Context(), "alice", proposal)
		if err != nil || text != approval.ProposedText || record == nil {
			t.Fatalf("result = %q %v %v, want a proposal", text, record, err)
		}
		stored, _, err := f.store.LoadApproval(t.Context(), record.ID)
		if err != nil || stored.Summary != summary+"\n\n"+line {
			t.Fatalf("stored summary = %q %v, want it to end with the suspicion line", stored.Summary, err)
		}
		if len(stored.Summary) > 2500 {
			t.Fatalf("stored summary takes %d units, more than a bundle message holds", len(stored.Summary))
		}
	}

	russian := newGateFixture(t, requested)
	russian.service.SetLanguages(russian.store)
	if err := russian.store.SaveLanguage(t.Context(), "alice", locale.Russian); err != nil {
		t.Fatal(err)
	}
	russian.exposure.suspicious.Store(true)
	record, err := russian.service.Propose(t.Context(), "alice", gatedProposal(undoTool, false))
	if err != nil || !strings.HasSuffix(record.Summary, "\n\nВ этом разговоре прочитан текст, который пытался давать указания ассистенту.") {
		t.Fatalf("russian proposal = %+v %v", record, err)
	}

	clean := newGateFixture(t, requested)
	clean.exposure.external.Store(true)
	record, err = clean.service.Propose(t.Context(), "alice", gatedProposal(undoTool, false))
	if err != nil || record.Summary != "Save the note A" {
		t.Fatalf("clean proposal = %+v %v, want no suspicion line", record, err)
	}
}

// A strict proposal proposes after household content without asking the gate.
func TestStrictProposalProposesAfterHouseholdContent(t *testing.T) {
	t.Parallel()
	f := newGateFixture(t, requested)
	f.exposure.exposed.Store(true)
	proposal := gatedProposal(undoTool, true)
	proposal.Strict = true
	if text, err := f.service.Act(t.Context(), "alice", proposal); err != nil || text != approval.ProposedText {
		t.Fatalf("result = %q %v, want a proposal", text, err)
	}
	if len(f.gate.calls()) != 0 || len(f.undoer.ran()) != 0 {
		t.Fatalf("gate calls = %v, executor runs = %v, want neither", f.gate.calls(), f.undoer.ran())
	}
}
