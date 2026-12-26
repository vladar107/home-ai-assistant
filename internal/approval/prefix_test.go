package approval_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/vladar107/home-ai-assistant/internal/approval"
)

type prefixExecutor struct {
	prefix string
	tools  []string
	ran    []string
}

func (e *prefixExecutor) ActionPrefix() string { return e.prefix }

func (e *prefixExecutor) ActionTools() []string { return e.tools }

func (e *prefixExecutor) ExecuteApproved(_ context.Context, record approval.Record) (approval.Outcome, error) {
	e.ran = append(e.ran, record.Tool)
	return approval.Outcome{Text: "Done.", UserText: "Done."}, nil
}

func TestAPrefixFindsTheExecutorOfAToolItDoesNotNameAndExactNamesWin(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	service, store := newChooseService(t, nil)
	board, exact := &prefixExecutor{prefix: "mcp_board_"}, &prefixExecutor{tools: []string{"mcp_board_exact"}}
	for _, executor := range []approval.Executor{board, exact} {
		if err := service.RegisterExecutor(executor); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := service.Propose(ctx, "alice", approval.Proposal{Tool: "mcp_boards_move", Arguments: []byte(`{}`), Summary: "Run"}); err == nil {
		t.Fatal("a tool outside the prefix was proposed")
	}
	var ids []string
	for _, tool := range []string{"mcp_board_move", "mcp_board_exact"} {
		record, err := service.Propose(ctx, "alice", approval.Proposal{Tool: tool, Arguments: []byte(`{}`), Summary: "Run " + tool})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, record.ID)
	}
	if err := service.AfterDelivery(ctx, "alice", 101); err != nil {
		t.Fatal(err)
	}
	for _, id := range ids {
		if _, err := service.Press(ctx, "alice", approval.ActionConfirm, id); err != nil {
			t.Fatal(err)
		}
		if record, found, err := store.LoadApproval(ctx, id); err != nil || !found || record.Status != approval.StatusExecuted {
			t.Fatalf("record = %+v %v %v", record, found, err)
		}
	}
	if !slices.Equal(board.ran, []string{"mcp_board_move"}) || !slices.Equal(exact.ran, []string{"mcp_board_exact"}) {
		t.Fatalf("the prefix ran %v, the exact name %v", board.ran, exact.ran)
	}
}

func TestOverlappingPrefixesFailRegistration(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		first, second string
		overlap       bool
	}{
		{"mcp_board_", "mcp_board_", true},
		{"mcp_board_", "mcp_", true},
		{"mcp_", "mcp_board_", true},
		{"mcp_board_", "mcp_boards_", false},
		{"", "", false},
		{"mcp_board_", "", false},
	} {
		service, _ := newChooseService(t, nil)
		if err := service.RegisterExecutor(&prefixExecutor{prefix: test.first}); err != nil {
			t.Fatal(err)
		}
		err := service.RegisterExecutor(&prefixExecutor{prefix: test.second})
		if (err != nil) != test.overlap || err != nil && !strings.Contains(err.Error(), "overlaps") {
			t.Errorf("prefixes %q and %q: %v", test.first, test.second, err)
		}
	}
}
