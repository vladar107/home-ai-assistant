package oauth

import (
	"context"
	"errors"
	"log/slog"
	"slices"

	"github.com/vladar107/home-ai-assistant/internal/integration"
)

// maximumStepUps bounds how often a server may ask a grant for more access within
// integration.MCPStepUpWindow, so it cannot send the user through consent in a loop.
const maximumStepUps = 2

// Current returns the access token the grant holds without refreshing it, when the grant is usable
// and the token has not expired; false otherwise. It is for a request not worth a refresh, such as
// ending a session.
func (s *TokenSource) Current(ctx context.Context) (string, bool) {
	if _, err := s.grant(ctx); err != nil {
		return "", false
	}
	held, found, err := s.cfg.Credentials.ReadGrant(s.cfg.PrincipalID, s.cfg.Integration)
	if err != nil || !found || held.AccessToken == "" || !usable(held, "", s.cfg.Now()) {
		return "", false
	}
	return held.AccessToken, true
}

// Rejected records that the MCP server answered 401 to token, an access token ForceRefresh had
// just returned: the grant asks for a reconnect, and the error is ErrReconnect. When the grant has
// moved on since, by another refresh or a reconnect, nothing changes and the call fails as
// ErrUnavailable.
func (s *TokenSource) Rejected(ctx context.Context, token string) error {
	settleCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), settleTimeout)
	defer cancel()
	unlock, err := s.state.acquire(settleCtx)
	if err != nil {
		s.log(settleCtx, slog.LevelError, "mcp.oauth.grant.state_failed", "call", ClassOf(err))
		return ErrUnavailable
	}
	defer unlock()
	if _, err := s.grant(settleCtx); err != nil {
		return err
	}
	if !s.holds(settleCtx, token) {
		return ErrUnavailable
	}
	return s.markReconnect(settleCtx, "call", ErrReconnect)
}

// StepUp records an insufficient_scope challenge naming scopes, which the server answered to
// token, for a call that then fails; no authorization runs.
//   - When the grant no longer holds token, nothing changes and the error is ErrUnavailable.
//   - A challenge naming only scopes the grant holds is ErrForbidden, since no reconnect cures it.
//   - A challenge beyond the entry's maximum is a *ScopeError, and the grant is left as it is.
//   - Otherwise the grant needs more access, ErrNeedsMoreAccess, and its row records the scopes
//     the next reconnect asks for (ReconnectScopes). The third request for more access within
//     integration.MCPStepUpWindow refuses the grant until the user reconnects, ErrGrantRefused.
//     A grant that already needs more access is not counted again.
func (s *TokenSource) StepUp(ctx context.Context, token string, scopes []string) (err error) {
	if s.cfg.OnStepUp != nil {
		defer func() { s.cfg.OnStepUp(ctx, ClassOf(err)) }()
	}
	settleCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), settleTimeout)
	defer cancel()
	unlock, err := s.state.acquire(settleCtx)
	if err != nil {
		s.log(settleCtx, slog.LevelError, "mcp.oauth.grant.state_failed", "step_up", ClassOf(err))
		return ErrUnavailable
	}
	defer unlock()
	grant, err := s.grant(settleCtx)
	if err != nil {
		return err
	}
	if !s.holds(settleCtx, token) {
		return ErrUnavailable
	}
	if !slices.ContainsFunc(scopes, func(scope string) bool { return !slices.Contains(grant.Scopes, scope) }) {
		s.cfg.Logger.WarnContext(settleCtx, "mcp.oauth.step_up.forbidden", "principal_id", s.cfg.PrincipalID, "server", s.cfg.Server,
			"step", "step_up", "class", ClassForbidden, "scopes", scopes)
		return ErrForbidden
	}
	requested, err := StepUpScopes(ReconnectScopes(grant), scopes, s.cfg.Settings.Scopes)
	if err != nil {
		var refused *ScopeError
		var excess []string
		if errors.As(err, &refused) {
			excess = refused.Excess
		}
		s.cfg.Logger.WarnContext(settleCtx, "mcp.oauth.step_up.scope_exceeded", "principal_id", s.cfg.PrincipalID, "server", s.cfg.Server,
			"step", "step_up", "class", ClassScopeExceeded, "excess", excess)
		return err
	}

	count, windowStart, state, result := grant.StepUps, grant.StepUpWindowStart, grant.State, error(ErrNeedsMoreAccess)
	if grant.State != integration.MCPGrantNeedsMoreAccess {
		now := s.cfg.Now()
		count++
		if windowStart.IsZero() || !now.Before(windowStart.Add(integration.MCPStepUpWindow)) {
			count, windowStart = 1, now
		}
		state = integration.MCPGrantNeedsMoreAccess
		if count > maximumStepUps {
			state, result = integration.MCPGrantRefused, ErrGrantRefused
		}
	}
	if _, err := s.cfg.Grants.SetMCPGrantStepUp(settleCtx, s.cfg.PrincipalID, s.cfg.Server, state, count, windowStart, requested); err != nil {
		s.log(settleCtx, slog.LevelError, "mcp.oauth.grant.state_failed", "step_up", ClassUnavailable)
		return ErrUnavailable
	}
	s.cfg.Logger.WarnContext(settleCtx, "mcp.oauth.step_up", "principal_id", s.cfg.PrincipalID, "server", s.cfg.Server,
		"step", "step_up", "class", ClassOf(result), "step_ups", count, "scopes", scopes)
	return result
}

// holds reports whether the credential record still holds token as its access token. A failed read
// is logged and reports false.
func (s *TokenSource) holds(ctx context.Context, token string) bool {
	held, found, err := s.cfg.Credentials.ReadGrant(s.cfg.PrincipalID, s.cfg.Integration)
	if err != nil {
		s.log(ctx, slog.LevelError, "mcp.oauth.credentials.unreadable", "call", ClassUnavailable)
		return false
	}
	return found && held.AccessToken == token
}

// ReconnectScopes are the scopes a reconnect of the grant asks for: the granted scopes and those
// of the requests for more access since it was connected, or the granted scopes alone when there
// were none.
func ReconnectScopes(grant integration.MCPGrant) []string {
	if grant.StepUpScopes != nil {
		return slices.Clone(grant.StepUpScopes)
	}
	return slices.Clone(grant.Scopes)
}
