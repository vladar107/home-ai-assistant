package oauth

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/vladar107/home-ai-assistant/internal/config"
	"github.com/vladar107/home-ai-assistant/internal/integration"
	"github.com/vladar107/home-ai-assistant/internal/netguard"
)

// TokenSourceConfig is what a principal's token source for one MCP server is built from.
type TokenSourceConfig struct {
	PrincipalID string
	Server      string
	// Integration is the credential record's name, the server's integration name.
	Integration string
	// ServerURL and Settings are the catalog entry as it stands: a grant whose resource or
	// issuer differs from them is stale and never used, and Settings gives the scope maximum,
	// the client secret file, and the private-network allowance and extra roots each refresh's
	// guard is built with.
	ServerURL   string
	Settings    config.MCPOAuth
	Grants      integration.MCPGrants
	Credentials *integration.Credentials
	// Refreshers is the process's one owner of refreshes, backoffs and grant locks.
	Refreshers *Refreshers
	// Network is the base of the guard each refresh builds for the entry; production passes the
	// zero value, as for NewGuard.
	Network netguard.Options
	// Now is the clock; nil means time.Now.
	Now    func() time.Time
	Logger *slog.Logger
	// OnRefresh and OnStepUp are told the outcome of each refresh and each insufficient_scope
	// challenge: "succeeded" or a failure class. nil tells nothing.
	OnRefresh func(ctx context.Context, outcome string)
	OnStepUp  func(ctx context.Context, outcome string)
}

// TokenSource hands out a principal's access token for one MCP server, refreshing it when it is
// about to expire. It reads the grant row and the credential record on every call, so a reconnect,
// a state change, or another source's refresh is seen at once.
type TokenSource struct {
	cfg   TokenSourceConfig
	state *grantState
}

const (
	refreshWindow  = time.Minute
	firstBackoff   = time.Minute
	maximumBackoff = 15 * time.Minute
	// settleTimeout bounds taking a grant's lock and storing its outcome, which run on after the
	// caller gives up.
	settleTimeout = 10 * time.Second
)

// Refreshers owns what every token source in the process shares for each grant: the refresh in
// flight, the backoff, and the grant's lock. Wiring builds one.
type Refreshers struct {
	mu     sync.Mutex
	grants map[grantKey]*grantState
	// running counts the refreshes in flight; idle is closed when the count falls back to zero.
	running int
	idle    chan struct{}
}

type grantKey struct {
	principal string
	server    string
}

// grantState is one grant's share of Refreshers.
type grantState struct {
	// lock is the grant's lock, a one-slot semaphore so a wait can give up with its context.
	lock chan struct{}

	mu     sync.Mutex
	flight *refreshFlight
	delay  time.Duration
	// retryAt holds back refreshes with backedOff, the refresh token that last failed to reach
	// the authorization server.
	retryAt   time.Time
	backedOff string
}

type refreshFlight struct {
	done chan struct{}
	// held is the credential record the refresh started from.
	held      integration.Grant
	token     string
	err       error
	backedOff bool
}

// errSuperseded is a refresh that found the grant replaced or removed while it ran. It never
// leaves the package: the caller looks at the grant again.
var errSuperseded = errors.New("the grant changed during the refresh")

func NewRefreshers() *Refreshers {
	return &Refreshers{grants: make(map[grantKey]*grantState)}
}

func (r *Refreshers) state(principalID, server string) *grantState {
	r.mu.Lock()
	defer r.mu.Unlock()
	key := grantKey{principalID, server}
	state, found := r.grants[key]
	if !found {
		state = &grantState{lock: make(chan struct{}, 1)}
		r.grants[key] = state
	}
	return state
}

