package oauthsim

import (
	"maps"
	"net/http"
	"slices"
)

type Discovery int

const (
	DiscoveryRFC8414 Discovery = 1 << iota
	DiscoveryOIDC
	// For an issuer without a path it is the same URI as DiscoveryOIDC.
	DiscoveryOIDCAppended
)

type Metadata struct {
	Issuer                                     string
	AuthorizationEndpoint                      string
	TokenEndpoint                              string
	RevocationEndpoint                         string
	RegistrationEndpoint                       string
	ResponseTypesSupported                     []string
	GrantTypesSupported                        []string
	CodeChallengeMethodsSupported              []string
	ScopesSupported                            []string
	TokenEndpointAuthMethodsSupported          []string
	ClientIDMetadataDocumentSupported          bool
	AuthorizationResponseIssParameterSupported bool
	Extra                                      map[string]any
}

func (m Metadata) document() map[string]any {
	document := map[string]any{}
	texts := map[string]string{
		"issuer":                 m.Issuer,
		"authorization_endpoint": m.AuthorizationEndpoint,
		"token_endpoint":         m.TokenEndpoint,
		"revocation_endpoint":    m.RevocationEndpoint,
		"registration_endpoint":  m.RegistrationEndpoint,
	}
	for name, value := range texts {
		if value != "" {
			document[name] = value
		}
	}
	lists := map[string][]string{
		"response_types_supported":              m.ResponseTypesSupported,
		"grant_types_supported":                 m.GrantTypesSupported,
		"code_challenge_methods_supported":      m.CodeChallengeMethodsSupported,
		"scopes_supported":                      m.ScopesSupported,
		"token_endpoint_auth_methods_supported": m.TokenEndpointAuthMethodsSupported,
	}
	for name, value := range lists {
		if value != nil {
			document[name] = value
		}
	}
	if m.ClientIDMetadataDocumentSupported {
		document["client_id_metadata_document_supported"] = true
	}
	if m.AuthorizationResponseIssParameterSupported {
		document["authorization_response_iss_parameter_supported"] = true
	}
	maps.Copy(document, m.Extra)
	return document
}

func (s *Simulator) SetDiscovery(discovery Discovery) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.discovery = discovery
}

func (s *Simulator) EditMetadata(edit func(*Metadata)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	metadata := s.metadata
	metadata.ResponseTypesSupported = slices.Clone(metadata.ResponseTypesSupported)
	metadata.GrantTypesSupported = slices.Clone(metadata.GrantTypesSupported)
	metadata.CodeChallengeMethodsSupported = slices.Clone(metadata.CodeChallengeMethodsSupported)
	metadata.ScopesSupported = slices.Clone(metadata.ScopesSupported)
	metadata.TokenEndpointAuthMethodsSupported = slices.Clone(metadata.TokenEndpointAuthMethodsSupported)
	metadata.Extra = maps.Clone(metadata.Extra)
	edit(&metadata)
	s.metadata = metadata
}

func (s *Simulator) Metadata() Metadata {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.metadata
}

func (s *Simulator) RedirectMetadata(target string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.metadataRedirect = target
}

func (s *Simulator) RFC8414URL() string      { return s.server.URL + rfc8414WellKnown + s.issuerPath }
func (s *Simulator) OIDCURL() string         { return s.server.URL + oidcWellKnown + s.issuerPath }
func (s *Simulator) OIDCAppendedURL() string { return s.server.URL + s.issuerPath + oidcWellKnown }

func (s *Simulator) serveMetadata(w http.ResponseWriter, r *http.Request) bool {
	s.mu.Lock()
	discovery, redirect, document := s.discovery, s.metadataRedirect, s.metadata.document()
	s.mu.Unlock()
	requested := r.URL.Path
	published := (discovery&DiscoveryRFC8414 != 0 && requested == rfc8414WellKnown+s.issuerPath) ||
		(discovery&DiscoveryOIDC != 0 && requested == oidcWellKnown+s.issuerPath) ||
		(discovery&DiscoveryOIDCAppended != 0 && requested == s.issuerPath+oidcWellKnown)
	if !published || r.Method != http.MethodGet {
		return false
	}
	if redirect != "" {
		http.Redirect(w, r, redirect, http.StatusFound)
		return true
	}
	writeJSON(w, http.StatusOK, document)
	return true
}
