package mcpsim

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"

	"github.com/vladar107/home-ai-assistant/internal/testutil/oauthsim"
)

const protectedResourceWellKnown = "/.well-known/oauth-protected-resource"

// Challenge is the WWW-Authenticate header a 401 carries in OAuth mode.
type Challenge int

const (
	// ChallengeFull names resource_metadata and, when OAuth.Scopes has any, scope.
	ChallengeFull Challenge = iota
	// ChallengeNoScope names resource_metadata only.
	ChallengeNoScope
	// ChallengeNone sends no WWW-Authenticate header.
	ChallengeNone
)

// PRMServe is where the Protected Resource Metadata document (RFC 9728) is published.
type PRMServe int

const (
	// PRMBoth publishes it at the path-inserted and at the root well-known URI.
	PRMBoth PRMServe = iota
	PRMPathInsertedOnly
	PRMRootOnly
	// PRMNone publishes no document, and the challenge names no resource_metadata.
	PRMNone
)

// OAuth configures OAuth mode. Only Server is required; the zero value of every other field is
// the well-behaved server.
type OAuth struct {
	// Server issues the tokens the simulator accepts and is asked whether each one is live.
	Server *oauthsim.Simulator
	// Resource is the audience a token must be issued for. It defaults to URL(), and is added to
	// Server's resources.
	Resource string
	// Scopes is the challenge's scope.
	Scopes    []string
	Challenge Challenge
	PRM       PRMServe

	// AdvertisedResource is the resource the PRM document names; it defaults to Resource.
	AdvertisedResource string
	// AuthorizationServers is the PRM document's list; it defaults to Server's issuer.
	AuthorizationServers []string
	// ScopesSupported is the PRM document's scopes_supported; nil leaves it out.
	ScopesSupported []string
	// ResourceMetadataURL replaces the challenge's resource_metadata.
	ResourceMetadataURL string
	// RedirectPRM answers the published PRM URIs with a 302 to this target.
	RedirectPRM string
}

// EnableOAuth makes every MCP request need a bearer token that config.Server issued for the
// resource and that is still live; others are answered 401 with a challenge.
func (s *Simulator) EnableOAuth(config OAuth) {
	if config.Resource == "" {
		config.Resource = s.URL()
	}
	if config.AdvertisedResource == "" {
		config.AdvertisedResource = config.Resource
	}
	if config.AuthorizationServers == nil {
		config.AuthorizationServers = []string{config.Server.Issuer()}
	}
	config.Server.AddResource(config.Resource)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.oauth = &config
}

// RequireScopes answers a tools/call of the tool 403 insufficient_scope, naming these scopes,
// when the call's token lacks any of them.
func (s *Simulator) RequireScopes(tool string, scopes ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.toolScopes[tool] = slices.Clone(scopes)
}

// PRMURL is the path-inserted well-known URI of the PRM document.
func (s *Simulator) PRMURL() string { return s.server.URL + protectedResourceWellKnown + Path }

// RootPRMURL is the root well-known URI of the PRM document.
func (s *Simulator) RootPRMURL() string { return s.server.URL + protectedResourceWellKnown }

func (s *Simulator) resourceMetadataURL(config *OAuth) string {
	switch {
	case config.ResourceMetadataURL != "":
		return config.ResourceMetadataURL
	case config.PRM == PRMBoth, config.PRM == PRMPathInsertedOnly:
		return s.PRMURL()
	case config.PRM == PRMRootOnly:
		return s.RootPRMURL()
	default:
		return ""
	}
}

// serveResourceMetadata answers a request for a published PRM URI and reports whether it did.
func (s *Simulator) serveResourceMetadata(w http.ResponseWriter, r *http.Request, config *OAuth) bool {
	pathInserted := r.URL.Path == protectedResourceWellKnown+Path && (config.PRM == PRMBoth || config.PRM == PRMPathInsertedOnly)
	root := r.URL.Path == protectedResourceWellKnown && (config.PRM == PRMBoth || config.PRM == PRMRootOnly)
	if r.Method != http.MethodGet || (!pathInserted && !root) {
		return false
	}
	if config.RedirectPRM != "" {
		http.Redirect(w, r, config.RedirectPRM, http.StatusFound)
		return true
	}
	document := map[string]any{
		"resource":                 config.AdvertisedResource,
		"authorization_servers":    config.AuthorizationServers,
		"bearer_methods_supported": []string{"header"},
	}
	if config.ScopesSupported != nil {
		document["scopes_supported"] = config.ScopesSupported
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(document)
	return true
}

type bearerDenial struct {
	status int
	// errorCode is the challenge's error, empty for a request without a token.
	errorCode string
	scopes    []string
}

// checkBearer decides whether the request's bearer token lets it through.
func (s *Simulator) checkBearer(r *http.Request, config *OAuth, record Request) bearerDenial {
	scheme, token, _ := strings.Cut(r.Header.Get("Authorization"), " ")
	if !strings.EqualFold(scheme, "Bearer") || token == "" {
		return bearerDenial{status: http.StatusUnauthorized, scopes: config.Scopes}
	}
	info, live := config.Server.Introspect(token)
	if !live || info.Resource != config.Resource || info.Issuer != config.Server.Issuer() {
		return bearerDenial{status: http.StatusUnauthorized, errorCode: "invalid_token", scopes: config.Scopes}
	}
	if record.RPCMethod != "tools/call" {
		return bearerDenial{}
	}
	var call struct {
		Name string `json:"name"`
	}
	_ = json.Unmarshal(record.Params, &call)
	s.mu.Lock()
	required := s.toolScopes[call.Name]
	s.mu.Unlock()
	for _, scope := range required {
		if !slices.Contains(info.Scopes, scope) {
			return bearerDenial{status: http.StatusForbidden, errorCode: "insufficient_scope", scopes: required}
		}
	}
	return bearerDenial{}
}

func (s *Simulator) deny(w http.ResponseWriter, config *OAuth, denial bearerDenial) {
	if denial.status == http.StatusForbidden || config.Challenge != ChallengeNone {
		var params []string
		if denial.errorCode != "" {
			params = append(params, `error="`+denial.errorCode+`"`)
		}
		if metadata := s.resourceMetadataURL(config); metadata != "" {
			params = append(params, `resource_metadata="`+metadata+`"`)
		}
		if len(denial.scopes) > 0 && (denial.status == http.StatusForbidden || config.Challenge == ChallengeFull) {
			params = append(params, `scope="`+strings.Join(denial.scopes, " ")+`"`)
		}
		challenge := "Bearer"
		if len(params) > 0 {
			challenge += " " + strings.Join(params, ", ")
		}
		w.Header().Set("WWW-Authenticate", challenge)
	}
	writeError(w, denial.status)
}
