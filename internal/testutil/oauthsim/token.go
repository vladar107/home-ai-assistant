package oauthsim

import (
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

// An empty AuthMethod means "none" without a secret and "client_secret_basic" with one.
type Client struct {
	ID           string
	Secret       string
	AuthMethod   string
	RedirectURIs []string
}

func (c Client) authMethod() string {
	switch {
	case c.AuthMethod != "":
		return c.AuthMethod
	case c.Secret != "":
		return "client_secret_basic"
	default:
		return "none"
	}
}

type Fault int

const (
	FaultNone Fault = iota
	FaultInvalidGrant
	FaultInvalidClient
	FaultInvalidRequest
	FaultRateLimited
	FaultServerError
	FaultMalformed
	FaultTokenType
	// A client must accept a lowercase "bearer".
	FaultLowercaseTokenType
	FaultNoAccessToken
	FaultHang
	FaultClose
	FaultLoseResponse
)

// Status is zero when the connection was held or closed.
type TokenRequest struct {
	GrantType  string
	ClientID   string
	AuthMethod string
	Form       url.Values
	Status     int
}

type TokenInfo struct {
	ClientID string
	Issuer   string
	Resource string
	Scopes   []string
	Expires  time.Time
	grant    int
}

type Tokens struct {
	AccessToken  string
	RefreshToken string
	Expires      time.Time
}

type Revocation struct {
	Token         string
	TokenTypeHint string
	ClientID      string
	Known         bool
}

func (s *Simulator) AddClient(client Client) {
	s.mu.Lock()
	defer s.mu.Unlock()
	client.RedirectURIs = slices.Clone(client.RedirectURIs)
	s.clients[client.ID] = client
}

func (s *Simulator) ForgetClient(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.clients, id)
}

func (s *Simulator) lookupClient(id string) (Client, bool) {
	if client, known := s.clients[id]; known {
		return client, true
	}
	if id == s.ClientMetadataURL() && s.metadata.ClientIDMetadataDocumentSupported && s.clientMetadata.ClientID == id {
		return Client{ID: id, RedirectURIs: s.clientMetadata.RedirectURIs}, true
	}
	return Client{}, false
}

func (s *Simulator) SetRefreshTokens(issue bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.noRefreshTokens = !issue
}

func (s *Simulator) SetExtraScopes(scopes ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.extraScopes = slices.Clone(scopes)
}

func (s *Simulator) SetOmitScope(omit bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.omitScope = omit
}

func (s *Simulator) SetAccessTokenLifetime(lifetime time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lifetime = lifetime
}

func (s *Simulator) SetTokenFault(fault Fault) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tokenFault = fault
}

func (s *Simulator) FailNextTokens(faults ...Fault) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tokenFaults = append(s.tokenFaults, faults...)
}

func (s *Simulator) SetRevocationStatus(status int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.revocationStatus = status
}

func (s *Simulator) Issue(clientID, resource string, scopes ...string) Tokens {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.grants++
	access, refresh, expires := s.issue(TokenInfo{ClientID: clientID, Resource: resource, Scopes: slices.Clone(scopes), grant: s.grants})
	return Tokens{AccessToken: access, RefreshToken: refresh, Expires: expires}
}

func (s *Simulator) Introspect(token string) (TokenInfo, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	info, known := s.accesses[token]
	if !known || !s.now().Before(info.Expires) {
		return TokenInfo{}, false
	}
	info.Scopes = slices.Clone(info.Scopes)
	return info, true
}

func (s *Simulator) RefreshTokenLive(token string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, live := s.refreshes[token]
	return live
}

func (s *Simulator) ExpireAccessTokens() {
	s.mu.Lock()
	defer s.mu.Unlock()
	clear(s.accesses)
}

func (s *Simulator) TokenRequests() []TokenRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	requests := slices.Clone(s.tokenRequests)
	for i := range requests {
		requests[i].Form = maps.Clone(requests[i].Form)
	}
	return requests
}

func (s *Simulator) Refreshes() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.refreshCount
}

