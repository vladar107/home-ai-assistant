package mcp

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/vladar107/home-ai-assistant/internal/clip"
	"github.com/vladar107/home-ai-assistant/internal/config"
	"github.com/vladar107/home-ai-assistant/internal/connectors/mcp/oauth"
	"github.com/vladar107/home-ai-assistant/internal/integration"
)

const (
	// authorizationLifetime bounds how long a consent link waits for its paste.
	authorizationLifetime = 10 * time.Minute
	// revocationTimeout bounds the revocations of one Connect or Disconnect, which run on after the
	// caller gives up.
	revocationTimeout = 30 * time.Second
)

// ErrNotOAuth is a server that does not sign in with OAuth.
var ErrNotOAuth = errors.New("the MCP server does not sign in with OAuth")

// pendingAuthorization is a principal's one authorization in progress. It holds no token.
type pendingAuthorization struct {
	server  string
	pending *oauth.Pending
	expires time.Time
}

// checkOAuthEntry refuses an oauth entry the service was not given what it needs for.
func (s *Service) checkOAuthEntry(server config.MCPServer) error {
	if server.Auth != config.MCPAuthOAuth {
		return nil
	}
	switch {
	case server.OAuth == nil:
		return fmt.Errorf("MCP server %q has no OAuth settings", server.Name)
	case s.grants == nil:
		return fmt.Errorf("MCP grants are required by oauth server %q", server.Name)
	case s.redirectURL == "":
		return fmt.Errorf("MCP OAuth redirect URL is required by oauth server %q", server.Name)
	case server.OAuth.Client == config.MCPOAuthClientDynamic && s.registrar == nil:
		return fmt.Errorf("MCP OAuth client registrations are required by oauth server %q", server.Name)
	case server.OAuth.Client == config.MCPOAuthClientMetadataDocument && s.clientID == "":
		return fmt.Errorf("MCP OAuth client ID is required by oauth server %q", server.Name)
	}
	return nil
}

// grantStanding reads where the principal's grant for an oauth server stands. The grant row is
// authoritative: a credential record without one is ignored, and a row without a credential record,
// or a connection record without a row, asks for a reconnect. It never reads a token.
func (s *Service) grantStanding(ctx context.Context, principalID string, server config.MCPServer) (integration.MCPGrant, standing, error) {
	st := standing{key: KeyNotNeeded, grant: GrantNotConnected}
	name := IntegrationName(server.Name)
	grant, found, err := s.grants.LoadMCPGrant(ctx, principalID, server.Name)
	if err != nil {
		return integration.MCPGrant{}, st, err
	}
	if !found {
		_, bound, err := s.repository.LoadIntegrationConnection(ctx, principalID, name)
		if err != nil {
			return integration.MCPGrant{}, st, err
		}
		if bound {
			st.grant = GrantReconnect
		}
		return integration.MCPGrant{}, st, nil
	}
	st.scopes = grant.Scopes
	switch {
	case !oauth.GrantMatchesEntry(grant, server.URL, *server.OAuth):
		st.grant = GrantStale
		return grant, st, nil
	case grant.State == integration.MCPGrantActive:
		st.grant = GrantConnected
	case grant.State == integration.MCPGrantNeedsMoreAccess:
		st.grant = GrantNeedsMoreAccess
	case grant.State == integration.MCPGrantRefused:
		st.grant = GrantRefused
		return grant, st, nil
	default:
		st.grant = GrantReconnect
		return grant, st, nil
	}
	_, held, err := s.credentials.ReadGrant(principalID, name)
	if err != nil {
		s.warnUnreadable(ctx, principalID, server.Name)
	}
	if err != nil || !held {
		st.grant = GrantReconnect
	}
	return grant, st, nil
}

