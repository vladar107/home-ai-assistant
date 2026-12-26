package mcp

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/vladar107/home-ai-assistant/internal/clip"
	"github.com/vladar107/home-ai-assistant/internal/config"
	"github.com/vladar107/home-ai-assistant/internal/connectors/mcp/oauth"
	"github.com/vladar107/home-ai-assistant/internal/integration"
	"github.com/vladar107/home-ai-assistant/internal/module"
	"github.com/vladar107/home-ai-assistant/internal/netguard"
	"github.com/vladar107/home-ai-assistant/internal/tools"
)

const (
	integrationPrefix = "mcp-"

	defaultIntakeLifetime = 10 * time.Minute
	callTimeout           = 30 * time.Second
	verifyTimeout         = 15 * time.Second
	// Only the server benefits from ending a replaced session.
	closeTimeout = 2 * time.Second

	minimumKeyLength = 16
	maximumKeyLength = 512
	maximumTitleLen  = 200
	// A replayed message that an intake consumed must be consumed again.
	consumedPerPrincipal = 8
)

var (
	ErrUnknownServer = errors.New("the MCP server is not in the catalog")
	ErrNotAllowed    = errors.New("the MCP server is not available to this principal")
	ErrNoKeyNeeded   = errors.New("the MCP server takes no key")
	ErrInvalidKey    = errors.New("the message is not a key for the MCP server")
	ErrKeyRefused    = errors.New("the MCP server refused the key")
	ErrKeyUnverified = errors.New("the MCP server could not verify the key")
	// The key was verified and stored; the status returned with it shows the switch as it is.
	ErrSwitchUnchanged = errors.New("the key is stored but the MCP server could not be turned on")

	// The key was read before it was removed or replaced, or the service has shut down.
	errRetired = errors.New("the MCP session was retired")
)

type SwitchStore interface {
	integration.SwitchReader
	SetEnabled(ctx context.Context, principalID string, integration integration.Switch, enabled bool) error
}

type Config struct {
	Servers        []config.MCPServer
	Credentials    *integration.Credentials
	Repository     integration.Repository
	Switches       SwitchStore
	Logger         *slog.Logger
	Now            func() time.Time
	RefreshTimeout time.Duration
	IntakeLifetime time.Duration

	// Required when an entry is oauth; without it no orphan grant is listed.
	Grants integration.MCPGrants
	// Required when an entry is a dynamic oauth entry.
	Clients    integration.MCPClients
	ClientName string
	// nil, as in production, means one of the service's own. Shutdown waits for its refreshes.
	Refreshers *oauth.Refreshers
	// OAuthClientID is required by a metadata_document entry, OAuthRedirectURL by any oauth entry.
	OAuthClientID    string
	OAuthRedirectURL string
	// What a test injects; the zero value in production.
	Network netguard.Options
	Random  io.Reader
	// Without it no write tool is offered.
	Proposer Proposer
	// Required when an entry declares suggestions.
	Projects integration.MCPProjects
}

type Telemetry interface {
	// outcome is link_sent, connected, denied, expired, state_unmatched, or the class it failed
	// with.
	RecordMCPOAuthConnect(ctx context.Context, server, outcome string)
	// outcome is succeeded, superseded, or the class it failed with.
	RecordMCPOAuthRefresh(ctx context.Context, server, outcome string)
	RecordMCPOAuthStepUp(ctx context.Context, server, outcome string)
}

type noTelemetry struct{}

func (noTelemetry) RecordMCPOAuthConnect(context.Context, string, string) {}
func (noTelemetry) RecordMCPOAuthRefresh(context.Context, string, string) {}
func (noTelemetry) RecordMCPOAuthStepUp(context.Context, string, string)  {}

