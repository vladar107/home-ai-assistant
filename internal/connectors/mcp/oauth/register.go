package oauth

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"github.com/vladar107/home-ai-assistant/internal/integration"
)

// maximumClientIDLength is the longest client ID the mcp_oauth_clients table holds.
const maximumClientIDLength = 2048

// Registrar keeps the household's dynamic registrations (RFC 7591): one public native client per
// issuer and redirect, registered on first use and reused by every user.
type Registrar struct {
	clients    integration.MCPClients
	clientName string
	logger     *slog.Logger

	mu    sync.Mutex
	gates map[registrationKey]chan struct{}
}

type registrationKey struct {
	issuer   string
	redirect string
}

// NewRegistrar builds the registrar over the stored registrations. clientName is the client_name
// a registration asks for; logger takes the operator's lines about the store.
func NewRegistrar(clients integration.MCPClients, clientName string, logger *slog.Logger) *Registrar {
	return &Registrar{clients: clients, clientName: clientName, logger: logger, gates: make(map[registrationKey]chan struct{})}
}

// Client returns the household's public client at the discovered issuer for redirectURL. It
// registers one at the discovery's registration endpoint, through the guard, when none is stored;
// concurrent first calls for the same issuer and redirect register once.
func (r *Registrar) Client(ctx context.Context, guard *Guard, discovery Discovery, redirectURL string) (ClientAuth, error) {
	if discovery.Issuer == "" || redirectURL == "" {
		return ClientAuth{}, ErrInvalidEntry
	}
	if discovery.RegistrationEndpoint == "" {
		return ClientAuth{}, ErrDynamicUnsupported
	}
	key := registrationKey{issuer: discovery.Issuer, redirect: redirectURL}
	if client, found, err := r.stored(ctx, key); err != nil || found {
		return client, err
	}
	release, err := r.acquire(ctx, key)
	if err != nil {
		return ClientAuth{}, err
	}
	defer release()
	if client, found, err := r.stored(ctx, key); err != nil || found {
		return client, err
	}
	clientID, err := r.register(ctx, guard, discovery.RegistrationEndpoint, redirectURL)
	if err != nil {
		return ClientAuth{}, err
	}
	if err := r.clients.SaveMCPClient(ctx, integration.MCPClient{Issuer: key.issuer, RedirectURI: key.redirect, ClientID: clientID}); err != nil {
		return ClientAuth{}, r.storeError(ctx, "save", err)
	}
	return PublicClient(clientID), nil
}

// ExchangeFailed handles a failed code exchange of a Connect that used a dynamic registration. An
// invalid_client forgets the registration the code was issued to, unless a newer one has replaced
// it, and becomes ErrRegistrationDropped, also when forgetting fails; any other error is returned
// as it is. Grants keep the client ID they were issued to and are not touched.
func (r *Registrar) ExchangeFailed(ctx context.Context, pending *Pending, err error) error {
	if !errors.Is(err, ErrInvalidClient) {
		return err
	}
	if _, err := r.clients.DeleteMCPClient(ctx, pending.Discovery.Issuer, pending.RedirectURL, pending.Client.id); err != nil {
		_ = r.storeError(ctx, "delete", err)
	}
	return ErrRegistrationDropped
}

func (r *Registrar) stored(ctx context.Context, key registrationKey) (ClientAuth, bool, error) {
	row, found, err := r.clients.LoadMCPClient(ctx, key.issuer, key.redirect)
	if err != nil {
		return ClientAuth{}, false, r.storeError(ctx, "load", err)
	}
	if !found {
		return ClientAuth{}, false, nil
	}
	return PublicClient(row.ClientID), true, nil
}

// storeError reduces a failed read or write of the stored registrations to a class, logging it
// for the operator unless the caller gave up.
func (r *Registrar) storeError(ctx context.Context, step string, err error) error {
	if errors.Is(ctx.Err(), context.Canceled) {
		return ErrCancelled
	}
	r.logger.ErrorContext(ctx, "mcp.oauth.registration.store_failed", "step", step, "error", err)
	return ErrUnavailable
}

// acquire waits for the key's registration gate, or for ctx.
func (r *Registrar) acquire(ctx context.Context, key registrationKey) (func(), error) {
	r.mu.Lock()
	gate, found := r.gates[key]
	if !found {
		gate = make(chan struct{}, 1)
		r.gates[key] = gate
	}
	r.mu.Unlock()
	select {
	case gate <- struct{}{}:
		return func() { <-gate }, nil
	case <-ctx.Done():
		if errors.Is(ctx.Err(), context.Canceled) {
			return nil, ErrCancelled
		}
		return nil, ErrUnavailable
	}
}

// register sends the registration request and returns the client ID assigned. The answer's
// registration_access_token and registration_client_uri are never read, so they are not kept.
func (r *Registrar) register(ctx context.Context, guard *Guard, endpoint, redirectURL string) (string, error) {
	body, err := json.Marshal(struct {
		RedirectURIs            []string `json:"redirect_uris"`
		TokenEndpointAuthMethod string   `json:"token_endpoint_auth_method"`
		GrantTypes              []string `json:"grant_types"`
		ResponseTypes           []string `json:"response_types"`
		ApplicationType         string   `json:"application_type"`
		ClientName              string   `json:"client_name,omitempty"`
	}{
		RedirectURIs:            []string{redirectURL},
		TokenEndpointAuthMethod: string(AuthNone),
		GrantTypes:              []string{"authorization_code", "refresh_token"},
		ResponseTypes:           []string{"code"},
		ApplicationType:         "native",
		ClientName:              r.clientName,
	})
	if err != nil {
		return "", ErrInvalidEntry
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return "", ErrAddressRefused
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json")
	response, err := guard.client.Do(request)
	if err != nil {
		return "", requestError(err)
	}
	switch {
	case unavailableStatus(response.StatusCode):
		discard(response)
		return "", ErrUnavailable
	case response.StatusCode >= 400:
		discard(response)
		return "", ErrDynamicUnsupported
	case response.StatusCode != http.StatusCreated && response.StatusCode != http.StatusOK:
		discard(response)
		return "", ErrMalformed
	}
	answer, err := readBody(response)
	if err != nil {
		return "", err
	}
	var registered struct {
		ClientID                string  `json:"client_id"`
		ClientSecret            string  `json:"client_secret"`
		TokenEndpointAuthMethod *string `json:"token_endpoint_auth_method"`
	}
	if err := json.Unmarshal(answer, &registered); err != nil {
		return "", ErrMalformed
	}
	if registered.ClientSecret != "" || (registered.TokenEndpointAuthMethod != nil && *registered.TokenEndpointAuthMethod != string(AuthNone)) {
		return "", ErrDynamicUnsupported
	}
	if !validClientID(registered.ClientID) {
		return "", ErrMalformed
	}
	return registered.ClientID, nil
}

func validClientID(clientID string) bool {
	return clientID != "" && len(clientID) <= maximumClientIDLength && utf8.ValidString(clientID) &&
		strings.IndexFunc(clientID, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) < 0
}
