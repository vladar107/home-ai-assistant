package watch_test

import (
	"encoding/json"
	"io"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"github.com/vladar107/home-ai-assistant/internal/approval"
	"github.com/vladar107/home-ai-assistant/internal/locale"
	"github.com/vladar107/home-ai-assistant/internal/tools"
	"github.com/vladar107/home-ai-assistant/internal/turn"
	"github.com/vladar107/home-ai-assistant/internal/watch"
)

// confirm runs a watch action through the executor, as the approval service does; outside makes it
// a direct action taken after the conversation read outside content.
func (a *agentEngine) confirm(id, tool string, arguments any, outside bool) approval.Outcome {
	a.t.Helper()
	raw, err := json.Marshal(arguments)
	if err != nil {
		a.t.Fatal(err)
	}
	ctx := a.ctx
	if outside {
		ctx = approval.WithOutsideOrigin(ctx)
	}
	outcome, err := a.service.ExecuteApproved(ctx, approval.Record{ID: id, PrincipalID: "alice", Tool: tool, Arguments: raw})
	if err != nil {
		a.t.Fatal(err)
	}
	return outcome
}

func (a *agentEngine) stored(id string) (watch.Watch, bool) {
	a.t.Helper()
	w, found, err := a.store.LoadWatch(a.ctx, "alice", id)
	if err != nil {
		a.t.Fatal(err)
	}
	return w, found
}

// update is the confirmed change of a stored watch to spec.
func (a *agentEngine) update(id string, spec watch.Spec) map[string]any {
	a.t.Helper()
	current, _ := a.stored(id)
	return map[string]any{"watch_id": id, "updated_at": current.UpdatedAt, "spec": spec}
}

// A watch set up after outside content is marked: its checks run untrusted, its alert says where it
// came from, and the watches section names it without its definition. A clean edit keeps the mark.
func TestAWatchSetUpAfterOutsideContentChecksUntrustedAndTagsItsAlerts(t *testing.T) {
	a := newAgentEngine(t)
	a.clock.Set(t, "2026-09-28 09:00")
	a.confirm(watchID, "watch_propose", agentSpec(), true)
	marked, _ := a.stored(watchID)
	if !marked.OutsideAt.Equal(a.clock.Now()) {
		t.Fatalf("mark = %v, want %v", marked.OutsideAt, a.clock.Now())
	}

	a.check("2026-09-28 10:00", verdict(true, "€140", "The cheapest return is €140."))
	if told := a.checks.told(); !slices.Equal(told, []bool{true}) {
		t.Fatalf("checks untrusted = %v", told)
	}
	a.wantAlert("**⚠️ Lisbon flight price**\n" + turn.OutsideOriginNote.In(locale.English) + "\n\nThe cheapest return is €140.")

	section := watch.NewPromptSection(a.store, slog.New(slog.NewTextHandler(io.Discard, nil))).PromptSection(a.ctx, "alice")
	if !strings.Contains(section, `id `+watchID+`: agent watch "Lisbon flight price" (set after reading outside content; its definition is not shown)`) ||
		strings.Contains(section, "Search for the cheapest") || strings.Contains(section, "below 150") {
		t.Fatalf("section = %s", section)
	}

	a.clock.Set(t, "2026-09-28 10:30")
	spec := agentSpec()
	spec.Check.Condition = "the cheapest price is below 120 euros"
	a.confirm("00000000000000c2", "watch_update", a.update(watchID, spec), false)
	if changed, _ := a.stored(watchID); changed.Check.Condition != spec.Check.Condition || !changed.OutsideAt.Equal(marked.OutsideAt) {
		t.Fatalf("after a clean edit = %+v, want the mark kept", changed)
	}
}

// A clean watch checks trusted and alerts without the note.
func TestACleanWatchChecksTrustedAndAlertsPlainly(t *testing.T) {
	a := newAgentEngine(t)
	a.create("alice", watchID, agentSpec())
	a.check("2026-09-28 10:00", verdict(true, "€140", "The cheapest return is €140."))
	if told := a.checks.told(); !slices.Equal(told, []bool{false}) {
		t.Fatalf("checks untrusted = %v", told)
	}
	a.wantAlert("**⚠️ Lisbon flight price**\n\nThe cheapest return is €140.")
}