type Service struct {
	servers        []config.MCPServer
	providers      []*provider
	byName         map[string]*provider
	credentials    *integration.Credentials
	repository     integration.Repository
	switches       SwitchStore
	logger         *slog.Logger
	now            func() time.Time
	refreshTimeout time.Duration
	intakeLifetime time.Duration
	running        atomic.Bool

	grants          integration.MCPGrants
	refreshers      *oauth.Refreshers
	registrar       *oauth.Registrar
	clientID        string
	redirectURL     string
	network         netguard.Options
	random          io.Reader
	telemetry       Telemetry
	proposer        Proposer
	projects        integration.MCPProjects
	metadataCheck   sync.Mutex
	metadataChecked bool

	mu        sync.Mutex
	idle      *sync.Cond
	tasks     int
	lifecycle context.Context
	stop      context.CancelFunc
	// A session is stored only under the generation read before its key was; forget and Shutdown
	// move them on.
	epoch       uint64
	generations map[sessionKey]uint64
	clients     map[sessionKey]*openClient
	// Replaced sessions still finishing their calls before they are closed.
	retiring   map[sessionKey][]*openClient
	lists      map[sessionKey]*listEntry
	problems   map[sessionKey]bool
	unreadable map[sessionKey]bool
	intakes    map[string]pendingIntake
	// Keyed fingerprints under a random per-process secret, which makes them useless outside this
	// process.
	consumed          map[string][]consumedMessage
	consumeSecret     []byte
	authorizations    map[string]pendingAuthorization
	transports        map[string]http.RoundTripper
	suggestionsWarned map[sessionKey]bool
	names             map[sessionKey]*itemNames
	// Offered names of unlisted tools that were ever a change, by server.
	changes map[string]map[string]bool
}

type consumedMessage struct {
	mark   string
	at     time.Time
	result IntakeResult
}

// A list of a server without keys is shared and keyed with an empty principal.
type sessionKey struct {
	server    string
	principal string
}

type generation struct {
	epoch uint64
	count uint64
}

// Closed only after the calls using it end, so no request carries its key once retire returns.
type openClient struct {
	client      *Client
	fingerprint string
	users       sync.WaitGroup
	retired     sync.Once
}

// A second caller waits for the first.
func (c *openClient) retire() {
	c.retired.Do(func() {
		c.users.Wait()
		closeCtx, cancel := context.WithTimeout(context.Background(), closeTimeout)
		defer cancel()
		c.client.Close(closeCtx)
	})
}

type pendingIntake struct {
	server  string
	expires time.Time
}

var _ module.Module = (*Service)(nil)

func NewService(cfg Config) (*Service, error) {
	switch {
	case cfg.Credentials == nil:
		return nil, fmt.Errorf("MCP credentials are required")
	case cfg.Repository == nil:
		return nil, fmt.Errorf("MCP repository is required")
	case cfg.Switches == nil:
		return nil, fmt.Errorf("MCP switches are required")
	case cfg.Logger == nil:
		return nil, fmt.Errorf("MCP logger is required")
	}
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	refresh := cfg.RefreshTimeout
	if refresh <= 0 {
		refresh = defaultRefreshTimeout
	}
	lifetime := cfg.IntakeLifetime
	if lifetime <= 0 {
		lifetime = defaultIntakeLifetime
	}
	refreshers := cfg.Refreshers
	if refreshers == nil {
		refreshers = oauth.NewRefreshers()
	}
	s := &Service{
		servers:        append([]config.MCPServer(nil), cfg.Servers...),
		byName:         make(map[string]*provider, len(cfg.Servers)),
		credentials:    cfg.Credentials,
		repository:     cfg.Repository,
		switches:       cfg.Switches,
		logger:         cfg.Logger,
		now:            now,
		refreshTimeout: refresh,
		intakeLifetime: lifetime,
		generations:    make(map[sessionKey]uint64),
		clients:        make(map[sessionKey]*openClient),
		retiring:       make(map[sessionKey][]*openClient),
		lists:          make(map[sessionKey]*listEntry),
		problems:       make(map[sessionKey]bool),
		unreadable:     make(map[sessionKey]bool),
		intakes:        make(map[string]pendingIntake),
		consumed:       make(map[string][]consumedMessage),
		consumeSecret:  make([]byte, 32),
		grants:         cfg.Grants,
		refreshers:     refreshers,
		clientID:       cfg.OAuthClientID,
		redirectURL:    cfg.OAuthRedirectURL,
		network:        cfg.Network,
		random:         cfg.Random,
		telemetry:      noTelemetry{},
		proposer:       cfg.Proposer,
		projects:       cfg.Projects,
		authorizations: make(map[string]pendingAuthorization),
		transports:     make(map[string]http.RoundTripper),

		suggestionsWarned: make(map[sessionKey]bool),
		names:             make(map[sessionKey]*itemNames),
		changes:           make(map[string]map[string]bool),
	}
	if cfg.Clients != nil {
		s.registrar = oauth.NewRegistrar(cfg.Clients, cfg.ClientName, cfg.Logger)
	}
	if _, err := rand.Read(s.consumeSecret); err != nil {
		return nil, fmt.Errorf("MCP intake secret: %w", err)
	}
	s.idle = sync.NewCond(&s.mu)
	for _, server := range s.servers {
		if _, duplicate := s.byName[server.Name]; duplicate {
			return nil, fmt.Errorf("MCP server %q appears twice", server.Name)
		}
		p := newProvider(s, server)
		if !integration.ValidName(p.sw.Integration) {
			return nil, fmt.Errorf("MCP server %q cannot name an integration", server.Name)
		}
		if err := s.checkOAuthEntry(server); err != nil {
			return nil, err
		}
		if server.Suggestions != nil && s.projects == nil {
			return nil, fmt.Errorf("MCP server %q declares suggestions, which need a project store", server.Name)
		}
		s.providers = append(s.providers, p)
		s.byName[server.Name] = p
	}
	return s, nil
}