// Wait waits until no refresh is in flight, so a rotation the server made is stored, or for ctx.
func (r *Refreshers) Wait(ctx context.Context) error {
	r.mu.Lock()
	idle := r.idle
	r.mu.Unlock()
	if idle == nil {
		return nil
	}
	select {
	case <-idle:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// launch runs refresh in the background, counted until it ends.
func (r *Refreshers) launch(refresh func()) {
	r.mu.Lock()
	if r.running == 0 {
		r.idle = make(chan struct{})
	}
	r.running++
	r.mu.Unlock()
	go func() {
		defer func() {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.running--
			if r.running == 0 {
				close(r.idle)
				r.idle = nil
			}
		}()
		refresh()
	}()
}

// Lock takes the lock of the principal's grant for the server. A refresh holds it while it stores
// a rotation; Connect holds it around writing a grant and Disconnect around removing one, so a
// refresh that ran meanwhile stores nothing over them. The returned function releases it.
func (r *Refreshers) Lock(ctx context.Context, principalID, server string) (func(), error) {
	return r.state(principalID, server).acquire(ctx)
}

func (g *grantState) acquire(ctx context.Context) (func(), error) {
	select {
	case g.lock <- struct{}{}:
		return func() { <-g.lock }, nil
	case <-ctx.Done():
		return nil, ContextError(ctx)
	}
}

// NewTokenSource builds the token source of the principal's grant for one MCP server. Building it
// reads nothing: every call reads the grant as it then stands.
func NewTokenSource(cfg TokenSourceConfig) (*TokenSource, error) {
	if cfg.PrincipalID == "" || cfg.Server == "" || cfg.Integration == "" || cfg.Grants == nil || cfg.Credentials == nil ||
		cfg.Refreshers == nil || cfg.Logger == nil {
		return nil, fmt.Errorf("MCP token source needs a principal, a server, its integration, the grant store, the credentials, the refreshers and a logger")
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	return &TokenSource{cfg: cfg, state: cfg.Refreshers.state(cfg.PrincipalID, cfg.Server)}, nil
}

// Token returns an access token to send to the server. One within a minute of its expiry is
// refreshed first. While refreshing backs off, a token that has not expired is still returned and
// an expired one fails as ErrUnavailable. A grant that cannot be used fails as ErrReconnect or
// ErrGrantRefused without reaching the authorization server.
func (s *TokenSource) Token(ctx context.Context) (string, error) {
	return s.token(ctx, "")
}

// ForceRefresh returns an access token other than rejected, the one the server answered 401 to,
// refreshing unless another call already replaced it.
func (s *TokenSource) ForceRefresh(ctx context.Context, rejected string) (string, error) {
	return s.token(ctx, rejected)
}

func (s *TokenSource) token(ctx context.Context, rejected string) (string, error) {
	for range 2 {
		token, err := s.attempt(ctx, rejected)
		if !errors.Is(err, errSuperseded) {
			return token, err
		}
	}
	return "", ErrUnavailable
}

func (s *TokenSource) attempt(ctx context.Context, rejected string) (string, error) {
	flight, token, err := s.join(ctx, rejected)
	if flight == nil {
		return token, err
	}
	select {
	case <-flight.done:
	case <-ctx.Done():
		return "", ContextError(ctx)
	}
	if flight.backedOff && usable(flight.held, rejected, s.cfg.Now()) {
		return flight.held.AccessToken, nil
	}
	return flight.token, flight.err
}

// grant loads the grant row and refuses a grant that cannot be used.
func (s *TokenSource) grant(ctx context.Context) (integration.MCPGrant, error) {
	grant, found, err := s.cfg.Grants.LoadMCPGrant(ctx, s.cfg.PrincipalID, s.cfg.Server)
	if err != nil {
		if ctx.Err() != nil {
			return integration.MCPGrant{}, ContextError(ctx)
		}
		s.log(ctx, slog.LevelError, "mcp.oauth.grant.unreadable", "load", ClassUnavailable)
		return integration.MCPGrant{}, ErrUnavailable
	}
	if !found {
		return integration.MCPGrant{}, ErrReconnect
	}
	switch grant.State {
	case integration.MCPGrantActive, integration.MCPGrantNeedsMoreAccess:
	case integration.MCPGrantRefused:
		return integration.MCPGrant{}, ErrGrantRefused
	default:
		return integration.MCPGrant{}, ErrReconnect
	}
	if !GrantMatchesEntry(grant, s.cfg.ServerURL, s.cfg.Settings) {
		return integration.MCPGrant{}, ErrReconnect
	}
	return grant, nil
}

// GrantMatchesEntry reports whether the grant was made for the catalog entry as it stands: for its
// resource and issuer and, for a registered entry, to its client. A grant that does not is stale
// and never used.
func GrantMatchesEntry(grant integration.MCPGrant, serverURL string, settings config.MCPOAuth) bool {
	resource, err := entryResource(serverURL, settings)
	if err != nil || grant.Resource != resource || grant.Issuer != settings.Issuer {
		return false
	}
	return settings.Client != config.MCPOAuthClientRegistered || grant.ClientID == settings.ClientID
}

// GrantClient is the client a grant's refresh and revocation authenticate as. The entry's secret
// is used only while the entry is the registered client the grant was issued to, at the grant's
// issuer. Otherwise a grant issued to a public client stays public, and any other is
// ErrInvalidEntry before anything is sent, so a secret never reaches another issuer.
func GrantClient(settings config.MCPOAuth, grant integration.MCPGrant) (ClientAuth, error) {
	method := AuthMethod(grant.ClientAuthMethod)
	if settings.Client == config.MCPOAuthClientRegistered && settings.ClientID == grant.ClientID && settings.Issuer == grant.Issuer {
		return recordedClient(settings, grant.ClientID, method)
	}
	if method != AuthNone {
		return ClientAuth{}, ErrInvalidEntry
	}
	return recordedClient(config.MCPOAuth{}, grant.ClientID, AuthNone)
}

// join refuses a grant that cannot be used, answers from the credential record when it can, or
// else joins the grant's refresh in flight, starting one when none runs and backoff allows.
func (s *TokenSource) join(ctx context.Context, rejected string) (*refreshFlight, string, error) {
	s.state.mu.Lock()
	// Loaded under the lock, so a refresh that ended meanwhile and lost the grant is seen.
	grant, err := s.grant(ctx)
	if err != nil {
		s.state.mu.Unlock()
		return nil, "", err
	}
	if s.state.flight != nil {
		defer s.state.mu.Unlock()
		return s.state.flight, "", nil
	}
	held, found, err := s.cfg.Credentials.ReadGrant(s.cfg.PrincipalID, s.cfg.Integration)
	if err != nil {
		s.state.mu.Unlock()
		s.log(ctx, slog.LevelError, "mcp.oauth.credentials.unreadable", "load", ClassUnavailable)
		return nil, "", ErrUnavailable
	}
	now := s.cfg.Now()
	switch {
	case !found:
		s.state.mu.Unlock()
		return nil, "", s.lost(ctx, "load", ErrReconnect, grant, held, false)
	case held.AccessToken != rejected && fresh(held, now):
		s.state.mu.Unlock()
		return nil, held.AccessToken, nil
	case held.RefreshToken == "":
		s.state.mu.Unlock()
		if usable(held, rejected, now) {
			return nil, held.AccessToken, nil
		}
		return nil, "", s.lost(ctx, "refresh", ErrReconnect, grant, held, true)
	case s.state.backedOff == held.RefreshToken && now.Before(s.state.retryAt):
		s.state.mu.Unlock()
		if usable(held, rejected, now) {
			return nil, held.AccessToken, nil
		}
		return nil, "", ErrUnavailable
	}
	defer s.state.mu.Unlock()
	flight := &refreshFlight{done: make(chan struct{}), held: held}
	s.state.flight = flight
	// The refresh outlives a caller that gives up: a rotation the server made must be stored.
	s.cfg.Refreshers.launch(func() { s.run(context.WithoutCancel(ctx), flight, grant) })
	return flight, "", nil
}

// run refreshes and settles the grant's backoff before letting the flight's callers go.
func (s *TokenSource) run(ctx context.Context, flight *refreshFlight, grant integration.MCPGrant) {
	token, retryAfter, backoff, err := s.refresh(ctx, grant, flight.held)
	if s.cfg.OnRefresh != nil {
		s.cfg.OnRefresh(ctx, refreshOutcome(err))
	}
	s.state.mu.Lock()
	defer s.state.mu.Unlock()
	switch {
	case err == nil:
		s.state.delay, s.state.retryAt, s.state.backedOff = 0, time.Time{}, ""
	case backoff:
		delay := firstBackoff
		if s.state.backedOff == flight.held.RefreshToken && s.state.delay > 0 {
			delay = min(2*s.state.delay, maximumBackoff)
		}
		wait := delay
		if retryAfter > 0 {
			wait = retryAfter
		}
		s.state.delay, s.state.backedOff = delay, flight.held.RefreshToken
		s.state.retryAt = s.cfg.Now().Add(wait)
		flight.backedOff = true
		s.cfg.Logger.WarnContext(ctx, "mcp.oauth.refresh.backoff", "principal_id", s.cfg.PrincipalID, "server", s.cfg.Server,
			"step", "refresh", "class", ClassOf(err), "retry_in", wait)
	}
	flight.token, flight.err = token, err
	s.state.flight = nil
	close(flight.done)
}

// refresh trades the held refresh token for new tokens at the grant's recorded token endpoint and
// stores them before returning the access token. backoff reports a failure that keeps the grant;
// any other failure but an invalid entry, an unreadable store or a superseded grant has asked for
// a reconnect.
func (s *TokenSource) refresh(ctx context.Context, grant integration.MCPGrant, held integration.Grant) (token string, retryAfter time.Duration, backoff bool, err error) {
	client, err := GrantClient(s.cfg.Settings, grant)
	if err != nil {
		s.log(ctx, slog.LevelError, "mcp.oauth.refresh.client_invalid", "refresh", ClassOf(err))
		return "", 0, false, err
	}
	// The grant matches the entry, so the entry's allowance and roots apply as they stand now.
	guard, err := NewGuard(s.cfg.ServerURL, s.cfg.Settings, s.cfg.Network)
	if err != nil {
		s.log(ctx, slog.LevelError, "mcp.oauth.refresh.guard_invalid", "refresh", ClassOf(err))
		return "", 0, false, err
	}
	defer guard.CloseIdleConnections()

	form := url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {held.RefreshToken},
		"resource":      {grant.Resource},
	}
	response, err := postAuthenticated(ctx, guard, grant.TokenEndpoint, client, form)
	if err != nil {
		return s.failed(ctx, err, 0, grant, held)
	}
	if response.StatusCode == http.StatusTooManyRequests {
		retryAfter = parseRetryAfter(response.Header.Get("Retry-After"), s.cfg.Now())
	}
	tokens, err := readTokenResponse(response, grant.Scopes)
	if err != nil {
		return s.failed(ctx, err, retryAfter, grant, held)
	}
	revocable := tokens
	if revocable.RefreshToken == "" {
		// Without rotation the held refresh token carries the over-broad grant on.
		revocable.RefreshToken = held.RefreshToken
	}
	if err := enforceMaximum(ctx, guard, client, grant.RevocationEndpoint, revocable, s.cfg.Settings.Scopes); err != nil {
		var refused *ScopeError
		if errors.As(err, &refused) {
			revocation := "revoked"
			switch {
			case grant.RevocationEndpoint == "":
				revocation = "no_endpoint"
			case refused.Revocation != nil:
				revocation = ClassOf(refused.Revocation)
			}
			s.cfg.Logger.WarnContext(ctx, "mcp.oauth.refresh.scope_exceeded", "principal_id", s.cfg.PrincipalID, "server", s.cfg.Server,
				"step", "refresh", "excess", refused.Excess, "revocation", revocation)
		}
		return "", 0, false, s.lost(ctx, "refresh", err, grant, held, true)
	}
	token, err = s.store(ctx, guard, client, grant, held, tokens)
	return token, 0, false, err
}

// store writes the rotation under the grant's lock, unless a Connect or a Disconnect changed the
// grant since the refresh started: then the rotated tokens are revoked and nothing is written.
func (s *TokenSource) store(ctx context.Context, guard *Guard, client ClientAuth, grant integration.MCPGrant, held integration.Grant, tokens Tokens) (string, error) {
	settleCtx, cancel := context.WithTimeout(ctx, settleTimeout)
	defer cancel()
	unlock, err := s.state.acquire(settleCtx)
	if err != nil {
		s.log(ctx, slog.LevelError, "mcp.oauth.refresh.lock_failed", "store", ClassOf(err))
		s.revokeRotated(ctx, guard, client, grant, tokens)
		return "", ErrUnavailable
	}
	defer unlock()
	current, err := s.current(settleCtx, grant, held, true)
	if err != nil || !current {
		if err != nil {
			s.log(ctx, slog.LevelError, "mcp.oauth.refresh.verify_failed", "store", ClassUnavailable)
		} else {
			s.log(ctx, slog.LevelInfo, "mcp.oauth.refresh.superseded", "store", ClassReconnect)
		}
		s.revokeRotated(ctx, guard, client, grant, tokens)
		if err != nil {
			return "", ErrUnavailable
		}
		return "", errSuperseded
	}

	now := s.cfg.Now()
	rotated := integration.Grant{RefreshToken: held.RefreshToken, AccessToken: tokens.AccessToken}
	if tokens.RefreshToken != "" {
		rotated.RefreshToken = tokens.RefreshToken
	}
	if tokens.ExpiresIn > 0 {
		rotated.AccessExpiry = now.Add(tokens.ExpiresIn)
	}
	if err := s.cfg.Credentials.WriteGrant(s.cfg.PrincipalID, s.cfg.Integration, rotated); err != nil {
		s.cfg.Logger.ErrorContext(ctx, "mcp.oauth.refresh.write_failed", "principal_id", s.cfg.PrincipalID, "server", s.cfg.Server,
			"step", "store", "error", writeFailure(err))
		return "", s.markReconnect(settleCtx, "store", ErrReconnect)
	}
	if _, err := s.cfg.Grants.RecordMCPGrantRefresh(settleCtx, s.cfg.PrincipalID, s.cfg.Server, tokens.Scopes, now); err != nil {
		s.log(ctx, slog.LevelWarn, "mcp.oauth.refresh.record_failed", "store", ClassUnavailable)
	}
	s.cfg.Logger.InfoContext(ctx, "mcp.oauth.refresh.succeeded", "principal_id", s.cfg.PrincipalID, "server", s.cfg.Server,
		"scopes", tokens.Scopes, "rotated", tokens.RefreshToken != "")
	return tokens.AccessToken, nil
}

// current reports whether the grant still stands as the refresh found it: the row with the same
// resource, issuer and client, and the credential file holding held, or absent when heldFound is
// false. The caller holds the grant's lock.
func (s *TokenSource) current(ctx context.Context, grant integration.MCPGrant, held integration.Grant, heldFound bool) (bool, error) {
	row, found, err := s.cfg.Grants.LoadMCPGrant(ctx, s.cfg.PrincipalID, s.cfg.Server)
	if err != nil {
		return false, err
	}
	if !found || row.Resource != grant.Resource || row.Issuer != grant.Issuer || row.ClientID != grant.ClientID {
		return false, nil
	}
	record, found, err := s.cfg.Credentials.ReadGrant(s.cfg.PrincipalID, s.cfg.Integration)
	if err != nil {
		return false, err
	}
	if !heldFound {
		return !found, nil
	}
	return found && record.RefreshToken == held.RefreshToken && record.AccessToken == held.AccessToken, nil
}

// revokeRotated revokes the tokens a refresh got for a grant that has since changed, as best
// effort: the rotated refresh token, if one came, and the access token.
func (s *TokenSource) revokeRotated(ctx context.Context, guard *Guard, client ClientAuth, grant integration.MCPGrant, tokens Tokens) {
	if grant.RevocationEndpoint == "" {
		return
	}
	if err := RevokeTokens(ctx, guard, grant.RevocationEndpoint, client, tokens); err != nil {
		s.log(ctx, slog.LevelWarn, "mcp.oauth.refresh.revocation_failed", "revoke", ClassOf(err))
	}
}

// failed sorts a refresh that got no usable answer: unavailability backs off and keeps the grant,
// anything else loses it.
func (s *TokenSource) failed(ctx context.Context, err error, retryAfter time.Duration, grant integration.MCPGrant, held integration.Grant) (string, time.Duration, bool, error) {
	if errors.Is(err, ErrUnavailable) {
		return "", retryAfter, true, err
	}
	return "", 0, false, s.lost(ctx, "refresh", err, grant, held, true)
}

// lost marks the grant as needing a reconnect, which every later call sees without reaching the
// authorization server, and returns ErrReconnect beside its cause. It runs on after the caller
// gives up, and changes nothing when a Connect or a Disconnect replaced what the caller found.
func (s *TokenSource) lost(ctx context.Context, step string, cause error, grant integration.MCPGrant, held integration.Grant, heldFound bool) error {
	settleCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), settleTimeout)
	defer cancel()
	unlock, err := s.state.acquire(settleCtx)
	if err != nil {
		s.log(settleCtx, slog.LevelError, "mcp.oauth.grant.state_failed", step, ClassOf(cause))
		return ErrUnavailable
	}
	defer unlock()
	current, err := s.current(settleCtx, grant, held, heldFound)
	if err != nil {
		s.log(settleCtx, slog.LevelError, "mcp.oauth.grant.state_failed", step, ClassOf(cause))
		return ErrUnavailable
	}
	if !current {
		return errSuperseded
	}
	return s.markReconnect(settleCtx, step, cause)
}

