package oauthsim

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
)

// RegistrationReply is how the registration endpoint answers (RFC 7591).
type RegistrationReply int

const (
	// RegistrationPublic registers a public client with token_endpoint_auth_method none.
	RegistrationPublic RegistrationReply = iota
	// RegistrationWithSecret registers the client with token_endpoint_auth_method none but also
	// answers a client_secret.
	RegistrationWithSecret
	// RegistrationOtherMethod registers the client with token_endpoint_auth_method
	// private_key_jwt.
	RegistrationOtherMethod
	// RegistrationRefused answers 400 invalid_client_metadata.
	RegistrationRefused
)

// Registration is one request to the registration endpoint. ClientID is empty when nothing was
// registered.
type Registration struct {
	Request  map[string]any
	ClientID string
	Status   int
}

// ClientMetadata is the client ID metadata document served at ClientMetadataURL.
type ClientMetadata struct {
	ClientID     string
	RedirectURIs []string
}

// SetRegistration chooses how the registration endpoint answers.
func (s *Simulator) SetRegistration(reply RegistrationReply) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.registration = reply
}

func (s *Simulator) Registrations() []Registration {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.registrations)
}

// SetClientMetadata changes the client ID metadata document. The server accepts the document's
// client only while its ClientID equals ClientMetadataURL, and only for its RedirectURIs.
func (s *Simulator) SetClientMetadata(document ClientMetadata) {
	s.mu.Lock()
	defer s.mu.Unlock()
	document.RedirectURIs = slices.Clone(document.RedirectURIs)
	s.clientMetadata = document
}

func (s *Simulator) serveClientMetadata(w http.ResponseWriter) {
	s.mu.Lock()
	document := s.clientMetadata
	s.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{
		"client_id":                  document.ClientID,
		"client_name":                "oauthsim test client",
		"application_type":           "native",
		"redirect_uris":              document.RedirectURIs,
		"grant_types":                []string{"authorization_code", "refresh_token"},
		"response_types":             []string{"code"},
		"token_endpoint_auth_method": "none",
	})
}

// serveRegistration registers a native public client that asked for token_endpoint_auth_method
// none and named at least one redirect URI.
func (s *Simulator) serveRegistration(w http.ResponseWriter, r *http.Request) {
	var request map[string]any
	body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<16))
	decodeErr := json.Unmarshal(body, &request)
	var typed struct {
		RedirectURIs []string `json:"redirect_uris"`
		AuthMethod   string   `json:"token_endpoint_auth_method"`
	}
	_ = json.Unmarshal(body, &typed)

	s.mu.Lock()
	defer s.mu.Unlock()
	record := Registration{Request: request, Status: http.StatusBadRequest}
	defer func() { s.registrations = append(s.registrations, record) }()
	if decodeErr != nil || len(typed.RedirectURIs) == 0 || typed.AuthMethod != "none" || s.registration == RegistrationRefused {
		writeOAuthError(w, http.StatusBadRequest, "invalid_client_metadata")
		return
	}
	s.counter++
	client := Client{
		ID:           fmt.Sprintf("oauthsim-dynamic-%d", s.counter),
		AuthMethod:   "none",
		RedirectURIs: typed.RedirectURIs,
	}
	answer := map[string]any{
		"client_id":                 client.ID,
		"client_id_issued_at":       s.now().Unix(),
		"redirect_uris":             client.RedirectURIs,
		"grant_types":               []string{"authorization_code", "refresh_token"},
		"response_types":            []string{"code"},
		"registration_access_token": s.secret("registration"),
		"registration_client_uri":   s.RegistrationEndpoint() + "/" + client.ID,
	}
	if name, ok := request["client_name"]; ok {
		answer["client_name"] = name
	}
	switch s.registration {
	case RegistrationWithSecret:
		client.Secret = s.secret("client-secret")
		answer["client_secret"] = client.Secret
		answer["client_secret_expires_at"] = 0
	case RegistrationOtherMethod:
		client.AuthMethod = "private_key_jwt"
	}
	answer["token_endpoint_auth_method"] = client.AuthMethod
	s.clients[client.ID] = client
	record.ClientID, record.Status = client.ID, http.StatusCreated
	writeJSON(w, http.StatusCreated, answer)
}