// grantCredentialFor is the credential of a usable grant: its token source behind the entry's
// guarded transport.
func (s *Service) grantCredentialFor(ctx context.Context, principalID string, server config.MCPServer) (credential, standing, error) {
	grant, st, err := s.grantStanding(ctx, principalID, server)
	if err != nil || !st.usable() {
		return credential{}, st, err
	}
	transport, err := s.grantTransport(server)
	if err != nil {
		return credential{}, st, err
	}
	source, err := oauth.NewTokenSource(oauth.TokenSourceConfig{
		PrincipalID: principalID,
		Server:      server.Name,
		Integration: IntegrationName(server.Name),
		ServerURL:   server.URL,
		Settings:    *server.OAuth,
		Grants:      s.grants,
		Credentials: s.credentials,
		Refreshers:  s.refreshers,
		Network:     s.network,
		Now:         s.now,
		Logger:      s.logger,
		OnRefresh: func(ctx context.Context, outcome string) {
			s.telemetry.RecordMCPOAuthRefresh(ctx, server.Name, outcome)
		},
		OnStepUp: func(ctx context.Context, outcome string) {
			s.telemetry.RecordMCPOAuthStepUp(ctx, server.Name, outcome)
		},
	})
	if err != nil {
		return credential{}, st, err
	}
	return oauthCredential(grant, source, transport), st, nil
}

// grantTransport is the entry's guarded transport, built once.
func (s *Service) grantTransport(server config.MCPServer) (http.RoundTripper, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if transport := s.transports[server.Name]; transport != nil {
		return transport, nil
	}
	transport, err := GuardTransport(server, s.network)
	if err != nil {
		return nil, err
	}
	s.transports[server.Name] = transport
	return transport, nil
}

// BeginAuthorization starts the principal's Connect of an oauth server and returns the consent
// link. Discovery runs afresh, and anything hostile it finds is refused before a link is built.
// The authorization waits ten minutes for its paste and replaces any other the principal had
// pending. A failure is ErrUnknownServer, ErrNotAllowed, ErrNotOAuth, or an error of package oauth
// whose class says why, such as a sign-in that changed or a scope beyond the household's maximum.
func (s *Service) BeginAuthorization(ctx context.Context, principalID, server string) (string, error) {
	p, err := s.allowed(principalID, server)
	if err != nil {
		return "", err
	}
	if p.server.Auth != config.MCPAuthOAuth || p.server.OAuth == nil {
		return "", ErrNotOAuth
	}
	pending, step, err := s.authorize(ctx, principalID, p.server)
	if err != nil {
		class := oauth.ClassOf(err)
		attributes := []any{"principal_id", principalID, "server", server, "step", step, "class", class}
		var excess *oauth.ScopeError
		if errors.As(err, &excess) {
			attributes = append(attributes, "excess", excess.Excess)
		}
		s.logger.WarnContext(ctx, "mcp.oauth.connect.refused", attributes...)
		s.telemetry.RecordMCPOAuthConnect(ctx, server, class)
		return "", err
	}
	s.mu.Lock()
	s.authorizations[principalID] = pendingAuthorization{server: server, pending: pending, expires: s.now().Add(authorizationLifetime)}
	s.mu.Unlock()
	s.logger.InfoContext(ctx, "mcp.oauth.connect.started", "principal_id", principalID, "server", server, "scopes", pending.Scopes)
	s.telemetry.RecordMCPOAuthConnect(ctx, server, "link_sent")
	return pending.URL, nil
}

// OAuthRedirectURL is the loopback address a consent ends on, which the user pastes back, or ""
// when no entry signs in with OAuth.
func (s *Service) OAuthRedirectURL() string {
	for _, p := range s.providers {
		if p.server.Auth == config.MCPAuthOAuth {
			return s.redirectURL
		}
	}
	return ""
}

// authorize discovers the server's sign-in, picks the entry's client and the scopes, and builds the
// pending authorization; step names what failed.
func (s *Service) authorize(ctx context.Context, principalID string, server config.MCPServer) (*oauth.Pending, string, error) {
	settings := *server.OAuth
	guard, err := oauth.NewGuard(server.URL, settings, s.network)
	if err != nil {
		return nil, "guard", err
	}
	defer guard.CloseIdleConnections()
	found, err := oauth.Discover(ctx, guard, server.URL, settings, oauth.Handshake{Revision: LatestRevision, ClientName: clientName, ClientVersion: clientVersion})
	if err != nil {
		return nil, "discover", err
	}
	client, step, err := s.oauthClient(ctx, guard, settings, found)
	if err != nil {
		return nil, step, err
	}
	scopes, err := s.requestScopes(ctx, principalID, server, found)
	if err != nil {
		return nil, "scopes", err
	}
	pending, err := oauth.Begin(oauth.AuthorizationRequest{
		Discovery:   found,
		Client:      client,
		RedirectURL: s.redirectURL,
		Scopes:      scopes,
		Maximum:     settings.Scopes,
		Random:      s.random,
	})
	if err != nil {
		return nil, "begin", err
	}
	return pending, "", nil
}