// Call it at wiring time, before the service starts.
func (s *Service) SetTelemetry(telemetry Telemetry) {
	if telemetry != nil {
		s.telemetry = telemetry
	}
}

func (s *Service) Descriptor() module.Descriptor {
	return module.Descriptor{ID: "mcp", Version: "0.1.0", Kind: module.KindConnector}
}

func (s *Service) Start(ctx context.Context) error {
	s.mu.Lock()
	s.lifecycle, s.stop = context.WithCancel(context.WithoutCancel(ctx))
	s.running.Store(true)
	s.mu.Unlock()
	for _, server := range s.servers {
		if server.Auth != config.MCPAuthKey && server.Auth != config.MCPAuthOAuth {
			s.warm(server)
		}
	}
	return nil
}

func (s *Service) Ready(context.Context) error {
	if !s.running.Load() {
		return fmt.Errorf("MCP connector is not running")
	}
	return nil
}

// Token refreshes in flight are waited for, so their rotations are stored. No session opens
// afterwards.
func (s *Service) Shutdown(ctx context.Context) error {
	s.mu.Lock()
	s.running.Store(false)
	s.epoch++
	stop := s.stop
	var open []*openClient
	for _, current := range s.clients {
		open = append(open, current)
	}
	for _, replaced := range s.retiring {
		open = append(open, replaced...)
	}
	s.clients = make(map[sessionKey]*openClient)
	s.lists = make(map[sessionKey]*listEntry)
	s.intakes = make(map[string]pendingIntake)
	s.consumed = make(map[string][]consumedMessage)
	s.authorizations = make(map[string]pendingAuthorization)
	s.mu.Unlock()
	if stop != nil {
		stop()
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		var wg sync.WaitGroup
		for _, current := range open {
			wg.Go(current.retire)
		}
		wg.Wait()
		s.waitIdle()
		_ = s.refreshers.Wait(ctx)
	}()
	select {
	case <-done:
	case <-ctx.Done():
	}
	return nil
}

func (s *Service) track(task func(lifecycle context.Context)) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.running.Load() {
		return false
	}
	s.goLocked(func() { task(s.lifecycle) })
	return true
}

// The caller holds s.mu.
func (s *Service) goLocked(task func()) {
	s.tasks++
	go func() {
		defer func() {
			s.mu.Lock()
			s.tasks--
			if s.tasks == 0 {
				s.idle.Broadcast()
			}
			s.mu.Unlock()
		}()
		task()
	}()
}

func (s *Service) waitIdle() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for s.tasks > 0 {
		s.idle.Wait()
	}
}

// The last provider names the servers a principal may use but has not connected, and is not
// switched.
func (s *Service) Providers() []tools.Provider {
	providers := make([]tools.Provider, 0, len(s.providers)+1)
	for _, p := range s.providers {
		providers = append(providers, p)
	}
	return append(providers, unconnectedNotice{service: s})
}

func (s *Service) Switches() []integration.Switch {
	switches := make([]integration.Switch, 0, len(s.providers))
	for _, p := range s.providers {
		switches = append(switches, p.sw)
	}
	return switches
}

func IntegrationName(server string) string {
	return integrationPrefix + server
}

// fingerprint is the key itself or the grant's identity, so a refreshed token keeps the session and
// the list, and a reconnect replaces them.
type credential struct {
	value       string
	authorize   Authorizer
	transport   http.RoundTripper
	fingerprint string
}

func oauthCredential(grant integration.MCPGrant, authorize Authorizer, transport http.RoundTripper) credential {
	identity := strings.Join([]string{"oauth", grant.Resource, grant.Issuer, grant.ClientID, grant.ConnectedAt.UTC().Format(time.RFC3339Nano)}, "\x00")
	return credential{authorize: authorize, transport: transport, fingerprint: fingerprint(identity)}
}

