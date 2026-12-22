package approvaltool

import (
	"context"
	"log/slog"

	"github.com/vladar107/home-ai-assistant/internal/approval"
	"github.com/vladar107/home-ai-assistant/internal/tools"
)

type Actor interface {
	Act(ctx context.Context, principalID string, proposal approval.Proposal) (string, error)
}

func Act(ctx context.Context, actor Actor, logger *slog.Logger, failedEvent, principalID string, proposal approval.Proposal) tools.Result {
	text, err := actor.Act(ctx, principalID, proposal)
	if err != nil {
		if approval.Refused(err) {
			return tools.Result{Text: err.Error(), IsError: true}
		}
		logger.WarnContext(ctx, failedEvent, "principal_id", principalID, "tool", proposal.Tool, "error", err)
		return tools.Result{Text: "the change could not be recorded", IsError: true}
	}
	return tools.Result{Text: text}
}