// oauthClient is the client the entry names: its pre-registered client, the household's dynamic
// registration, or the published client metadata document after its self-check.
func (s *Service) oauthClient(ctx context.Context, guard *oauth.Guard, settings config.MCPOAuth, found oauth.Discovery) (oauth.ClientAuth, string, error) {
	switch settings.Client {
	case config.MCPOAuthClientRegistered:
		client, err := oauth.RegisteredClient(settings, found.TokenEndpointAuthMethods)
		return client, "client", err
	case config.MCPOAuthClientDynamic:
		client, err := s.registrar.Client(ctx, guard, found, s.redirectURL)
		return client, "register", err
	default:
		if err := s.checkClientMetadata(ctx); err != nil {
			return oauth.ClientAuth{}, "client_metadata", err
		}
		return oauth.PublicClient(s.clientID), "client", nil
	}
}

// checkClientMetadata runs the self-check of the published client metadata document until it
// passes once in this process.
func (s *Service) checkClientMetadata(ctx context.Context) error {
	s.metadataCheck.Lock()
	defer s.metadataCheck.Unlock()
	if s.metadataChecked {
		return nil
	}
	if err := oauth.CheckClientMetadata(ctx, s.network, s.clientID, s.redirectURL); err != nil {
		if errors.Is(err, oauth.ErrCIMDMismatch) {
			s.logger.ErrorContext(ctx, "mcp.oauth.client_metadata.mismatch", "step", "client_metadata", "class", oauth.ClassOf(err))
		}
		return err
	}
	s.metadataChecked = true
	return nil
}

// requestScopes are the scopes a Connect asks for: RequestScopes's, and on a reconnect of a grant
// for the same resource and issuer, also the scopes it holds and those it was asked for since,
// within the maximum. A challenge beyond the maximum is refused either way.
func (s *Service) requestScopes(ctx context.Context, principalID string, server config.MCPServer, found oauth.Discovery) ([]string, error) {
	maximum := server.OAuth.Scopes
	grant, reconnecting, err := s.grants.LoadMCPGrant(ctx, principalID, server.Name)
	if err != nil {
		err = oauth.ContextError(ctx)
		if !errors.Is(err, oauth.ErrCancelled) {
			s.logger.ErrorContext(ctx, "mcp.oauth.grant.unreadable", "principal_id", principalID, "server", server.Name, "step", "scopes")
		}
		return nil, err
	}
	fresh, err := oauth.RequestScopes(found, maximum)
	if err != nil {
		return nil, err
	}
	if !reconnecting || grant.Resource != found.Resource || grant.Issuer != found.Issuer {
		return fresh, nil
	}
	var capped []string
	for _, scope := range oauth.ReconnectScopes(grant) {
		if scope == oauth.OfflineAccess || slices.Contains(maximum, scope) {
			capped = oauth.UnionScopes(capped, []string{scope})
		}
	}
	return oauth.UnionScopes(capped, fresh), nil
}

// PasteOutcome is what became of an address a principal pasted.
type PasteOutcome string

