// Package oauth is the MCP connector's OAuth client: discovery of a server's authorization server
// by the MCP authorization specification, validated against the operator's pinned issuer and
// resource, with every request through the outbound guard.
package oauth

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/vladar107/home-ai-assistant/internal/config"
)

const (
	protectedResourceWellKnown = "/.well-known/oauth-protected-resource"
	rfc8414WellKnown           = "/.well-known/oauth-authorization-server"
	oidcWellKnown              = "/.well-known/openid-configuration"

	methodS256 = "S256"
)

// Handshake is what the unauthenticated initialize says about the client, as the connector's own
// initialize says it: the protocol revision it asks for, and its name and version.
type Handshake struct {
	Revision      string
	ClientName    string
	ClientVersion string
}

// Discovery is what one Connect learned about a server's sign-in. A nil scope list means the
// source named none.
type Discovery struct {
	// Resource is the resource URI tokens are requested for; Issuer is the pinned issuer, which
	// the server's metadata named exactly.
	Resource string
	Issuer   string

	AuthorizationEndpoint string
	TokenEndpoint         string
	// RevocationEndpoint and RegistrationEndpoint are empty when the server names none.
	RevocationEndpoint   string
	RegistrationEndpoint string

	// ChallengeScopes are the scope of the server's 401 challenge, ResourceScopes the protected
	// resource metadata's scopes_supported, and ServerScopes the authorization server's.
	ChallengeScopes []string
	ResourceScopes  []string
	ServerScopes    []string

	IssParameterSupported           bool
	TokenEndpointAuthMethods        []string
	ClientMetadataDocumentSupported bool
}

type resourceDocument struct {
	Resource             string   `json:"resource"`
	AuthorizationServers []string `json:"authorization_servers"`
	ScopesSupported      []string `json:"scopes_supported"`
}

type serverDocument struct {
	Issuer                                     string   `json:"issuer"`
	AuthorizationEndpoint                      string   `json:"authorization_endpoint"`
	TokenEndpoint                              string   `json:"token_endpoint"`
	RevocationEndpoint                         string   `json:"revocation_endpoint"`
	RegistrationEndpoint                       string   `json:"registration_endpoint"`
	ScopesSupported                            []string `json:"scopes_supported"`
	CodeChallengeMethodsSupported              []string `json:"code_challenge_methods_supported"`
	TokenEndpointAuthMethodsSupported          []string `json:"token_endpoint_auth_methods_supported"`
	ClientIDMetadataDocumentSupported          bool     `json:"client_id_metadata_document_supported"`
	AuthorizationResponseIssParameterSupported bool     `json:"authorization_response_iss_parameter_supported"`
}

// canonicalResource is a server URL in the canonical form of RFC 8707 and the MCP specification:
// scheme and host in lower case, no fragment, the path and port kept as given.
func canonicalResource(serverURL string) (string, error) {
	parsed, err := url.Parse(serverURL)
	if err != nil || !parsed.IsAbs() || parsed.Host == "" {
		return "", ErrInvalidEntry
	}
	parsed.Scheme = strings.ToLower(parsed.Scheme)
	parsed.Host = strings.ToLower(parsed.Host)
	parsed.Fragment, parsed.RawFragment = "", ""
	return parsed.String(), nil
}

// entryResource is the resource an entry's tokens are bound to: its explicit resource, or else
// its URL in canonical form.
func entryResource(serverURL string, settings config.MCPOAuth) (string, error) {
	if settings.Resource != "" {
		return settings.Resource, nil
	}
	return canonicalResource(serverURL)
}

