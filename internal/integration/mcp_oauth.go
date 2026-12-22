package integration

import (
	"context"
	"time"
)

type MCPGrantState string

const (
	MCPGrantActive          MCPGrantState = "active"
	MCPGrantNeedsMoreAccess MCPGrantState = "needs_more_access"
	MCPGrantRefused         MCPGrantState = "refused"
	MCPGrantReconnect       MCPGrantState = "reconnect"
)

// Tokens live only in the credential file. The endpoints and network terms are the ones recorded at
// Connect, so refresh and revocation need no discovery and a grant that no longer matches its entry
// is revoked on the terms it was made under.
type MCPGrant struct {
	PrincipalID string
	Server      string
	Resource    string
	Issuer      string
	ClientID    string
	// Refresh and revocation must authenticate the way the client did at Connect.
	ClientAuthMethod   string
	Scopes             []string
	TokenEndpoint      string
	RevocationEndpoint string
	PrivateNetwork     bool
	AllowedOrigins     []string
	CAFile             string
	State              MCPGrantState
	// StepUps counts within the window StepUpWindowStart opens. StepUpScopes is nil when no request
	// for more access is pending.
	StepUps           int
	StepUpWindowStart time.Time
	StepUpScopes      []string
	ConnectedAt       time.Time
	RefreshedAt       time.Time
}

type MCPGrants interface {
	// The earlier grant's step-up count and window are kept while the window is open, so a
	// reconnect does not reset the bound on requests for more access. State, step-up, and time
	// fields of the argument are ignored.
	SaveMCPGrant(context.Context, MCPGrant) error
	LoadMCPGrant(ctx context.Context, principalID, server string) (MCPGrant, bool, error)
	ListMCPGrants(ctx context.Context, principalID string) ([]MCPGrant, error)
	DeleteMCPGrant(ctx context.Context, principalID, server string) (bool, error)
	SetMCPGrantState(ctx context.Context, principalID, server string, state MCPGrantState) (bool, error)
	RecordMCPGrantRefresh(ctx context.Context, principalID, server string, scopes []string, at time.Time) (bool, error)
	SetMCPGrantStepUp(ctx context.Context, principalID, server string, state MCPGrantState, stepUps int, windowStart time.Time, stepUpScopes []string) (bool, error)
}

const MCPStepUpWindow = 24 * time.Hour

// The client is public, so there is no secret.
type MCPClient struct {
	Issuer       string
	RedirectURI  string
	ClientID     string
	RegisteredAt time.Time
}

type MCPClients interface {
	SaveMCPClient(context.Context, MCPClient) error
	LoadMCPClient(ctx context.Context, issuer, redirectURI string) (MCPClient, bool, error)
	// Deletes only while the registration still holds clientID, so a client the authorization
	// server refused does not take a newer registration with it.
	DeleteMCPClient(ctx context.Context, issuer, redirectURI, clientID string) (bool, error)
}
