package oauthsim

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/vladar107/home-ai-assistant/internal/testutil/simt"
)

const (
	// Every secret the simulator issues contains it, so a test can search logs and traces for
	// leaks.
	Marker = "oauthsim-secret-marker"
	// It is in every error the simulator answers, so a test can check that nothing the server said
	// reaches an error or a log.
	ErrorDescription = "synthetic-authorization-server-text"

	ClientID     = "oauthsim-client"
	RedirectURL  = "http://127.0.0.1:53682/mcp/oauth/callback"
	ClientSecret = Marker + "-client-secret"

	WrongIssuer       = "https://issuer.example.net"
	JavaScriptURL     = "javascript:alert(document.domain)"
	RetryAfterSeconds = 30

	AuthorizePath      = "/authorize"
	TokenPath          = "/token"
	RevocationPath     = "/revoke"
	RegistrationPath   = "/register"
	ClientMetadataPath = "/oauth-client.json"

	rfc8414WellKnown = "/.well-known/oauth-authorization-server"
	oidcWellKnown    = "/.well-known/openid-configuration"

	defaultLifetime = time.Hour
	codeLifetime    = 10 * time.Minute
)

type Option func(*options)

type options struct {
	tls        bool
	issuerPath string
}

func WithTLS() Option { return func(o *options) { o.tls = true } }

func WithIssuerPath(issuerPath string) Option {
	return func(o *options) {
		if trimmed := strings.Trim(issuerPath, "/"); trimmed != "" {
			o.issuerPath = "/" + trimmed
		}
	}
}

type Request struct {
	Method    string
	Path      string
	Query     url.Values
	OtherPort bool
}

type Simulator struct {
	server     *httptest.Server
	other      *httptest.Server
	tls        bool
	issuerPath string
	release    chan struct{}
	closeOnce  sync.Once

	mu               sync.Mutex
	now              func() time.Time
	discovery        Discovery
	metadata         Metadata
	metadataRedirect string
	clients          map[string]Client
	clientMetadata   ClientMetadata
	resources        []string
	denied           bool
	iss              IssMode
	noRefreshTokens  bool
	extraScopes      []string
	omitScope        bool
	lifetime         time.Duration
	tokenFault       Fault
	tokenFaults      []Fault
	revocationStatus int
	registration     RegistrationReply

	counter       int
	grants        int
	codes         map[string]issuedCode
	accesses      map[string]TokenInfo
	refreshes     map[string]TokenInfo
	requests      []Request
	tokenRequests []TokenRequest
	revocations   []Revocation
	registrations []Registration
	refreshCount  int
}

func New(t simt.T, opts ...Option) *Simulator {
	t.Helper()
	var o options
	for _, opt := range opts {
		opt(&o)
	}
	s := &Simulator{
		tls:        o.tls,
		issuerPath: o.issuerPath,
		release:    make(chan struct{}),
		now:        time.Now,
		discovery:  DiscoveryRFC8414,
		clients:    map[string]Client{},
		lifetime:   defaultLifetime,
		codes:      map[string]issuedCode{},
		accesses:   map[string]TokenInfo{},
		refreshes:  map[string]TokenInfo{},
	}
	s.server = s.start(false)
	s.other = s.start(true)
	t.Cleanup(s.Close)

	issuer := s.Issuer()
	s.metadata = Metadata{
		Issuer:                                     issuer,
		AuthorizationEndpoint:                      issuer + AuthorizePath,
		TokenEndpoint:                              issuer + TokenPath,
		RevocationEndpoint:                         issuer + RevocationPath,
		RegistrationEndpoint:                       issuer + RegistrationPath,
		ResponseTypesSupported:                     []string{"code"},
		GrantTypesSupported:                        []string{"authorization_code", "refresh_token"},
		CodeChallengeMethodsSupported:              []string{"S256"},
		TokenEndpointAuthMethodsSupported:          []string{"none", "client_secret_basic", "client_secret_post"},
		ClientIDMetadataDocumentSupported:          true,
		AuthorizationResponseIssParameterSupported: true,
	}
	s.clientMetadata = ClientMetadata{ClientID: s.ClientMetadataURL(), RedirectURIs: []string{RedirectURL}}
	s.clients[ClientID] = Client{ID: ClientID, RedirectURIs: []string{RedirectURL}}
	return s
}