type KeyState string

const (
	KeyNotNeeded KeyState = "not_needed"
	KeyMissing   KeyState = "missing"
	KeyConnected KeyState = "connected"
	// Recorded for another origin than the catalog's, so it is never sent.
	KeyStale   KeyState = "stale"
	KeyRefused KeyState = "refused"
)

type GrantState string

const (
	GrantNotNeeded    GrantState = "not_needed"
	GrantNotConnected GrantState = "not_connected"
	GrantConnected    GrantState = "connected"
	// Still usable; a reconnect asks for the missing scopes.
	GrantNeedsMoreAccess GrantState = "needs_more_access"
	// The grant asked for more access too often; it is not used until the user connects again.
	GrantRefused GrantState = "refused"
	// For another resource or issuer than the catalog's, so it is never sent.
	GrantStale GrantState = "stale"
	// Lost by a refused refresh, a missing credential record, or a switch from a key.
	GrantReconnect GrantState = "reconnect"
)

type standing struct {
	key    KeyState
	grant  GrantState
	scopes []string
}

func (st standing) usable() bool {
	if st.grant != GrantNotNeeded {
		return st.grant == GrantConnected || st.grant == GrantNeedsMoreAccess
	}
	return st.key == KeyNotNeeded || st.key == KeyConnected || st.key == KeyRefused
}

// A key is usable only while its file and its connection record both exist and the record's origin
// is the catalog's. A grant is usable only for the catalog's resource and issuer, and while its
// credential record exists.
func (s *Service) credentialFor(ctx context.Context, principalID string, server config.MCPServer) (credential, standing, error) {
	switch server.Auth {
	case config.MCPAuthKey:
		cred, key, err := s.keyCredentialFor(ctx, principalID, server)
		return cred, standing{key: key, grant: GrantNotNeeded}, err
	case config.MCPAuthOAuth:
		return s.grantCredentialFor(ctx, principalID, server)
	default:
		return credential{}, standing{key: KeyNotNeeded, grant: GrantNotNeeded}, nil
	}
}

func (s *Service) keyCredentialFor(ctx context.Context, principalID string, server config.MCPServer) (credential, KeyState, error) {
	name := IntegrationName(server.Name)
	key, found, err := s.credentials.Read(principalID, name)
	if err != nil {
		s.warnUnreadable(ctx, principalID, server.Name)
		return credential{}, KeyMissing, nil
	}
	record, bound, err := s.repository.LoadIntegrationConnection(ctx, principalID, name)
	if err != nil {
		return credential{}, KeyMissing, err
	}
	switch {
	case !found || !bound:
		return credential{}, KeyMissing, nil
	case record.WorkspaceID != server.Origin():
		return credential{}, KeyStale, nil
	}
	state := KeyConnected
	if s.hasProblem(sessionKey{server.Name, principalID}) {
		state = KeyRefused
	}
	return credential{value: key, fingerprint: fingerprint(key)}, state, nil
}

func (s *Service) warnUnreadable(ctx context.Context, principalID, server string) {
	if s.firstUnreadable(sessionKey{server, principalID}) {
		s.logger.WarnContext(ctx, "mcp.credentials.unreadable", "principal_id", principalID, "server", server)
	}
}

func fingerprint(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:])
}

func (s *Service) firstUnreadable(key sessionKey) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.unreadable[key] {
		return false
	}
	s.unreadable[key] = true
	return true
}

// Read it before the key; a session is stored only while it is unchanged.
func (s *Service) generation(key sessionKey) generation {
	s.mu.Lock()
	defer s.mu.Unlock()
	return generation{epoch: s.epoch, count: s.generations[key]}
}

// Refuses with errRetired when the generation moved on, so a key read before it was removed cannot
// open a session. The caller runs release when its call ends.
func (s *Service) clientFor(key sessionKey, server config.MCPServer, cred credential, gen generation) (*Client, func(), error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.running.Load() || gen != (generation{epoch: s.epoch, count: s.generations[key]}) {
		return nil, nil, errRetired
	}
	current := s.clients[key]
	if current != nil && current.fingerprint == cred.fingerprint {
		current.users.Add(1)
		return current.client, current.users.Done, nil
	}
	client, err := newClient(server, cred)
	if err != nil {
		return nil, nil, err
	}
	fresh := &openClient{client: client, fingerprint: cred.fingerprint}
	fresh.users.Add(1)
	s.clients[key] = fresh
	if current != nil {
		s.retiring[key] = append(s.retiring[key], current)
		s.goLocked(func() {
			current.retire()
			s.mu.Lock()
			defer s.mu.Unlock()
			s.retiring[key] = slices.DeleteFunc(s.retiring[key], func(c *openClient) bool { return c == current })
			if len(s.retiring[key]) == 0 {
				delete(s.retiring, key)
			}
		})
	}
	return client, fresh.users.Done, nil
}

