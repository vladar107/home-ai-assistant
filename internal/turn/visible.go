package turn

import (
	"context"

	agentruntime "github.com/vladar107/home-ai-assistant/internal/runtime"
	"github.com/vladar107/home-ai-assistant/internal/tagchars"
)

// Forwarded messages, findings, and saved text reach the model without the tool broker. This wraps
// the placeholder runtime, because a hidden character inside an address would keep it from being
// recognized and replaced.
type visibleText struct {
	agentruntime.AgentRuntime
}

func (v visibleText) Run(ctx context.Context, request agentruntime.RunRequest, sink agentruntime.EventSink) (agentruntime.RunResult, error) {
	for _, text := range []*string{&request.Message, &request.Memory, &request.Jobs} {
		*text = tagchars.Strip(*text)
	}
	return v.AgentRuntime.Run(ctx, request, sink)
}