const (
	// PasteMalformed means the text is not the redirect address alone, or the address carries no
	// state, as a truncated copy does; nothing changed.
	PasteMalformed PasteOutcome = "malformed"
	// PasteNone means the principal has no authorization pending, also when this paste already
	// completed it; nothing was sent anywhere.
	PasteNone PasteOutcome = "none"
	// PasteExpired means the pending authorization had expired; it is ended and nothing was sent.
	PasteExpired PasteOutcome = "expired"
	// PasteUnmatched means the address belongs to no authorization of the principal's; the pending
	// one stays usable.
	PasteUnmatched PasteOutcome = "unmatched"
	// PasteDenied means the user declined consent; the authorization is ended.
	PasteDenied PasteOutcome = "denied"
	// PasteFailed means the authorization ended without a grant; Class says why. invalid_client
	// means the household's registration was dropped, and connecting again registers anew.
	PasteFailed PasteOutcome = "failed"
	// PasteConnected means the grant is stored; Status shows the server, which stays off when its
	// switch could not be turned on.
	PasteConnected PasteOutcome = "connected"
)

// PasteResult is the outcome of a paste, the server and title of the authorization it ended or
// kept, and once connected, the granted scopes and the server's status.
type PasteResult struct {
	Outcome PasteOutcome
	Server  string
	Title   string
	Scopes  []string
	Class   string
	Status  ServerStatus
}

// CompletePaste completes the principal's pending authorization with the address their browser
// ended on. Only the pasting principal's own authorization is looked at, and only a matching state
// takes it: any other outcome of the check uses it up, atomically, before its code is exchanged, so
// a repeated paste exchanges nothing. A successful exchange stores the grant, turns the server on
// and records its connection. An error comes only with PasteFailed, when the grant could not be
// stored.
func (s *Service) CompletePaste(ctx context.Context, principalID, text string) (PasteResult, error) {
	paste, err := oauth.ParsePaste(text, s.redirectURL)
	if err != nil {
		return PasteResult{Outcome: PasteMalformed, Class: oauth.ClassOf(err)}, nil
	}
	if !paste.HasState() {
		return PasteResult{Outcome: PasteMalformed, Class: oauth.ClassPasteRefused}, nil
	}
	s.mu.Lock()
	current, found := s.authorizations[principalID]
	if !found {
		s.mu.Unlock()
		return PasteResult{Outcome: PasteNone}, nil
	}
	p := s.byName[current.server]
	result := PasteResult{Server: current.server, Title: p.server.Title}
	if !s.now().Before(current.expires) {
		delete(s.authorizations, principalID)
		s.mu.Unlock()
		s.logger.InfoContext(ctx, "mcp.oauth.connect.expired", "principal_id", principalID, "server", current.server, "step", "paste")
		s.telemetry.RecordMCPOAuthConnect(ctx, current.server, "expired")
		result.Outcome = PasteExpired
		return result, nil
	}
	code, err := current.pending.Verify(paste)
	if !oauth.ConsumesPending(err) {
		s.mu.Unlock()
		s.logger.InfoContext(ctx, "mcp.oauth.connect.unmatched", "principal_id", principalID, "server", current.server, "step", "paste", "class", oauth.ClassOf(err))
		s.telemetry.RecordMCPOAuthConnect(ctx, current.server, oauth.ClassStateUnmatched)
		result.Outcome = PasteUnmatched
		return result, nil
	}
	delete(s.authorizations, principalID)
	s.mu.Unlock()
	switch {
	case errors.Is(err, oauth.ErrDenied):
		s.logger.InfoContext(ctx, "mcp.oauth.connect.denied", "principal_id", principalID, "server", current.server, "step", "paste", "class", oauth.ClassDenied)
		s.telemetry.RecordMCPOAuthConnect(ctx, current.server, "denied")
		result.Outcome = PasteDenied
		return result, nil
	case err != nil:
		return s.connectFailed(ctx, principalID, "paste", err, result), nil
	}

	settings := *p.server.OAuth
	guard, err := oauth.NewGuard(p.server.URL, settings, s.network)
	if err != nil {
		return s.connectFailed(ctx, principalID, "guard", err, result), nil
	}
	defer guard.CloseIdleConnections()
	tokens, err := oauth.Exchange(ctx, guard, current.pending, code)
	if err != nil {
		if settings.Client == config.MCPOAuthClientDynamic {
			err = s.registrar.ExchangeFailed(ctx, current.pending, err)
		}
		return s.connectFailed(ctx, principalID, "exchange", err, result), nil
	}
	if err := s.storeGrant(ctx, principalID, p, current.pending, guard, tokens); err != nil {
		failed := s.connectFailed(ctx, principalID, "store", oauth.ErrUnavailable, result)
		return failed, err
	}
	s.recordConnection(ctx, principalID, p)
	s.forget(principalID, p.server)
	if err := s.switches.SetEnabled(ctx, principalID, p.sw, true); err != nil {
		s.logger.WarnContext(ctx, "mcp.oauth.connect.switch_failed", "principal_id", principalID, "server", p.server.Name, "step", "switch")
	}
	s.logger.InfoContext(ctx, "mcp.oauth.connect.succeeded", "principal_id", principalID, "server", p.server.Name, "scopes", tokens.Scopes)
	s.telemetry.RecordMCPOAuthConnect(ctx, p.server.Name, "connected")
	result.Outcome, result.Scopes = PasteConnected, slices.Clone(tokens.Scopes)
	status, err := s.status(ctx, principalID, p)
	if err != nil {
		s.logger.WarnContext(ctx, "mcp.oauth.connect.status_failed", "principal_id", principalID, "server", p.server.Name, "step", "status")
	}
	result.Status = status
	return result, nil
}

