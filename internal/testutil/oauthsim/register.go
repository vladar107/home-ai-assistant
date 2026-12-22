package oauthsim

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
)

type RegistrationReply int

const (
	RegistrationPublic RegistrationReply = iota
	RegistrationWithSecret
	RegistrationOtherMethod
	RegistrationRefused
)

type Registration struct {
	Request  map[string]any
	ClientID string
	Status   int
}

type ClientMetadata struct {
	ClientID     string
	RedirectURIs []string
}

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