func newClient(server config.MCPServer, cred credential) (*Client, error) {
	options := Options{URL: server.URL, Timeout: callTimeout}
	switch server.Auth {
	case config.MCPAuthKey:
		options.HeaderName = server.KeyHeader
		options.HeaderValue = server.KeyPrefix + cred.value
	case config.MCPAuthOAuth:
		if cred.authorize == nil {
			return nil, ErrReconnect
		}
		options.Authorize, options.Transport = cred.authorize, cred.transport
	}
	return New(options)
}

// Returns only once every call on the session, and on any session it replaced, has ended, so no
// request carries the old key afterwards.
func (s *Service) forget(principalID string, server config.MCPServer) {
	key := sessionKey{server.Name, principalID}
	s.mu.Lock()
	s.generations[key]++
	sessions := slices.Clone(s.retiring[key])
	if current := s.clients[key]; current != nil {
		sessions = append(sessions, current)
	}
	delete(s.clients, key)
	delete(s.lists, key)
	delete(s.problems, key)
	delete(s.unreadable, key)
	delete(s.suggestionsWarned, key)
	s.mu.Unlock()
	for _, session := range sessions {
		session.retire()
	}
	// Last, since a call that was still running may have stored names.
	s.mu.Lock()
	delete(s.names, key)
	s.mu.Unlock()
}

func (s *Service) markProblem(ctx context.Context, principalID string, server config.MCPServer) {
	if server.Auth != config.MCPAuthKey {
		return
	}
	s.mu.Lock()
	key := sessionKey{server.Name, principalID}
	known := s.problems[key]
	s.problems[key] = true
	s.mu.Unlock()
	if !known {
		s.logger.WarnContext(ctx, "mcp.key.refused", "principal_id", principalID, "server", server.Name)
	}
}

func (s *Service) clearProblem(principalID string, server config.MCPServer) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.problems, sessionKey{server.Name, principalID})
}

func (s *Service) hasProblem(key sessionKey) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.problems[key]
}

type State string

const (
	StateOff            State = "off"
	StateOn             State = "on"
	StateNeedsKey       State = "needs_key"
	StateNeedsConnect   State = "needs_connect"
	StateNeedsReconnect State = "needs_reconnect"
	StateProblem        State = "problem"
)

type ServerStatus struct {
	Name        string
	Title       string
	Description string
	Keyed       bool
	OAuth       bool
	Enabled     bool
	Key         KeyState
	Grant       GrantState
	Scopes      []string
	State       State
	// Remote names, as the catalog lists them.
	ReadTools  []string
	WriteTools []string
	// Tools the catalog does not list; zero until the server's own list was fetched.
	OtherReads        int
	OtherWrites       int
	SuggestionProject string
}

func (s *Service) Servers(ctx context.Context, principalID string) ([]ServerStatus, error) {
	var statuses []ServerStatus
	for _, p := range s.providers {
		if !p.server.Allows(principalID) {
			continue
		}
		status, err := s.status(ctx, principalID, p)
		if err != nil {
			return nil, err
		}
		statuses = append(statuses, status)
	}
	return statuses, nil
}

func (s *Service) Status(ctx context.Context, principalID, server string) (ServerStatus, error) {
	p, err := s.allowed(principalID, server)
	if err != nil {
		return ServerStatus{}, err
	}
	return s.status(ctx, principalID, p)
}

