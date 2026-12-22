package oauthsim

import (
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
)

type IssMode int

const (
	IssFollowMetadata IssMode = iota
	IssCorrect
	IssWrong
	IssAbsent
)

type issuedCode struct {
	client    string
	redirect  string
	challenge string
	resource  string
	scopes    []string
	expires   time.Time
}

func (s *Simulator) SetDenied(denied bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.denied = denied
}

func (s *Simulator) SetIss(mode IssMode) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.iss = mode
}

func (s *Simulator) Visit(authorizationURL string) (string, error) {
	response, err := s.Client().Get(authorizationURL)
	if err != nil {
		return "", err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusFound {
		return "", fmt.Errorf("authorize answered %d", response.StatusCode)
	}
	return response.Header.Get("Location"), nil
}

// RFC 6749 requires an answer without a redirect when the client or its redirect URI is unknown.
func (s *Simulator) serveAuthorize(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	s.mu.Lock()
	defer s.mu.Unlock()
	client, known := s.lookupClient(query.Get("client_id"))
	redirect := query.Get("redirect_uri")
	if !known || !slices.Contains(client.RedirectURIs, redirect) {
		http.Error(w, "unknown client or redirect URI "+ErrorDescription, http.StatusBadRequest)
		return
	}
	answer := url.Values{}
	switch {
	case query.Get("response_type") != "code":
		answer.Set("error", "unsupported_response_type")
	case query.Get("state") == "",
		query.Get("code_challenge_method") != "S256",
		len(query.Get("code_challenge")) != 43:
		answer.Set("error", "invalid_request")
	case query.Get("resource") == "" || (len(s.resources) > 0 && !slices.Contains(s.resources, query.Get("resource"))):
		answer.Set("error", "invalid_target")
	case s.denied:
		answer.Set("error", "access_denied")
	default:
		code := s.secret("code")
		s.codes[code] = issuedCode{
			client:    client.ID,
			redirect:  redirect,
			challenge: query.Get("code_challenge"),
			resource:  query.Get("resource"),
			scopes:    strings.Fields(query.Get("scope")),
			expires:   s.now().Add(codeLifetime),
		}
		answer.Set("code", code)
	}
	if state := query.Get("state"); state != "" {
		answer.Set("state", state)
	}
	switch {
	case s.iss == IssCorrect, s.iss == IssFollowMetadata && s.metadata.AuthorizationResponseIssParameterSupported:
		answer.Set("iss", s.Issuer())
	case s.iss == IssWrong:
		answer.Set("iss", WrongIssuer)
	}
	target, _ := url.Parse(redirect)
	merged := target.Query()
	for name, values := range answer {
		merged[name] = values
	}
	target.RawQuery = merged.Encode()
	http.Redirect(w, r, target.String(), http.StatusFound)
}

func challengeOf(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}