func (s *Simulator) start(other bool) *httptest.Server {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { s.serve(w, r, other) })
	if !s.tls {
		return httptest.NewServer(handler)
	}
	server := httptest.NewUnstartedServer(handler)
	server.TLS = ServerTLSConfig()
	server.StartTLS()
	return server
}

func (s *Simulator) Close() {
	s.closeOnce.Do(func() {
		close(s.release)
		s.server.Close()
		s.other.Close()
	})
}

func (s *Simulator) URL() string { return s.server.URL }

func (s *Simulator) OtherPortURL() string { return s.other.URL }

func (s *Simulator) OnOtherPort(endpoint string) string {
	return s.other.URL + strings.TrimPrefix(endpoint, s.server.URL)
}

func (s *Simulator) Issuer() string { return s.server.URL + s.issuerPath }

func (s *Simulator) AuthorizationEndpoint() string { return s.Issuer() + AuthorizePath }
func (s *Simulator) TokenEndpoint() string         { return s.Issuer() + TokenPath }
func (s *Simulator) RevocationEndpoint() string    { return s.Issuer() + RevocationPath }
func (s *Simulator) RegistrationEndpoint() string  { return s.Issuer() + RegistrationPath }

func (s *Simulator) ClientMetadataURL() string { return s.server.URL + ClientMetadataPath }

func (s *Simulator) Client() *http.Client {
	return &http.Client{
		Transport: &http.Transport{TLSClientConfig: clientTLS()},
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
		Timeout: 10 * time.Second,
	}
}

func (s *Simulator) SetClock(now func() time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.now = now
}

func (s *Simulator) AddResource(resource string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !slices.Contains(s.resources, resource) {
		s.resources = append(s.resources, resource)
	}
}

func (s *Simulator) Requests() []Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.requests)
}

func (s *Simulator) RequestsTo(requestPath string) []Request {
	var matching []Request
	for _, request := range s.Requests() {
		if request.Path == requestPath {
			matching = append(matching, request)
		}
	}
	return matching
}

func (s *Simulator) serve(w http.ResponseWriter, r *http.Request, other bool) {
	s.mu.Lock()
	s.requests = append(s.requests, Request{Method: r.Method, Path: r.URL.Path, Query: r.URL.Query(), OtherPort: other})
	s.mu.Unlock()

	if s.serveMetadata(w, r) {
		return
	}
	if r.URL.Path == ClientMetadataPath && r.Method == http.MethodGet {
		s.serveClientMetadata(w)
		return
	}
	endpoint, underIssuer := strings.CutPrefix(r.URL.Path, s.issuerPath)
	switch {
	case !underIssuer:
		http.NotFound(w, r)
	case endpoint == AuthorizePath && r.Method == http.MethodGet:
		s.serveAuthorize(w, r)
	case endpoint == TokenPath && r.Method == http.MethodPost:
		s.serveToken(w, r)
	case endpoint == RevocationPath && r.Method == http.MethodPost:
		s.serveRevocation(w, r)
	case endpoint == RegistrationPath && r.Method == http.MethodPost:
		s.serveRegistration(w, r)
	default:
		http.NotFound(w, r)
	}
}

func (s *Simulator) secret(kind string) string {
	s.counter++
	random := make([]byte, 8)
	_, _ = rand.Read(random)
	return fmt.Sprintf("%s-%s-%d-%s", Marker, kind, s.counter, hex.EncodeToString(random))
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func writeOAuthError(w http.ResponseWriter, status int, code string) {
	writeJSON(w, status, map[string]string{"error": code, "error_description": ErrorDescription})
}