// Discover runs discovery for one catalog entry through its guard, afresh on every call. It sends
// an unauthenticated initialize and reads the 401's challenge, finds the protected resource
// metadata, checks that it names the entry's resource and pinned issuer, then fetches and checks
// the pinned issuer's metadata. A server without protected resource metadata is taken to use the
// pinned issuer.
func Discover(ctx context.Context, guard *Guard, serverURL string, settings config.MCPOAuth, handshake Handshake) (Discovery, error) {
	endpoint, err := parseHTTPS(serverURL)
	if err != nil {
		return Discovery{}, ErrInvalidEntry
	}
	issuer, err := parseHTTPS(settings.Issuer)
	if err != nil || issuer.RawQuery != "" || issuer.ForceQuery {
		return Discovery{}, ErrInvalidEntry
	}
	resource, err := entryResource(serverURL, settings)
	if err != nil {
		return Discovery{}, err
	}

	challenge, err := probe(ctx, guard, serverURL, handshake)
	if err != nil {
		return Discovery{}, err
	}
	document, err := protectedResource(ctx, guard, endpoint, challenge)
	if err != nil {
		return Discovery{}, err
	}
	found := Discovery{Resource: resource, Issuer: settings.Issuer, ChallengeScopes: challenge.Scopes}
	if document != nil {
		if document.Resource != resource {
			return Discovery{}, ErrResourceMismatch
		}
		if !slices.Contains(document.AuthorizationServers, settings.Issuer) {
			return Discovery{}, ErrIssuerMismatch
		}
		found.ResourceScopes = nonEmpty(document.ScopesSupported)
	}

	metadata, err := serverMetadata(ctx, guard, issuer)
	if err != nil {
		return Discovery{}, err
	}
	if err := checkServer(ctx, guard, metadata, settings); err != nil {
		return Discovery{}, err
	}
	found.AuthorizationEndpoint = metadata.AuthorizationEndpoint
	found.TokenEndpoint = metadata.TokenEndpoint
	found.RevocationEndpoint = metadata.RevocationEndpoint
	found.RegistrationEndpoint = metadata.RegistrationEndpoint
	found.ServerScopes = nonEmpty(metadata.ScopesSupported)
	found.IssParameterSupported = metadata.AuthorizationResponseIssParameterSupported
	found.TokenEndpointAuthMethods = metadata.TokenEndpointAuthMethodsSupported
	found.ClientMetadataDocumentSupported = metadata.ClientIDMetadataDocumentSupported
	return found, nil
}

// probe sends an unauthenticated initialize and returns the Bearer challenge of a 401, or the
// zero challenge when the server answered without one.
func probe(ctx context.Context, guard *Guard, serverURL string, handshake Handshake) (Bearer, error) {
	body, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "initialize",
		"params": map[string]any{
			"protocolVersion": handshake.Revision,
			"capabilities":    map[string]any{},
			"clientInfo":      map[string]string{"name": handshake.ClientName, "version": handshake.ClientVersion},
		},
	})
	if err != nil {
		return Bearer{}, ErrInvalidEntry
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, serverURL, bytes.NewReader(body))
	if err != nil {
		return Bearer{}, ErrInvalidEntry
	}
	request.Header.Set("Accept", "application/json, text/event-stream")
	request.Header.Set("Content-Type", "application/json")
	response, err := guard.client.Do(request)
	if err != nil {
		return Bearer{}, requestError(err)
	}
	discard(response)
	switch {
	case response.StatusCode == http.StatusUnauthorized:
		challenge, _ := BearerChallenge(response.Header)
		return challenge, nil
	case unavailableStatus(response.StatusCode):
		return Bearer{}, ErrUnavailable
	default:
		return Bearer{}, nil
	}
}

// protectedResource returns the server's protected resource metadata: from the challenge's
// resource_metadata when it names one, else from the path-inserted and then the root well-known
// URI, each keeping the server URL's query as RFC 9728 does. It returns nil when the server
// publishes none.
func protectedResource(ctx context.Context, guard *Guard, endpoint *url.URL, challenge Bearer) (*resourceDocument, error) {
	var document resourceDocument
	if challenge.ResourceMetadata != "" {
		target, err := guard.Allowed(ctx, challenge.ResourceMetadata)
		if err != nil {
			return nil, err
		}
		found, err := fetchJSON(ctx, guard, target.String(), &document)
		if err != nil {
			return nil, err
		}
		if !found {
			return nil, ErrDiscovery
		}
		return &document, nil
	}
	origin := endpoint.Scheme + "://" + endpoint.Host
	query := ""
	if endpoint.RawQuery != "" {
		query = "?" + endpoint.RawQuery
	}
	var candidates []string
	if endpointPath := strings.TrimSuffix(endpoint.EscapedPath(), "/"); endpointPath != "" {
		candidates = append(candidates, origin+protectedResourceWellKnown+endpointPath+query)
	}
	candidates = append(candidates, origin+protectedResourceWellKnown+query)
	for _, candidate := range candidates {
		found, err := fetchJSON(ctx, guard, candidate, &document)
		if err != nil {
			return nil, err
		}
		if found {
			return &document, nil
		}
	}
	return nil, nil
}