// connectFailed logs and counts a Connect that ended without a grant.
func (s *Service) connectFailed(ctx context.Context, principalID, step string, err error, result PasteResult) PasteResult {
	class := oauth.ClassOf(err)
	attributes := []any{"principal_id", principalID, "server", result.Server, "step", step, "class", class}
	var excess *oauth.ScopeError
	if errors.As(err, &excess) {
		revocation := "revoked"
		if excess.Revocation != nil {
			revocation = oauth.ClassOf(excess.Revocation)
		}
		attributes = append(attributes, "excess", excess.Excess, "revocation", revocation)
	}
	s.logger.WarnContext(ctx, "mcp.oauth.connect.failed", attributes...)
	s.telemetry.RecordMCPOAuthConnect(ctx, result.Server, class)
	result.Outcome, result.Class = PasteFailed, class
	return result
}

// storeGrant writes the credential record and then the grant row under the grant's lock, so a
// refresh of the grant this one replaces stores nothing over it. When the row cannot be saved the
// record is removed and the new tokens are revoked as best effort. A replaced grant from another
// issuer or to another client is revoked afterwards on its own recorded terms, whether or not the
// new one was stored.
func (s *Service) storeGrant(ctx context.Context, principalID string, p *provider, pending *oauth.Pending, guard *oauth.Guard, tokens oauth.Tokens) error {
	revokeCtx, cancel := revocationContext(ctx)
	defer cancel()
	name := IntegrationName(p.server.Name)
	settings := *p.server.OAuth
	origins, err := oauth.PrivateOrigins(p.server.URL, settings)
	if err != nil {
		s.revokeTokens(revokeCtx, principalID, p.server.Name, guard, pending.Discovery.RevocationEndpoint, pending.Client, tokens)
		return err
	}
	record := integration.Grant{AccessToken: tokens.AccessToken, RefreshToken: tokens.RefreshToken}
	if tokens.ExpiresIn > 0 {
		record.AccessExpiry = s.now().Add(tokens.ExpiresIn)
	}
	grant := integration.MCPGrant{
		PrincipalID:        principalID,
		Server:             p.server.Name,
		Resource:           pending.Discovery.Resource,
		Issuer:             pending.Discovery.Issuer,
		ClientID:           pending.Client.ID(),
		ClientAuthMethod:   string(pending.Client.Method()),
		Scopes:             tokens.Scopes,
		TokenEndpoint:      pending.Discovery.TokenEndpoint,
		RevocationEndpoint: pending.Discovery.RevocationEndpoint,
		PrivateNetwork:     settings.PrivateNetwork,
		AllowedOrigins:     origins,
		CAFile:             settings.CAFile,
	}
	unlock, err := s.refreshers.Lock(ctx, principalID, p.server.Name)
	if err != nil {
		s.revokeTokens(revokeCtx, principalID, p.server.Name, guard, pending.Discovery.RevocationEndpoint, pending.Client, tokens)
		return err
	}
	replaced, hadReplaced, err := s.grants.LoadMCPGrant(ctx, principalID, p.server.Name)
	if err != nil {
		unlock()
		s.logger.ErrorContext(ctx, "mcp.oauth.grant.unreadable", "principal_id", principalID, "server", p.server.Name, "step", "store")
		s.revokeTokens(revokeCtx, principalID, p.server.Name, guard, pending.Discovery.RevocationEndpoint, pending.Client, tokens)
		return err
	}
	replacedHeld, heldReplaced, readErr := s.credentials.ReadGrant(principalID, name)
	if readErr != nil {
		s.warnUnreadable(ctx, principalID, p.server.Name)
	}
	// A grant from the same issuer to the same client is superseded, not revoked: some
	// authorization servers revoke the whole authorization of the client, the new grant with it.
	revokeReplaced := func() {
		if hadReplaced && heldReplaced && replaced.RevocationEndpoint != "" &&
			(replaced.Issuer != grant.Issuer || replaced.ClientID != grant.ClientID) {
			s.revokeGrant(revokeCtx, principalID, p.server.Name, replaced, replacedHeld)
		}
	}
	if err := s.credentials.WriteGrant(principalID, name, record); err != nil {
		unlock()
		s.logger.ErrorContext(ctx, "mcp.oauth.connect.write_failed", "principal_id", principalID, "server", p.server.Name, "step", "store")
		s.revokeTokens(revokeCtx, principalID, p.server.Name, guard, pending.Discovery.RevocationEndpoint, pending.Client, tokens)
		return err
	}
	if err := s.grants.SaveMCPGrant(ctx, grant); err != nil {
		_, _ = s.credentials.Remove(principalID, name)
		unlock()
		s.logger.ErrorContext(ctx, "mcp.oauth.connect.save_failed", "principal_id", principalID, "server", p.server.Name, "step", "store")
		s.revokeTokens(revokeCtx, principalID, p.server.Name, guard, pending.Discovery.RevocationEndpoint, pending.Client, tokens)
		revokeReplaced()
		return err
	}
	unlock()
	revokeReplaced()
	return nil
}

func revocationContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), revocationTimeout)
}

// recordConnection records the server's connection as a key's is, bound to the server's origin.
// The grant row, not this record, decides whether the grant is used, so a failure is only logged.
func (s *Service) recordConnection(ctx context.Context, principalID string, p *provider) {
	record := integration.Connection{
		PrincipalID:   principalID,
		Integration:   IntegrationName(p.server.Name),
		TokenKind:     integration.TokenKindPersonal,
		WorkspaceID:   p.server.Origin(),
		WorkspaceName: clip.Runes(p.server.Title, maximumTitleLen),
	}
	if err := s.repository.SaveIntegrationConnection(ctx, record); err != nil {
		s.logger.WarnContext(ctx, "mcp.oauth.connect.record_failed", "principal_id", principalID, "server", p.server.Name, "step", "record")
	}
}

// revokeTokens revokes freshly issued tokens that were not stored, as best effort.
func (s *Service) revokeTokens(ctx context.Context, principalID, server string, guard *oauth.Guard, endpoint string, client oauth.ClientAuth, tokens oauth.Tokens) {
	if endpoint == "" {
		return
	}
	if err := oauth.RevokeTokens(ctx, guard, endpoint, client, tokens); err != nil {
		s.logger.WarnContext(ctx, "mcp.oauth.revocation.failed", "principal_id", principalID, "server", server, "step", "revoke", "class", oauth.ClassOf(err))
	}
}

// Revocation is what Disconnect did about the grant at the authorization server.
type Revocation string

const (
	// RevocationNone means there was no grant, or no token, to revoke.
	RevocationNone    Revocation = "none"
	RevocationRevoked Revocation = "revoked"
	// RevocationUnsupported means the authorization server names no revocation endpoint: the token
	// is removed here and lapses at its expiry, and access may need removing in the service itself.
	RevocationUnsupported Revocation = "unsupported"
	// RevocationFailed means the revocation was refused or did not arrive; the grant is gone here.
	RevocationFailed Revocation = "failed"
)

// OAuthDisconnect is what Disconnect removed and how revocation went.
type OAuthDisconnect struct {
	Removed    bool
	Revocation Revocation
}