// markReconnect sets the grant's state to reconnect. The caller holds the grant's lock.
func (s *TokenSource) markReconnect(ctx context.Context, step string, cause error) error {
	if _, err := s.cfg.Grants.SetMCPGrantState(ctx, s.cfg.PrincipalID, s.cfg.Server, integration.MCPGrantReconnect); err != nil {
		s.log(ctx, slog.LevelError, "mcp.oauth.grant.state_failed", step, ClassOf(cause))
	}
	s.log(ctx, slog.LevelWarn, "mcp.oauth.grant.reconnect", step, ClassOf(cause))
	if cause == ErrReconnect {
		return ErrReconnect
	}
	return fmt.Errorf("%w: %w", ErrReconnect, cause)
}

func (s *TokenSource) log(ctx context.Context, level slog.Level, message, step, class string) {
	s.cfg.Logger.Log(ctx, level, message, "principal_id", s.cfg.PrincipalID, "server", s.cfg.Server, "step", step, "class", class)
}

// refreshOutcome names how a refresh ended: "succeeded", "superseded", or the class of the failure,
// the cause's for a refresh that lost the grant.
func refreshOutcome(err error) string {
	switch {
	case err == nil:
		return "succeeded"
	case errors.Is(err, errSuperseded):
		return "superseded"
	}
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		if causes := joined.Unwrap(); len(causes) > 0 {
			return ClassOf(causes[len(causes)-1])
		}
	}
	return ClassOf(err)
}