// serverMetadata fetches the issuer's metadata from the first well-known URI that has it, in the
// specification's order: RFC 8414 and then OIDC with the issuer's path inserted, then OIDC with
// it appended; an issuer without a path has only the first two.
func serverMetadata(ctx context.Context, guard *Guard, issuer *url.URL) (serverDocument, error) {
	origin := issuer.Scheme + "://" + issuer.Host
	issuerPath := strings.TrimSuffix(issuer.EscapedPath(), "/")
	candidates := []string{origin + rfc8414WellKnown + issuerPath, origin + oidcWellKnown + issuerPath}
	if issuerPath != "" {
		candidates = append(candidates, origin+issuerPath+oidcWellKnown)
	}
	for _, candidate := range candidates {
		var document serverDocument
		found, err := fetchJSON(ctx, guard, candidate, &document)
		if err != nil {
			return serverDocument{}, err
		}
		if found {
			return document, nil
		}
	}
	return serverDocument{}, ErrDiscovery
}

// checkServer holds the authorization server's metadata to the pinned issuer, the endpoint rules
// and the entry's client kind.
func checkServer(ctx context.Context, guard *Guard, metadata serverDocument, settings config.MCPOAuth) error {
	if metadata.Issuer != settings.Issuer {
		return ErrIssuerMismatch
	}
	if _, err := parseHTTPS(metadata.AuthorizationEndpoint); err != nil {
		return ErrAddressRefused
	}
	if metadata.TokenEndpoint == "" {
		return ErrMalformed
	}
	for _, endpoint := range []string{metadata.TokenEndpoint, metadata.RevocationEndpoint, metadata.RegistrationEndpoint} {
		if endpoint == "" {
			continue
		}
		if _, err := guard.Allowed(ctx, endpoint); err != nil {
			return err
		}
	}
	if !slices.Contains(metadata.CodeChallengeMethodsSupported, methodS256) {
		return ErrPKCEUnsupported
	}
	switch settings.Client {
	case config.MCPOAuthClientMetadataDocument:
		if !metadata.ClientIDMetadataDocumentSupported {
			return ErrCIMDUnsupported
		}
	case config.MCPOAuthClientDynamic:
		if metadata.RegistrationEndpoint == "" {
			return ErrDynamicUnsupported
		}
	}
	return nil
}

// fetchJSON gets a JSON document into target. It reports false, with no error, when the server
// answers that the document is not there.
func fetchJSON(ctx context.Context, guard *Guard, target string, into any) (bool, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return false, ErrAddressRefused
	}
	request.Header.Set("Accept", "application/json")
	response, err := guard.client.Do(request)
	if err != nil {
		return false, requestError(err)
	}
	switch {
	case response.StatusCode == http.StatusOK:
	case unavailableStatus(response.StatusCode):
		discard(response)
		return false, ErrUnavailable
	case response.StatusCode >= 400:
		discard(response)
		return false, nil
	default:
		discard(response)
		return false, ErrMalformed
	}
	body, err := readBody(response)
	if err != nil {
		return false, err
	}
	if err := json.Unmarshal(body, into); err != nil {
		return false, ErrMalformed
	}
	return true, nil
}

func unavailableStatus(status int) bool {
	return status == http.StatusRequestTimeout || status == http.StatusTooManyRequests || status >= 500
}

func nonEmpty(values []string) []string {
	if len(values) == 0 {
		return nil
	}
	return values
}