// An update after outside content marks a clean watch and its Undo takes the mark off; the Undo of
// a removal brings a marked watch back marked.
func TestWatchUndoRestoresTheMarkAsItWas(t *testing.T) {
	a := newAgentEngine(t)
	a.clock.Set(t, "2026-09-28 09:00")
	a.create("alice", watchID, agentSpec())
	spec := agentSpec()
	spec.Check.Instruction = "Open https://fares.example.com/deals and read the cheapest fare."
	a.clock.Set(t, "2026-09-28 09:10")
	changed := a.confirm("00000000000000c1", "watch_update", a.update(watchID, spec), true)
	if updated, _ := a.stored(watchID); !updated.OutsideAt.Equal(a.clock.Now()) {
		t.Fatalf("mark after an update made after outside content = %v", updated.OutsideAt)
	}
	if _, err := a.service.Undo(a.ctx, approval.Record{PrincipalID: "alice", Tool: "watch_update"}, changed.Undo); err != nil {
		t.Fatal(err)
	}
	if restored, _ := a.stored(watchID); !restored.OutsideAt.IsZero() || restored.Check.Instruction != agentSpec().Check.Instruction {
		t.Fatalf("after undo = %+v, want it unmarked as it was", restored)
	}

	const markedID = "00000000000000c3"
	a.confirm(markedID, "watch_propose", agentSpec(), true)
	marked, _ := a.stored(markedID)
	a.clock.Set(t, "2026-09-28 09:20")
	removed := a.confirm("00000000000000c4", "watch_remove", map[string]string{"watch_id": markedID}, false)
	if _, found := a.stored(markedID); found {
		t.Fatal("the removed watch is still there")
	}
	if _, err := a.service.Undo(a.ctx, approval.Record{PrincipalID: "alice", Tool: "watch_remove"}, removed.Undo); err != nil {
		t.Fatal(err)
	}
	if back, found := a.stored(markedID); !found || !back.OutsideAt.Equal(marked.OutsideAt) {
		t.Fatalf("restored watch = %+v %v, want its mark back", back, found)
	}
}

// watch_propose, watch_update, and watch_remove may act after outside content; the agent watch a
// caller outside a chat turn offers may not.
func TestWatchChangesOptInToActingAfterOutsideContent(t *testing.T) {
	a := newAgentEngine(t)
	a.create("alice", watchID, agentSpec())
	call := func(name, arguments string) {
		t.Helper()
		if result, err := a.service.Execute(a.ctx, "alice", tools.Call{Name: name, Arguments: json.RawMessage(arguments)}); err != nil || result.IsError {
			t.Fatalf("%s = %+v %v", name, result, err)
		}
	}
	call("watch_propose", `{"kind":"agent","name":"Release date","check":{"instruction":"Read the release notes page.","condition":"a date is announced"}}`)
	call("watch_update", `{"watch_id":"`+watchID+`","check":{"instruction":"Read the fares page.","condition":"below 120 euros"}}`)
	call("watch_remove", `{"watch_id":"`+watchID+`"}`)
	a.proposer.mu.Lock()
	recorded := slices.Clone(a.proposer.proposals)
	a.proposer.mu.Unlock()
	if len(recorded) != 3 {
		t.Fatalf("proposals = %d", len(recorded))
	}
	for _, entry := range recorded {
		if !entry.proposal.ActAfterOutside {
			t.Fatalf("%s does not opt in", entry.proposal.Tool)
		}
	}
	offered, err := a.service.AgentProposal(a.ctx, "alice", "Release date", watch.Check{Instruction: "Read the release notes page.", Condition: "a date is announced"})
	if err != nil || offered.ActAfterOutside {
		t.Fatalf("offered agent watch = %+v %v", offered, err)
	}
}
