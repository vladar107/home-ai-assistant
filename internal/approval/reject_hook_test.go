package approval_test

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/vladar107/home-ai-assistant/internal/approval"
)

const rejectTool = "reject_write"

type rejectExecutor struct {
	mu       sync.Mutex
	rejected []approval.Record
	executed []string
	fail     bool
}

func (*rejectExecutor) ActionTools() []string { return []string{rejectTool} }

func (e *rejectExecutor) ExecuteApproved(_ context.Context, record approval.Record) (approval.Outcome, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.executed = append(e.executed, record.ID)
	return approval.Outcome{Text: "Saved."}, nil
}

func (e *rejectExecutor) Rejected(_ context.Context, record approval.Record) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.rejected = append(e.rejected, record)
	if e.fail {
		return errors.New("hook failed")
	}
	return nil
}

func (e *rejectExecutor) rejectedIDs() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	var ids []string
	for _, record := range e.rejected {
		ids = append(ids, record.ID)
	}
	return ids
}

func (e *rejectExecutor) executedIDs() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.executed)
}

func newRejectFixture(t *testing.T, cfg approval.Config) (*languageFixture, *rejectExecutor) {
	t.Helper()
	f := newLanguageFixture(t, cfg)
	executor := &rejectExecutor{}
	if err := f.service.RegisterExecutor(executor); err != nil {
		t.Fatal(err)
	}
	return f, executor
}

func rejectProposal(summary string) approval.Proposal {
	proposal := languageProposal(summary)
	proposal.Tool = rejectTool
	return proposal
}

func TestRejectHookFiresOnExplicitRejectOnly(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

	f, executor := newRejectFixture(t, approval.Config{})
	executor.fail = true
	replaced, err := f.service.Propose(ctx, "bob", rejectProposal("First"))
	if err != nil {
		t.Fatal(err)
	}
	if err := f.service.AfterDelivery(ctx, "bob", 202); err != nil {
		t.Fatal(err)
	}
	rejected, err := f.service.Propose(ctx, "bob", rejectProposal("Second"))
	if err != nil {
		t.Fatal(err)
	}
	if ids := executor.rejectedIDs(); len(ids) != 0 {
		t.Fatalf("hook fired for a replaced proposal: %v", ids)
	}
	if stored, _, err := f.store.LoadApproval(ctx, replaced.ID); err != nil || stored.Reason != approval.ReasonReplaced {
		t.Fatalf("first proposal = %+v %v, want replaced", stored, err)
	}
	if err := f.service.AfterDelivery(ctx, "bob", 202); err != nil {
		t.Fatal(err)
	}
	pressed, err := f.service.Press(ctx, "bob", approval.ActionReject, rejected.ID)
	if err != nil || !pressed.Owned {
		t.Fatalf("press = %+v %v", pressed, err)
	}
	if ids := executor.rejectedIDs(); len(ids) != 1 || ids[0] != rejected.ID {
		t.Fatalf("hook records = %v, want only %s", ids, rejected.ID)
	}
	if stored, _, err := f.store.LoadApproval(ctx, rejected.ID); err != nil || stored.Status != approval.StatusRejected {
		t.Fatalf("stored = %+v %v, want rejected despite the failing hook", stored, err)
	}

	now := time.Now()
	expiring, expiringExecutor := newRejectFixture(t, approval.Config{Now: func() time.Time { return now }})
	record, err := expiring.service.Propose(ctx, "bob", rejectProposal("Expiring"))
	if err != nil {
		t.Fatal(err)
	}
	if err := expiring.service.AfterDelivery(ctx, "bob", 202); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Hour)
	if _, err := expiring.service.Press(ctx, "bob", approval.ActionReject, record.ID); err != nil {
		t.Fatal(err)
	}
	if stored, _, err := expiring.store.LoadApproval(ctx, record.ID); err != nil || stored.Status != approval.StatusExpired {
		t.Fatalf("stored = %+v %v, want expired", stored, err)
	}
	if ids := expiringExecutor.rejectedIDs(); len(ids) != 0 {
		t.Fatalf("hook fired for an expired proposal: %v", ids)
	}
}

func TestRejectedProposalNeverRuns(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f, executor := newRejectFixture(t, approval.Config{})
	propose := func(summaries ...string) []approval.Record {
		t.Helper()
		var proposals []approval.Proposal
		for _, summary := range summaries {
			proposals = append(proposals, rejectProposal(summary))
		}
		records, err := f.service.ProposeAll(ctx, "bob", proposals)
		if err != nil {
			t.Fatal(err)
		}
		if err := f.service.AfterDelivery(ctx, "bob", 202); err != nil {
			t.Fatal(err)
		}
		return records
	}

	records := propose("First", "Second")
	pressed, err := f.service.Press(ctx, "bob", approval.ActionReject, records[0].ID)
	if err != nil || !pressed.Owned || pressed.Ran {
		t.Fatalf("reject = %+v %v", pressed, err)
	}
	if ids := executor.executedIDs(); len(ids) != 0 {
		t.Fatalf("rejecting ran %v", ids)
	}

	for _, record := range records {
		pressed, err := f.service.Press(ctx, "bob", approval.ActionConfirm, record.ID)
		if err != nil || !pressed.Owned || pressed.Ran {
			t.Fatalf("confirm after the rejection = %+v %v", pressed, err)
		}
	}
	pressed, err = f.service.PressKept(ctx, "bob", records[0].BundleID, []bool{true, true})
	if err != nil || !pressed.Owned || pressed.Ran {
		t.Fatalf("chosen confirm after the rejection = %+v %v", pressed, err)
	}
	if ids := executor.executedIDs(); len(ids) != 0 {
		t.Fatalf("a confirm after the rejection ran %v", ids)
	}
	for _, record := range records {
		if stored, _, err := f.store.LoadApproval(ctx, record.ID); err != nil || stored.Status != approval.StatusRejected {
			t.Fatalf("stored = %+v %v, want it still rejected", stored, err)
		}
	}

	confirmed := propose("Third")
	if _, err := f.service.Press(ctx, "bob", approval.ActionConfirm, confirmed[0].ID); err != nil {
		t.Fatal(err)
	}
	if ids := executor.executedIDs(); !slices.Equal(ids, []string{confirmed[0].ID}) {
		t.Fatalf("ran %v, want only the confirmed %s", ids, confirmed[0].ID)
	}
}
