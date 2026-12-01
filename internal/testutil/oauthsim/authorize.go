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

// IssMode is what iss a redirect from the authorize endpoint carries (RFC 9207).
type IssMode int

const (
	// IssFollowMetadata sends the true issuer when the metadata advertises
	// authorization_response_iss_parameter_supported, and no iss otherwise.
	IssFollowMetadata IssMode = iota
	IssCorrect
	// IssWrong sends WrongIssuer.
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

// SetDenied makes the user decline consent: the authorize endpoint redirects with
// error=access_denied.
func (s *Simulator) SetDenied(denied bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.denied = denied
}

// SetIss chooses the iss of authorize redirects, successful or not.
func (s *Simulator) SetIss(mode IssMode) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.iss = mode
}

// Visit opens an authorization URL as the user's browser would after the user acts on the consent
// screen, and returns the address the browser is sent to, without following it.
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

// serveAuthorize answers 400 without redirecting when the client or its redirect URI is unknown,
// as RFC 6749 requires, and otherwise redirects with a code or an error.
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