func (s *Service) status(ctx context.Context, principalID string, p *provider) (ServerStatus, error) {
	enabled, err := s.switches.Enabled(ctx, principalID, p.sw)
	if err != nil {
		return ServerStatus{}, err
	}
	var st standing
	if p.server.Auth == config.MCPAuthOAuth {
		_, st, err = s.grantStanding(ctx, principalID, p.server)
	} else {
		_, st, err = s.credentialFor(ctx, principalID, p.server)
	}
	if err != nil {
		return ServerStatus{}, err
	}
	status := ServerStatus{
		Name:        p.server.Name,
		Title:       p.server.Title,
		Description: p.server.Description,
		Keyed:       p.server.Auth == config.MCPAuthKey,
		OAuth:       p.server.Auth == config.MCPAuthOAuth,
		Enabled:     enabled,
		Key:         st.key,
		Grant:       st.grant,
		Scopes:      slices.Clone(st.scopes),
	}
	for _, tool := range p.server.Tools {
		if tool.Write {
			status.WriteTools = append(status.WriteTools, tool.Name)
		} else {
			status.ReadTools = append(status.ReadTools, tool.Name)
		}
	}
	for _, tool := range s.cachedList(listKey(principalID, p.server)) {
		switch {
		case tool.definition.DeferGroup == "":
		case tool.definition.Risk == tools.RiskWrite:
			status.OtherWrites++
		default:
			status.OtherReads++
		}
	}
	// The stored project shows without a listed mapping, which a restart drops until the next turn,
	// so the user can always see and clear where the weekly review proposes into.
	if p.server.Suggestions != nil && s.projects != nil {
		project, found, err := s.projects.LoadMCPProject(ctx, principalID, p.server.Name)
		if err != nil {
			return ServerStatus{}, err
		}
		if found {
			status.SuggestionProject = project.Name
		}
	}
	switch {
	case !enabled:
		status.State = StateOff
	case st.key == KeyMissing:
		status.State = StateNeedsKey
	case st.grant == GrantNotConnected:
		status.State = StateNeedsConnect
	case st.key == KeyStale, st.grant == GrantStale, st.grant == GrantReconnect, st.grant == GrantNeedsMoreAccess:
		status.State = StateNeedsReconnect
	case st.key == KeyRefused, st.grant == GrantRefused:
		status.State = StateProblem
	default:
		status.State = StateOn
	}
	return status, nil
}

func (s *Service) SetEnabled(ctx context.Context, principalID, server string, enabled bool) (ServerStatus, error) {
	p, err := s.allowed(principalID, server)
	if err != nil {
		return ServerStatus{}, err
	}
	if err := s.switches.SetEnabled(ctx, principalID, p.sw, enabled); err != nil {
		return ServerStatus{}, err
	}
	return s.status(ctx, principalID, p)
}

func (s *Service) allowed(principalID, server string) (*provider, error) {
	p, known := s.byName[server]
	if !known {
		return nil, ErrUnknownServer
	}
	if !p.server.Allows(principalID) {
		return nil, ErrNotAllowed
	}
	return p, nil
}

func (s *Service) keyed(principalID, server string) (*provider, error) {
	p, err := s.allowed(principalID, server)
	if err != nil {
		return nil, err
	}
	if p.server.Auth != config.MCPAuthKey {
		return nil, ErrNoKeyNeeded
	}
	return p, nil
}

// An absolute URL is never a key; it is more likely another service's sign-in address.
func ValidKey(server config.MCPServer, text string) bool {
	if strings.Contains(text, "://") {
		return false
	}
	length := 0
	for _, r := range text {
		length++
		if unicode.IsSpace(r) || unicode.IsControl(r) || r == utf8.RuneError {
			return false
		}
	}
	if length < minimumKeyLength || length > maximumKeyLength {
		return false
	}
	return server.KeyPattern == nil || server.KeyPattern.MatchString(text)
}

// A server without a key pattern matches nothing, since any token could be its key.
func (s *Service) MatchingKeyServers(principalID, text string) []string {
	var names []string
	for _, p := range s.providers {
		if p.server.Auth == config.MCPAuthKey && p.server.KeyPattern != nil && p.server.Allows(principalID) && ValidKey(p.server, text) {
			names = append(names, p.server.Name)
		}
	}
	return names
}

