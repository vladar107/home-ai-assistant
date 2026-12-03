package approval_test

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vladar107/home-ai-assistant/internal/approval"
	"github.com/vladar107/home-ai-assistant/internal/identity"
	"github.com/vladar107/home-ai-assistant/internal/testutil"
)

// removedExecutor stands for a feature an older version ran, such as the backlog's writes.
type removedExecutor struct{}

func (removedExecutor) ActionTools() []string { return []string{"backlog_add", "backlog_update"} }

func (removedExecutor) ExecuteApproved(context.Context, approval.Record) (approval.Outcome, error) {
	panic("a removed tool ran")
}

// A proposal still pending for a tool the upgrade removed fails cleanly on Confirm: the new version
// has no executor for it, so nothing runs and the card says nothing was written.
func TestConfirmOfAProposalForARemovedToolFailsCleanly(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := testutil.OpenStore(t, filepath.Join(t.TempDir(), "assistant.sqlite"))
	t.Cleanup(func() { _ = store.Close() })
	if err := store.BootstrapConfiguredPrincipals(ctx, []identity.ConfiguredPrincipal{{ID: "alice", DisplayName: "Alice", TelegramUserID: 101}}); err != nil {
		t.Fatal(err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	before, err := approval.NewService(approval.Config{}, store, quietDeliverer{}, logger)
	if err != nil {
		t.Fatal(err)
	}
	if err := before.RegisterExecutor(removedExecutor{}); err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, proposal := range []approval.Proposal{
		{Tool: "backlog_add", Arguments: []byte(`{"title":"Chart the weather","details":""}`), Summary: "Add to your backlog: Chart the weather"},
		{Tool: "backlog_update", Arguments: []byte(`{"id":"aaaaaaa1","status":"done"}`), Summary: "Change the backlog item aaaaaaa1"},
	} {
		record, err := before.Propose(ctx, "alice", proposal)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, record.ID)
	}
	if err := before.AfterDelivery(ctx, "alice", 101); err != nil {
		t.Fatal(err)
	}

	after, err := approval.NewService(approval.Config{}, store, quietDeliverer{}, logger)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range ids {
		pressed, err := after.Press(ctx, "alice", approval.ActionConfirm, id)
		if err != nil || !pressed.Owned || !strings.Contains(pressed.Shown.Text+pressed.Shown.Status, "Execution failed before anything was written.") {
			t.Fatalf("confirm %s = %+v %v", id, pressed, err)
		}
		record, found, err := store.LoadApproval(ctx, id)
		if err != nil || !found || record.Status != approval.StatusFailed || record.Reason != approval.ReasonNoExecutor {
			t.Fatalf("record %s after confirm = %+v %v %v", id, record, found, err)
		}
	}
}