// ContextError is the class of a caller that gave up: ErrCancelled when cancelled, else
// ErrUnavailable.
func ContextError(ctx context.Context) error {
	if errors.Is(ctx.Err(), context.Canceled) {
		return ErrCancelled
	}
	return ErrUnavailable
}

// fresh is an access token that needs no refresh yet. One without an expiry is refreshed only
// after the server rejects it.
func fresh(held integration.Grant, now time.Time) bool {
	return held.AccessExpiry.IsZero() || now.Before(held.AccessExpiry.Add(-refreshWindow))
}

// usable is an access token that has not expired and was not rejected.
func usable(held integration.Grant, rejected string, now time.Time) bool {
	return held.AccessToken != rejected && (held.AccessExpiry.IsZero() || now.Before(held.AccessExpiry))
}

// writeFailure is a failed credential write reduced to what the operator needs: the OS error,
// whose text names the file but never its contents.
func writeFailure(err error) string {
	var pathError *os.PathError
	if errors.As(err, &pathError) {
		return pathError.Err.Error()
	}
	var linkError *os.LinkError
	if errors.As(err, &linkError) {
		return linkError.Err.Error()
	}
	return "unknown"
}

// parseRetryAfter reads Retry-After as seconds or an HTTP date, capped at the longest backoff;
// zero when it names no wait.
func parseRetryAfter(value string, now time.Time) time.Duration {
	value = strings.TrimSpace(value)
	if seconds, err := strconv.ParseInt(value, 10, 64); err == nil {
		if seconds <= 0 {
			return 0
		}
		return time.Duration(min(seconds, int64(maximumBackoff/time.Second))) * time.Second
	}
	if at, err := http.ParseTime(value); err == nil && at.After(now) {
		return min(at.Sub(now), maximumBackoff)
	}
	return 0
}