// A refused or unverified key changes nothing, and the previous key file is put back when the
// record cannot be saved. ErrSwitchUnchanged comes with the status, because the key is stored.
func (s *Service) Connect(ctx context.Context, principalID, server, key string) (ServerStatus, error) {
	p, err := s.keyed(principalID, server)
	if err != nil {
		return ServerStatus{}, err
	}
	if !ValidKey(p.server, key) {
		return ServerStatus{}, ErrInvalidKey
	}
	if err := s.verify(ctx, p.server, key); err != nil {
		switch {
		case errors.Is(err, ErrUnauthorized):
			s.logger.InfoContext(ctx, "mcp.connection.rejected", "principal_id", principalID, "server", server)
			return ServerStatus{}, ErrKeyRefused
		case ctx.Err() != nil:
			return ServerStatus{}, ctx.Err()
		default:
			s.logger.WarnContext(ctx, "mcp.connection.verify_failed", "principal_id", principalID, "server", server, "class", ClassOf(err))
			return ServerStatus{}, ErrKeyUnverified
		}
	}
	if err := s.dropLeftoverGrant(ctx, principalID, server); err != nil {
		return ServerStatus{}, err
	}
	name := IntegrationName(server)
	previous, hadPrevious, readErr := s.credentials.Read(principalID, name)
	if err := s.credentials.Write(principalID, name, key); err != nil {
		return ServerStatus{}, err
	}
	record := integration.Connection{
		PrincipalID:   principalID,
		Integration:   name,
		TokenKind:     integration.TokenKindPersonal,
		WorkspaceID:   p.server.Origin(),
		WorkspaceName: clip.Runes(p.server.Title, maximumTitleLen),
	}
	if err := s.repository.SaveIntegrationConnection(ctx, record); err != nil {
		if hadPrevious && readErr == nil {
			_ = s.credentials.Write(principalID, name, previous)
		} else {
			_, _ = s.credentials.Remove(principalID, name)
		}
		return ServerStatus{}, err
	}
	s.forget(principalID, p.server)
	s.logger.InfoContext(ctx, "mcp.connection.connected", "principal_id", principalID, "server", server)
	if err := s.switches.SetEnabled(ctx, principalID, p.sw, true); err != nil {
		s.logger.WarnContext(ctx, "mcp.connection.switch_failed", "principal_id", principalID, "server", server)
		status, _ := s.status(ctx, principalID, p)
		return status, ErrSwitchUnchanged
	}
	return s.status(ctx, principalID, p)
}

func (s *Service) verify(ctx context.Context, server config.MCPServer, key string) error {
	client, err := newClient(server, credential{value: key})
	if err != nil {
		return ErrInvalidOptions
	}
	verifyCtx, cancel := context.WithTimeout(ctx, verifyTimeout)
	defer cancel()
	defer func() {
		closeCtx, cancelClose := context.WithTimeout(context.WithoutCancel(ctx), closeTimeout)
		defer cancelClose()
		client.Close(closeCtx)
	}()
	if err := client.Initialize(verifyCtx); err != nil {
		return err
	}
	_, err = client.ListTools(verifyCtx)
	return err
}

// The session and the cached list go first, so nothing usable stays in memory even when a later
// step fails. It waits for calls in flight on the session to end.
func (s *Service) Disconnect(ctx context.Context, principalID, server string) (bool, error) {
	if p, known := s.byName[server]; !known || p.server.Auth == config.MCPAuthOAuth {
		disconnected, err := s.DisconnectOAuth(ctx, principalID, server)
		return disconnected.Removed, err
	}
	p, err := s.keyed(principalID, server)
	if err != nil {
		return false, err
	}
	s.forget(principalID, p.server)
	if err := s.dropLeftoverGrant(ctx, principalID, server); err != nil {
		return false, err
	}
	name := IntegrationName(server)
	removed, err := s.credentials.Remove(principalID, name)
	if err != nil {
		return false, err
	}
	deleted, err := s.repository.DeleteIntegrationConnection(ctx, principalID, name)
	if err != nil {
		return false, err
	}
	if err := s.clearProject(ctx, principalID, server); err != nil {
		return false, err
	}
	// A turn that read the key between the first forget and its removal may have opened a session.
	s.forget(principalID, p.server)
	s.mu.Lock()
	if s.intakes[principalID].server == server {
		delete(s.intakes, principalID)
	}
	s.mu.Unlock()
	if err := s.switches.SetEnabled(ctx, principalID, p.sw, false); err != nil {
		return false, err
	}
	if removed || deleted {
		s.logger.InfoContext(ctx, "mcp.connection.disconnected", "principal_id", principalID, "server", server)
	}
	return removed || deleted, nil
}