// DisconnectOAuth removes the principal's grant for an oauth server, or an orphan grant of a server
// the principal can no longer use as an oauth server. It forgets the session and the list, removes
// the credential record and the grant row under the grant's lock, and revokes the refresh token, or
// else the access token, at the recorded revocation endpoint on the recorded terms. Only then does
// it remove the connection record and turn the server off, so a failure of either leaves no removed
// grant unrevoked. When the server is another entry the principal uses, only the grant row and a
// grant record are removed: the entry's key, record and switch stay.
func (s *Service) DisconnectOAuth(ctx context.Context, principalID, server string) (OAuthDisconnect, error) {
	p, allowedErr := s.allowed(principalID, server)
	entry := allowedErr == nil && p.server.Auth == config.MCPAuthOAuth
	other := allowedErr == nil && !entry
	if !entry {
		found := false
		if s.grants != nil {
			var err error
			if _, found, err = s.grants.LoadMCPGrant(ctx, principalID, server); err != nil {
				return OAuthDisconnect{}, err
			}
		}
		switch {
		case found:
		case allowedErr != nil:
			return OAuthDisconnect{}, allowedErr
		default:
			return OAuthDisconnect{}, ErrNotOAuth
		}
	}
	target, sw := config.MCPServer{Name: server}, integration.Switch{Integration: IntegrationName(server), Name: server}
	if known, ok := s.byName[server]; ok {
		target, sw = known.server, known.sw
	}
	if !other {
		s.forget(principalID, target)
	}

	name := IntegrationName(server)
	removed, err := s.removeGrant(ctx, principalID, server, !other)
	revokeCtx, cancel := revocationContext(ctx)
	defer cancel()
	revocation := s.revokeRemoved(revokeCtx, principalID, server, removed)
	if err != nil {
		return OAuthDisconnect{}, err
	}

	unbound := false
	if !other {
		if unbound, err = s.repository.DeleteIntegrationConnection(ctx, principalID, name); err != nil {
			return OAuthDisconnect{}, err
		}
		if err := s.clearProject(ctx, principalID, server); err != nil {
			return OAuthDisconnect{}, err
		}
		// A turn that read the grant between the first forget and its removal may have opened a session.
		s.forget(principalID, target)
	}
	s.mu.Lock()
	if s.authorizations[principalID].server == server {
		delete(s.authorizations, principalID)
	}
	s.mu.Unlock()
	if !other {
		if err := s.switches.SetEnabled(ctx, principalID, sw, false); err != nil {
			return OAuthDisconnect{}, err
		}
	}

	result := OAuthDisconnect{Removed: removed.record || removed.row || unbound, Revocation: revocation}
	if result.Removed {
		s.logger.InfoContext(ctx, "mcp.oauth.disconnected", "principal_id", principalID, "server", server, "revocation", string(result.Revocation))
	}
	return result, nil
}

// removedGrant is what removeGrant took away: whether a credential record and a grant row were
// removed, and the grant and its tokens, for revoking them.
type removedGrant struct {
	record, row bool
	grant       integration.MCPGrant
	held        integration.Grant
	heldGrant   bool
}

// removeGrant removes the principal's grant row for the server and then its credential record
// under the grant's lock: any record when anyRecord, else only a grant record, so another entry's
// key stays. A record whose removal fails after its row's is never used, so the grant comes back
// with the error, for revoking.
func (s *Service) removeGrant(ctx context.Context, principalID, server string, anyRecord bool) (removedGrant, error) {
	name := IntegrationName(server)
	unlock, err := s.refreshers.Lock(ctx, principalID, server)
	if err != nil {
		return removedGrant{}, err
	}
	defer unlock()
	var removed removedGrant
	grant, hadGrant, err := s.grants.LoadMCPGrant(ctx, principalID, server)
	if err != nil {
		return removedGrant{}, err
	}
	held, heldGrant, readErr := s.credentials.ReadGrant(principalID, name)
	if readErr != nil {
		s.warnUnreadable(ctx, principalID, server)
	}
	if hadGrant {
		if removed.row, err = s.grants.DeleteMCPGrant(ctx, principalID, server); err != nil {
			return removedGrant{}, err
		}
		removed.grant, removed.held, removed.heldGrant = grant, held, heldGrant
	}
	if anyRecord || heldGrant {
		if removed.record, err = s.credentials.Remove(principalID, name); err != nil {
			return removed, err
		}
	}
	return removed, nil
}