func (s *Simulator) Revocations() []Revocation {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.revocations)
}

func (s *Simulator) issue(info TokenInfo) (access, refresh string, expires time.Time) {
	info.Issuer = s.Issuer()
	expires = s.now().Add(s.lifetime)
	info.Expires = expires
	access = s.secret("access")
	s.accesses[access] = info
	if !s.noRefreshTokens {
		refresh = s.secret("refresh")
		info.Expires = time.Time{}
		s.refreshes[refresh] = info
	}
	return access, refresh, expires
}

func credentials(r *http.Request) (id, secret, method string) {
	basicID, basicSecret, basic := r.BasicAuth()
	posted := r.PostForm.Get("client_secret")
	switch {
	case basic && posted != "":
		return basicID, "", "multiple"
	case basic:
		id, _ = url.QueryUnescape(basicID)
		secret, _ = url.QueryUnescape(basicSecret)
		return id, secret, "client_secret_basic"
	case posted != "":
		return r.PostForm.Get("client_id"), posted, "client_secret_post"
	default:
		return r.PostForm.Get("client_id"), "", "none"
	}
}

func (s *Simulator) authenticate(id, secret, method string) (Client, bool) {
	client, known := s.lookupClient(id)
	if !known || method != client.authMethod() || (method != "none" && secret != client.Secret) {
		return Client{}, false
	}
	return client, true
}

func (s *Simulator) serveToken(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	id, secret, method := credentials(r)
	s.mu.Lock()
	index := len(s.tokenRequests)
	s.tokenRequests = append(s.tokenRequests, TokenRequest{
		GrantType:  r.PostForm.Get("grant_type"),
		ClientID:   id,
		AuthMethod: method,
		Form:       maps.Clone(r.PostForm),
	})
	fault := s.tokenFault
	if len(s.tokenFaults) > 0 {
		fault, s.tokenFaults = s.tokenFaults[0], s.tokenFaults[1:]
	}
	s.mu.Unlock()

	status := s.answerToken(w, r, fault, id, secret, method)
	s.mu.Lock()
	s.tokenRequests[index].Status = status
	s.mu.Unlock()
}

func (s *Simulator) answerToken(w http.ResponseWriter, r *http.Request, fault Fault, id, secret, method string) int {
	switch fault {
	case FaultInvalidGrant:
		writeOAuthError(w, http.StatusBadRequest, "invalid_grant")
		return http.StatusBadRequest
	case FaultInvalidClient:
		writeOAuthError(w, http.StatusUnauthorized, "invalid_client")
		return http.StatusUnauthorized
	case FaultInvalidRequest:
		writeOAuthError(w, http.StatusBadRequest, "invalid_request")
		return http.StatusBadRequest
	case FaultRateLimited:
		w.Header().Set("Retry-After", strconv.Itoa(RetryAfterSeconds))
		writeOAuthError(w, http.StatusTooManyRequests, "temporarily_unavailable")
		return http.StatusTooManyRequests
	case FaultServerError:
		writeOAuthError(w, http.StatusInternalServerError, "server_error")
		return http.StatusInternalServerError
	case FaultMalformed:
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":`))
		return http.StatusOK
	case FaultHang:
		select {
		case <-r.Context().Done():
		case <-s.release:
		}
		return 0
	case FaultClose:
		hangUp(w)
		return 0
	}

	status, body := s.grant(r.PostForm, id, secret, method)
	switch fault {
	case FaultLoseResponse:
		hangUp(w)
		return 0
	case FaultTokenType:
		if status == http.StatusOK {
			body["token_type"] = "mac"
		}
	case FaultLowercaseTokenType:
		if status == http.StatusOK {
			body["token_type"] = "bearer"
		}
	case FaultNoAccessToken:
		if status == http.StatusOK {
			delete(body, "access_token")
		}
	}
	writeJSON(w, status, body)
	return status
}

