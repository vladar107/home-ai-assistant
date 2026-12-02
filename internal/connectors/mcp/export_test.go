package mcp

import (
	"context"
	"net/http"

	"github.com/vladar107/home-ai-assistant/internal/integration"
)

const (
	ResultBytes        = resultBytes
	MaximumSchemaBytes = maximumSchemaBytes
)

// WaitForRefreshes returns once no background refresh or session retirement is running, so a test
// can assert what a refresh it caused did.
func WaitForRefreshes(s *Service) {
	s.waitIdle()
}

var ErrRetired = errRetired

// OpenAfterReadingKey runs Execute's steps up to opening a session, with between run after the key
// was read and before the session opens, so a test can remove the key in that window.
func OpenAfterReadingKey(s *Service, principalID, server string, between func()) error {
	p := s.byName[server]
	key := sessionKey{server: server, principal: principalID}
	gen := s.generation(key)
	cred, _, err := s.credentialFor(context.Background(), principalID, p.server)
	if err != nil {
		return err
	}
	between()
	_, release, err := s.clientFor(key, p.server, cred, gen)
	if err == nil {
		release()
	}
	return err
}

// FailureText is what the model reads when a call to the server fails with err.
func FailureText(s *Service, server string, err error) string {
	return s.byName[server].failureText(err)
}

// GrantSession returns the session the principal's oauth grant is used in, opening it when there
// is none, as Execute does with the credential of a usable grant.
func GrantSession(s *Service, principalID, server string, grant integration.MCPGrant, authorize Authorizer, transport http.RoundTripper) (*Client, error) {
	p := s.byName[server]
	key := listKey(principalID, p.server)
	client, release, err := s.clientFor(key, p.server, oauthCredential(grant, authorize, transport), s.generation(key))
	if err != nil {
		return nil, err
	}
	release()
	return client, nil
}

// GrantTools returns the names of the tools a turn offers from the principal's list for the oauth
// grant, as Contribute does with the credential of a usable grant.
func GrantTools(s *Service, principalID, server string, grant integration.MCPGrant, authorize Authorizer, transport http.RoundTripper) []string {
	p := s.byName[server]
	key := listKey(principalID, p.server)
	var names []string
	for _, tool := range s.toolList(context.Background(), principalID, key, p.server, oauthCredential(grant, authorize, transport), s.generation(key)) {
		names = append(names, tool.definition.Name)
	}
	return names
}
