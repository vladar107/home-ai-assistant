package mcpsim

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"

	"github.com/vladar107/home-ai-assistant/internal/testutil/oauthsim"
)

const protectedResourceWellKnown = "/.well-known/oauth-protected-resource"

type Challenge int

const (
	ChallengeFull Challenge = iota
	ChallengeNoScope
	ChallengeNone
)

type PRMServe int

const (
	PRMBoth PRMServe = iota
	PRMPathInsertedOnly
	PRMRootOnly
	PRMNone
)

type OAuth struct {
	Server    *oauthsim.Simulator
	Resource  string
	Scopes    []string
	Challenge Challenge
	PRM       PRMServe

	AdvertisedResource   string
	AuthorizationServers []string
	ScopesSupported      []string
	ResourceMetadataURL  string
	RedirectPRM          string
}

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

func (s *Simulator) RequireScopes(tool string, scopes ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.toolScopes[tool] = slices.Clone(scopes)
}

func (s *Simulator) PRMURL() string { return s.server.URL + protectedResourceWellKnown + Path }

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
	status    int
	errorCode string
	scopes    []string
}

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