// revokeRemoved revokes what removeGrant took away, as Disconnect reports it.
func (s *Service) revokeRemoved(ctx context.Context, principalID, server string, removed removedGrant) Revocation {
	switch {
	case !removed.row:
		return RevocationNone
	case removed.grant.RevocationEndpoint == "":
		return RevocationUnsupported
	case !removed.heldGrant:
		return RevocationNone
	}
	return s.revokeGrant(ctx, principalID, server, removed.grant, removed.held)
}

// dropLeftoverGrant revokes and removes a grant the principal holds for a server that is now a key
// entry, before the key path writes or removes the credential record the grant shares.
func (s *Service) dropLeftoverGrant(ctx context.Context, principalID, server string) error {
	if s.grants == nil {
		return nil
	}
	if _, found, err := s.grants.LoadMCPGrant(ctx, principalID, server); err != nil || !found {
		return err
	}
	removed, err := s.removeGrant(ctx, principalID, server, false)
	revokeCtx, cancel := revocationContext(ctx)
	defer cancel()
	revocation := s.revokeRemoved(revokeCtx, principalID, server, removed)
	if err != nil {
		return err
	}
	s.logger.InfoContext(ctx, "mcp.oauth.grant.dropped", "principal_id", principalID, "server", server, "revocation", string(revocation))
	return nil
}

// revokeGrant revokes a grant's refresh token, or else its access token, at its recorded revocation
// endpoint, through a guard with its recorded allowance and CA file and as the client it was issued
// to. The entry's secret goes only to the grant of its own registered client at its own issuer; a
// grant that would need any other secret is not revoked, and nothing is sent.
func (s *Service) revokeGrant(ctx context.Context, principalID, server string, grant integration.MCPGrant, held integration.Grant) Revocation {
	var settings config.MCPOAuth
	if p, known := s.byName[server]; known && p.server.Auth == config.MCPAuthOAuth && p.server.OAuth != nil {
		settings = *p.server.OAuth
	}
	token, hint := held.RefreshToken, oauth.HintRefreshToken
	if token == "" {
		token, hint = held.AccessToken, oauth.HintAccessToken
	}
	client, err := oauth.GrantClient(settings, grant)
	if err == nil {
		var guard *oauth.Guard
		if guard, err = oauth.GrantGuard(grant, s.network); err == nil {
			err = oauth.Revoke(ctx, guard, grant.RevocationEndpoint, client, token, hint)
			guard.CloseIdleConnections()
		}
	}
	if err != nil {
		s.logger.WarnContext(ctx, "mcp.oauth.revocation.failed", "principal_id", principalID, "server", server, "step", "revoke", "class", oauth.ClassOf(err))
		return RevocationFailed
	}
	return RevocationRevoked
}

// OrphanGrant is a principal's grant of a server they can no longer use as an oauth server, such
// as one the operator removed from the catalog. It is never used; the only action is
// DisconnectOAuth.
type OrphanGrant struct {
	Server      string
	Scopes      []string
	ConnectedAt time.Time
}

// OrphanGrants lists the principal's orphan grants by server name.
func (s *Service) OrphanGrants(ctx context.Context, principalID string) ([]OrphanGrant, error) {
	if s.grants == nil {
		return nil, nil
	}
	grants, err := s.grants.ListMCPGrants(ctx, principalID)
	if err != nil {
		return nil, err
	}
	var orphans []OrphanGrant
	for _, grant := range grants {
		if p, known := s.byName[grant.Server]; known && p.server.Auth == config.MCPAuthOAuth && p.server.Allows(principalID) {
			continue
		}
		orphans = append(orphans, OrphanGrant{Server: grant.Server, Scopes: grant.Scopes, ConnectedAt: grant.ConnectedAt})
	}
	return orphans, nil
}
