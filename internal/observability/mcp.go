package observability

import (
	"context"
	"fmt"

	"go.opentelemetry.io/otel/metric"
)

type mcpInstruments struct {
	oauthConnects  metric.Int64Counter
	oauthRefreshes metric.Int64Counter
	oauthStepUps   metric.Int64Counter
}

func (t *Telemetry) createMCPInstruments(meter metric.Meter) error {
	var err error
	if t.mcp.oauthConnects, err = meter.Int64Counter("home_agent.mcp.oauth.connects",
		metric.WithDescription("Steps of connecting an MCP server by OAuth, by server and outcome (link_sent, connected, denied, expired, state_unmatched, or the failure class)."), metric.WithUnit("{connect}")); err != nil {
		return fmt.Errorf("create home_agent.mcp.oauth.connects counter: %w", err)
	}
	if t.mcp.oauthRefreshes, err = meter.Int64Counter("home_agent.mcp.oauth.refreshes",
		metric.WithDescription("Refreshes of MCP OAuth grants, by server and outcome (succeeded, superseded, or the failure class)."), metric.WithUnit("{refresh}")); err != nil {
		return fmt.Errorf("create home_agent.mcp.oauth.refreshes counter: %w", err)
	}
	if t.mcp.oauthStepUps, err = meter.Int64Counter("home_agent.mcp.oauth.step_ups",
		metric.WithDescription("Insufficient-scope challenges to MCP OAuth grants, by server and outcome (needs_more_access, refused, forbidden, scope_exceeded, or another class)."), metric.WithUnit("{challenge}")); err != nil {
		return fmt.Errorf("create home_agent.mcp.oauth.step_ups counter: %w", err)
	}
	return nil
}

func (t *Telemetry) RecordMCPOAuthConnect(ctx context.Context, server, outcome string) {
	t.mcp.oauthConnects.Add(ctx, 1, metric.WithAttributes(labelAttr("home_agent.server", server, "unknown"), labelAttr("home_agent.outcome", outcome, "unknown")))
}

func (t *Telemetry) RecordMCPOAuthRefresh(ctx context.Context, server, outcome string) {
	t.mcp.oauthRefreshes.Add(ctx, 1, metric.WithAttributes(labelAttr("home_agent.server", server, "unknown"), labelAttr("home_agent.outcome", outcome, "unknown")))
}

func (t *Telemetry) RecordMCPOAuthStepUp(ctx context.Context, server, outcome string) {
	t.mcp.oauthStepUps.Add(ctx, 1, metric.WithAttributes(labelAttr("home_agent.server", server, "unknown"), labelAttr("home_agent.outcome", outcome, "unknown")))
}