func (s *Simulator) grant(form url.Values, id, secret, method string) (int, map[string]any) {
	failure := func(status int, code string) (int, map[string]any) {
		return status, map[string]any{"error": code, "error_description": ErrorDescription}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	client, authenticated := s.authenticate(id, secret, method)
	if !authenticated {
		return failure(http.StatusUnauthorized, "invalid_client")
	}
	var info TokenInfo
	switch form.Get("grant_type") {
	case "authorization_code":
		code, known := s.codes[form.Get("code")]
		delete(s.codes, form.Get("code"))
		switch {
		case !known, code.client != client.ID, !s.now().Before(code.expires),
			form.Get("redirect_uri") != code.redirect, challengeOf(form.Get("code_verifier")) != code.challenge:
			return failure(http.StatusBadRequest, "invalid_grant")
		case form.Get("resource") != code.resource:
			return failure(http.StatusBadRequest, "invalid_target")
		}
		s.grants++
		info = TokenInfo{ClientID: client.ID, Resource: code.resource, Scopes: union(code.scopes, s.extraScopes), grant: s.grants}
	case "refresh_token":
		previous, known := s.refreshes[form.Get("refresh_token")]
		switch {
		case !known || previous.ClientID != client.ID:
			return failure(http.StatusBadRequest, "invalid_grant")
		case form.Get("resource") != previous.Resource:
			return failure(http.StatusBadRequest, "invalid_target")
		}
		scopes := previous.Scopes
		if requested := strings.Fields(form.Get("scope")); len(requested) > 0 {
			for _, scope := range requested {
				if !slices.Contains(previous.Scopes, scope) {
					return failure(http.StatusBadRequest, "invalid_scope")
				}
			}
			scopes = requested
		}
		if !s.noRefreshTokens {
			delete(s.refreshes, form.Get("refresh_token"))
		}
		s.refreshCount++
		info = TokenInfo{ClientID: client.ID, Resource: previous.Resource, Scopes: union(scopes, s.extraScopes), grant: previous.grant}
	default:
		return failure(http.StatusBadRequest, "unsupported_grant_type")
	}
	access, refresh, _ := s.issue(info)
	body := map[string]any{
		"access_token": access,
		"token_type":   "Bearer",
		"expires_in":   int(s.lifetime / time.Second),
	}
	if refresh != "" {
		body["refresh_token"] = refresh
	}
	if len(info.Scopes) > 0 && !s.omitScope {
		body["scope"] = strings.Join(info.Scopes, " ")
	}
	return http.StatusOK, body
}

func union(scopes, extra []string) []string {
	joined := slices.Clone(scopes)
	for _, scope := range extra {
		if !slices.Contains(joined, scope) {
			joined = append(joined, scope)
		}
	}
	return joined
}

func hangUp(w http.ResponseWriter) {
	hijacker, ok := w.(http.Hijacker)
	if !ok {
		panic("oauthsim: the connection cannot be hijacked")
	}
	conn, _, err := hijacker.Hijack()
	if err == nil {
		_ = conn.Close()
	}
}

// RFC 7009: revoking a refresh token also revokes every access token of its grant.
func (s *Simulator) serveRevocation(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	id, secret, method := credentials(r)
	token := r.PostForm.Get("token")
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, authenticated := s.authenticate(id, secret, method); !authenticated {
		writeOAuthError(w, http.StatusUnauthorized, "invalid_client")
		return
	}
	revocation := Revocation{Token: token, TokenTypeHint: r.PostForm.Get("token_type_hint"), ClientID: id}
	if status := s.revocationStatus; status != 0 && status != http.StatusOK {
		s.revocations = append(s.revocations, revocation)
		writeOAuthError(w, status, "temporarily_unavailable")
		return
	}
	if refresh, known := s.refreshes[token]; known && refresh.ClientID == id {
		revocation.Known = true
		delete(s.refreshes, token)
		for value, access := range s.accesses {
			if access.grant == refresh.grant {
				delete(s.accesses, value)
			}
		}
	}
	if access, known := s.accesses[token]; known && access.ClientID == id {
		revocation.Known = true
		delete(s.accesses, token)
	}
	s.revocations = append(s.revocations, revocation)
	w.WriteHeader(http.StatusOK)
}
