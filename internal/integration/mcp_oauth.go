package integration

import (
	"context"
	"time"
)

// MCPGrantState is where a principal's OAuth grant for an MCP server stands.
type MCPGrantState string

const (
	MCPGrantActive          MCPGrantState = "active"
	MCPGrantNeedsMoreAccess MCPGrantState = "needs_more_access"
	MCPGrantRefused         MCPGrantState = "refused"
	MCPGrantReconnect       MCPGrantState = "reconnect"
)

// MCPGrant is the non-secret record of one principal's OAuth grant for one MCP server. Its tokens
// live only in the principal's credential file. The endpoints, the private-network allowance, the
// allowed origins and the CA file are the ones recorded at Connect: refresh and revocation need no
// discovery, and a grant that no longer matches its entry is revoked on the terms it was made
// under.
type MCPGrant struct {
	PrincipalID string
	Server      string
	Resource    string
	Issuer      string
	ClientID    string
	// ClientAuthMethod is how the client authenticated at Connect: "none", "client_secret_basic"
	// or "client_secret_post". Refresh and revocation authenticate the same way.
	ClientAuthMethod string
	Scopes           []string
	// TokenEndpoint and RevocationEndpoint are the endpoints discovery found; RevocationEndpoint
	// is empty when the authorization server has none.
	TokenEndpoint      string
	RevocationEndpoint string
	PrivateNetwork     bool
	AllowedOrigins     []string
	// CAFile is the path of the entry's extra roots at Connect, empty for none.
	CAFile string
	State  MCPGrantState
	// StepUps counts the requests for more access since StepUpWindowStart, which opens a window of
	// MCPStepUpWindow. StepUpScopes are the scopes the next reconnect asks for after them, nil
	// when no request for more access is pending.
	StepUps           int
	StepUpWindowStart time.Time
	StepUpScopes      []string
	ConnectedAt       time.Time
	// RefreshedAt is zero until the grant's first refresh.
	RefreshedAt time.Time
}

type MCPGrants interface {
	// SaveMCPGrant records a fresh grant, replacing the principal's earlier grant for the server.
	// The grant starts active with no step-up scopes and no refresh, stamped connected now; those
	// fields of the argument are ignored. The earlier grant's step-up count and window are kept
	// while its window is open, so a reconnect does not reset the bound on requests for more
	// access, and start afresh once it has passed.
	SaveMCPGrant(context.Context, MCPGrant) error
	LoadMCPGrant(ctx context.Context, principalID, server string) (MCPGrant, bool, error)
	ListMCPGrants(ctx context.Context, principalID string) ([]MCPGrant, error)
	DeleteMCPGrant(ctx context.Context, principalID, server string) (bool, error)
	// SetMCPGrantState changes the grant's state and reports whether the grant exists.
	SetMCPGrantState(ctx context.Context, principalID, server string, state MCPGrantState) (bool, error)
	// RecordMCPGrantRefresh stores the scopes a refresh granted and when it ran, and reports
	// whether the grant exists.
	RecordMCPGrantRefresh(ctx context.Context, principalID, server string, scopes []string, at time.Time) (bool, error)
	// SetMCPGrantStepUp stores the grant's state with its step-up count, window and the scopes the
	// next reconnect asks for, and reports whether the grant exists.
	SetMCPGrantStepUp(ctx context.Context, principalID, server string, state MCPGrantState, stepUps int, windowStart time.Time, stepUpScopes []string) (bool, error)
}

// MCPStepUpWindow is how long a grant's requests for more access are counted together.
const MCPStepUpWindow = 24 * time.Hour

// MCPClient is the household's dynamic registration at an authorization server for one redirect.
// The client is public, so there is no secret.
type MCPClient struct {
	Issuer       string
	RedirectURI  string
	ClientID     string
	RegisteredAt time.Time
}

type MCPClients interface {
	// SaveMCPClient records the registration for its issuer and redirect, replacing an earlier
	// one, stamped registered now.
	SaveMCPClient(context.Context, MCPClient) error
	LoadMCPClient(ctx context.Context, issuer, redirectURI string) (MCPClient, bool, error)
	// DeleteMCPClient removes the registration only while it still holds clientID, so a client
	// the authorization server refused does not take a newer registration with it.
	DeleteMCPClient(ctx context.Context, issuer, redirectURI, clientID string) (bool, error)
}