func (s *Service) BeginIntake(principalID, server string) (time.Time, error) {
	if _, err := s.keyed(principalID, server); err != nil {
		return time.Time{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	expires := s.now().Add(s.intakeLifetime)
	s.intakes[principalID] = pendingIntake{server: server, expires: expires}
	return expires, nil
}

func (s *Service) PendingIntake(principalID string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	pending, found := s.intakes[principalID]
	if !found || !s.now().Before(pending.expires) {
		return "", false
	}
	return pending.server, true
}

func (s *Service) CancelIntake(principalID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, found := s.intakes[principalID]
	delete(s.intakes, principalID)
	return found
}

type IntakeOutcome string

const (
	// The message is an ordinary one, also when an intake had expired and the message is not a key
	// for its server, or it expired longer ago than its lifetime.
	IntakeNone IntakeOutcome = "none"
	// A key pasted late, less than the intake's lifetime after it expired; nothing was sent and the
	// intake is ended.
	IntakeExpired IntakeOutcome = "expired"
	// The intake is ended and the message was sent nowhere.
	IntakeNotKey IntakeOutcome = "not_key"
	// The server stays off when its switch could not be turned on.
	IntakeConnected IntakeOutcome = "connected"
	// Nothing was stored and the intake stays pending until it expires, so a key pasted again is
	// still taken.
	IntakeRefused IntakeOutcome = "refused"
	// Nothing was stored and the intake stays pending until it expires.
	IntakeUnverified IntakeOutcome = "unverified"
	// The server accepted the key but storing it failed; the intake stays pending until it expires.
	IntakeFailed IntakeOutcome = "failed"
)

type IntakeResult struct {
	Outcome IntakeOutcome
	Server  string
	Status  ServerStatus
}

// On any outcome other than IntakeNone the caller deletes the message from the chat and never
// passes it on. The same message offered again, such as by a retried update, gets the same result.
func (s *Service) OfferMessage(ctx context.Context, principalID, text string) (IntakeResult, error) {
	mark := s.mark(principalID, text)
	s.mu.Lock()
	now := s.now()
	s.sweepConsumedLocked(now)
	pending, found := s.intakes[principalID]
	live := found && now.Before(pending.expires)
	if !live {
		for _, seen := range s.consumed[principalID] {
			if hmac.Equal([]byte(seen.mark), []byte(mark)) {
				s.mu.Unlock()
				return seen.result, nil
			}
		}
	}
	if found && !live {
		delete(s.intakes, principalID)
	}
	s.mu.Unlock()
	// An intake abandoned for longer than its lifetime takes nothing, however the message looks.
	if !found || !now.Before(pending.expires.Add(s.intakeLifetime)) {
		return IntakeResult{Outcome: IntakeNone}, nil
	}
	p, err := s.keyed(principalID, pending.server)
	valid := err == nil && ValidKey(p.server, text)
	result := IntakeResult{Server: pending.server}
	switch {
	case !live && valid:
		result.Outcome = IntakeExpired
		s.remember(principalID, mark, result)
		return result, nil
	case !live:
		return IntakeResult{Outcome: IntakeNone}, nil
	case !valid:
		s.endIntake(principalID, pending)
		result.Outcome = IntakeNotKey
		s.remember(principalID, mark, result)
		return result, nil
	}
	status, err := s.Connect(ctx, principalID, pending.server, text)
	switch {
	case err == nil, errors.Is(err, ErrSwitchUnchanged):
		s.endIntake(principalID, pending)
		result.Outcome, result.Status = IntakeConnected, status
		s.remember(principalID, mark, result)
		return result, nil
	case errors.Is(err, ErrKeyRefused):
		result.Outcome = IntakeRefused
		return result, nil
	case errors.Is(err, ErrKeyUnverified):
		result.Outcome = IntakeUnverified
		return result, nil
	default:
		result.Outcome = IntakeFailed
		return result, err
	}
}

// The text itself is never kept.
func (s *Service) mark(principalID, text string) string {
	mac := hmac.New(sha256.New, s.consumeSecret)
	mac.Write([]byte(principalID))
	mac.Write([]byte{0})
	mac.Write([]byte(text))
	return hex.EncodeToString(mac.Sum(nil))
}

// A result that leaves the intake pending needs no memory: the intake takes the message again.
func (s *Service) remember(principalID, mark string, result IntakeResult) {
	s.mu.Lock()
	defer s.mu.Unlock()
	kept := append(s.consumed[principalID], consumedMessage{mark: mark, at: s.now(), result: result})
	if len(kept) > consumedPerPrincipal {
		kept = slices.Clone(kept[len(kept)-consumedPerPrincipal:])
	}
	s.consumed[principalID] = kept
}

// The caller holds s.mu.
func (s *Service) sweepConsumedLocked(now time.Time) {
	for principalID, kept := range s.consumed {
		kept = slices.DeleteFunc(kept, func(seen consumedMessage) bool { return now.Sub(seen.at) >= s.intakeLifetime })
		if len(kept) == 0 {
			delete(s.consumed, principalID)
			continue
		}
		s.consumed[principalID] = kept
	}
}

func (s *Service) endIntake(principalID string, pending pendingIntake) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.intakes[principalID] == pending {
		delete(s.intakes, principalID)
	}
}
