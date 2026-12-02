package mcp_test

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vladar107/home-ai-assistant/internal/approval"
	"github.com/vladar107/home-ai-assistant/internal/config"
	"github.com/vladar107/home-ai-assistant/internal/connectors/mcp"
	"github.com/vladar107/home-ai-assistant/internal/connectors/mcp/oauth"
	"github.com/vladar107/home-ai-assistant/internal/httpretry"
	"github.com/vladar107/home-ai-assistant/internal/identity"
	"github.com/vladar107/home-ai-assistant/internal/integration"
	"github.com/vladar107/home-ai-assistant/internal/observability"
	agentruntime "github.com/vladar107/home-ai-assistant/internal/runtime"
	"github.com/vladar107/home-ai-assistant/internal/store/sqlite"
	"github.com/vladar107/home-ai-assistant/internal/testutil"
	"github.com/vladar107/home-ai-assistant/internal/testutil/mcpsim"
	"github.com/vladar107/home-ai-assistant/internal/testutil/oauthsim"
	"github.com/vladar107/home-ai-assistant/internal/tools"
)

var _ mcp.Telemetry = (*observability.Telemetry)(nil)

// flowMarker is in every value the injected randomness hands out, so the verifiers and states
// drawn from it can be searched for.
const flowMarker = "mcp-flow-marker"

// markedRandom hands out 32-byte blocks, each flowMarker and a count, and remembers each block as
// Begin encodes it: the verifiers and states it drew.
type markedRandom struct {
	mu    sync.Mutex
	count int
	ready []byte
	drawn []string
}

func (r *markedRandom) Read(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for len(r.ready) < len(p) {
		block := fmt.Appendf(nil, "%s-%016d", flowMarker, r.count)
		r.count++
		r.drawn = append(r.drawn, base64.RawURLEncoding.EncodeToString(block))
		r.ready = append(r.ready, block...)
	}
	n := copy(p, r.ready)
	r.ready = r.ready[n:]
	return n, nil
}

func (r *markedRandom) values() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.drawn)
}

type counted struct {
	kind, server, outcome string
}

// countingTelemetry records every count the service makes.
type countingTelemetry struct {
	mu     sync.Mutex
	counts []counted
}

func (c *countingTelemetry) add(kind, server, outcome string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.counts = append(c.counts, counted{kind, server, outcome})
}

func (c *countingTelemetry) RecordMCPOAuthConnect(_ context.Context, server, outcome string) {
	c.add("connect", server, outcome)
}

func (c *countingTelemetry) RecordMCPOAuthRefresh(_ context.Context, server, outcome string) {
	c.add("refresh", server, outcome)
}

func (c *countingTelemetry) RecordMCPOAuthStepUp(_ context.Context, server, outcome string) {
	c.add("step_up", server, outcome)
}

func (c *countingTelemetry) count(kind, outcome string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for _, entry := range c.counts {
		if entry.kind == kind && entry.server == oauthServer && entry.outcome == outcome {
			n++
		}
	}
	return n
}

func (c *countingTelemetry) labels() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return fmt.Sprint(c.counts)
}

// flowWorld is an oauth catalog entry whose MCP server and authorization server are reached by
// public-looking names, with a real store, credential root, switches and broker, and a service
// that connects by paste.
type flowWorld struct {
	t               *testing.T
	ctx             context.Context
	sim             *mcpsim.Simulator
	as              *oauthsim.Simulator
	simOAuth        mcpsim.OAuth
	server          config.MCPServer
	issuer          string
	clock           *clock
	store           *sqlite.Store
	switches        *integration.Switches
	credentials     *integration.Credentials
	credentialsRoot string
	logs            *lockedBuffer
	logger          *slog.Logger
	random          *markedRandom
	telemetry       *countingTelemetry
	grants          *failingGrants
	repository      *failingRepository
	service         *mcp.Service
	broker          *tools.Broker
	// writes builds an approval service with every rebuild, so write tools are offered and run.
	writes    bool
	approvals *approval.Service
}

// newFlowWorld builds the world with the authorization server known as issuerHost and the entry a
// dynamic one with the maximum read and write; the server's metadata names read only.
func newFlowWorld(t *testing.T, issuerHost string) *flowWorld {
	t.Helper()
	httpretry.WithoutWaits(t)
	w := &flowWorld{
		t: t, ctx: t.Context(), sim: mcpsim.NewTLS(t), as: oauthsim.New(t, oauthsim.WithTLS()),
		clock: &clock{now: time.Date(2026, time.December, 2, 9, 0, 0, 0, time.UTC)},
		logs:  &lockedBuffer{}, random: &markedRandom{}, telemetry: &countingTelemetry{},
	}
	w.logger = slog.New(slog.NewTextHandler(w.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	t.Cleanup(w.assertNothingLeaked)
	w.as.SetClock(w.clock.Now)
	w.moveIssuer(issuerHost)

	serverURL := rehost(t, w.sim.URL(), "mcp.example.com")
	w.server = config.MCPServer{
		Name: oauthServer, Title: "Board", Description: "A board.", URL: serverURL, Auth: config.MCPAuthOAuth,
		OAuth: &config.MCPOAuth{Issuer: w.issuer, Scopes: []string{"read", "write"}, Client: config.MCPOAuthClientDynamic},
		Tools: allow("forecast", "alerts"),
	}
	w.simOAuth = mcpsim.OAuth{
		Server: w.as, Resource: serverURL, AuthorizationServers: []string{w.issuer},
		ScopesSupported: []string{"read"}, ResourceMetadataURL: rehost(t, w.sim.PRMURL(), "mcp.example.com"),
	}
	w.sim.EnableOAuth(w.simOAuth)
	w.sim.SetTools(weatherTools(), 0)
	w.sim.SetResult("forecast", mcpsim.Result{Content: []mcpsim.Content{mcpsim.Text("Sunny")}})
	w.sim.SetResult("alerts", mcpsim.Result{Content: []mcpsim.Content{mcpsim.Text("No alerts")}})

	w.store = testutil.OpenStore(t, filepath.Join(t.TempDir(), "assistant.sqlite"))
	w.store.SetClock(w.clock.Now)
	t.Cleanup(func() { _ = w.store.Close() })
	w.grants = &failingGrants{MCPGrants: w.store}
	w.repository = &failingRepository{Repository: w.store}
	if err := w.store.BootstrapConfiguredPrincipals(w.ctx, []identity.ConfiguredPrincipal{
		{ID: "alice", DisplayName: "Alice", TelegramUserID: 101},
		{ID: "bob", DisplayName: "Bob", TelegramUserID: 102},
	}); err != nil {
		t.Fatal(err)
	}
	var err error
	if w.switches, err = integration.NewSwitches(w.store, w.logger); err != nil {
		t.Fatal(err)
	}
	w.credentialsRoot = filepath.Join(t.TempDir(), "integrations")
	if w.credentials, err = integration.NewCredentials(w.credentialsRoot); err != nil {
		t.Fatal(err)
	}
	w.rebuild(w.server)
	return w
}

// assertNothingLeaked fails when a token, a code, a verifier or a state reached a log line or a
// counter's labels.
func (w *flowWorld) assertNothingLeaked() {
	secrets := append([]string{oauthsim.Marker, flowMarker}, w.random.values()...)
	for _, captured := range []string{w.logs.String(), w.telemetry.labels()} {
		for _, secret := range secrets {
			if strings.Contains(captured, secret) {
				w.t.Errorf("%q leaked:\n%s", secret, captured)
			}
		}
	}
}

// moveIssuer publishes the authorization server's metadata under host, at its own port.
func (w *flowWorld) moveIssuer(host string) {
	w.issuer = rehost(w.t, w.as.Issuer(), host)
	w.as.EditMetadata(func(m *oauthsim.Metadata) {
		for _, field := range []*string{&m.Issuer, &m.AuthorizationEndpoint, &m.TokenEndpoint, &m.RevocationEndpoint, &m.RegistrationEndpoint} {
			if *field != "" {
				*field = rehost(w.t, *field, host)
			}
		}
	})
}

// rebuild replaces the service and broker over the same store, credentials, clock and logs, as a
// restart with this catalog does.
func (w *flowWorld) rebuild(servers ...config.MCPServer) {
	w.t.Helper()
	if w.service != nil {
		_ = w.service.Shutdown(context.Background())
	}
	cfg := mcp.Config{
		Servers: servers, Credentials: w.credentials, Repository: w.repository, Switches: w.switches,
		Logger: w.logger, Now: w.clock.Now,
		Grants: w.grants, Clients: w.store, ClientName: "Test assistant",
		OAuthClientID: rehost(w.t, w.as.ClientMetadataURL(), "auth.example.org"), OAuthRedirectURL: oauthsim.RedirectURL,
		Network: guardOptions(), Random: w.random, Projects: w.store,
	}
	if w.writes {
		w.approvals = newApprovals(w.t, w.store, w.switches, w.logger)
		cfg.Proposer = w.approvals
	}
	service, err := mcp.NewService(cfg)
	if err != nil {
		w.t.Fatal(err)
	}
	if w.writes {
		registerWrites(w.t, w.approvals, service)
	}
	service.SetTelemetry(w.telemetry)
	if err := service.Start(w.ctx); err != nil {
		w.t.Fatal(err)
	}
	w.t.Cleanup(func() { _ = service.Shutdown(context.Background()) })
	broker, err := tools.NewBroker(w.logger)
	if err != nil {
		w.t.Fatal(err)
	}
	broker.SetSwitches(w.switches)
	broker.SetTurnExposure(&exposure{})
	broker.SetScreener(&exposure{})
	for _, provider := range service.Providers() {
		if err := broker.Register(provider); err != nil {
			w.t.Fatal(err)
		}
	}
	w.service, w.broker = service, broker
}

func (w *flowWorld) begin(principalID string) string {
	w.t.Helper()
	link, err := w.service.BeginAuthorization(w.ctx, principalID, oauthServer)
	if err != nil {
		w.t.Fatalf("BeginAuthorization: %v", err)
	}
	return link
}

// browse plays the user's browser on the consent link and returns the address it ends on. The
// simulator knows itself only by its loopback address, so the link is opened there, and an iss
// naming that address is put back under the pinned issuer's name.
func (w *flowWorld) browse(link string) string {
	w.t.Helper()
	parsed, err := url.Parse(link)
	if err != nil {
		w.t.Fatal(err)
	}
	parsed.Host = net.JoinHostPort("127.0.0.1", parsed.Port())
	location, err := w.as.Visit(parsed.String())
	if err != nil {
		w.t.Fatal(err)
	}
	landed, err := url.Parse(location)
	if err != nil {
		w.t.Fatal(err)
	}
	if query := landed.Query(); query.Get("iss") == w.as.Issuer() {
		query.Set("iss", w.issuer)
		landed.RawQuery = query.Encode()
	}
	return landed.String()
}

func (w *flowWorld) paste(principalID, address string) mcp.PasteResult {
	w.t.Helper()
	result, err := w.service.CompletePaste(w.ctx, principalID, address)
	if err != nil {
		w.t.Fatalf("CompletePaste: %v", err)
	}
	return result
}

func (w *flowWorld) connect(principalID string) mcp.PasteResult {
	w.t.Helper()
	result := w.paste(principalID, w.browse(w.begin(principalID)))
	if result.Outcome != mcp.PasteConnected {
		w.t.Fatalf("connect of %s = %+v", principalID, result)
	}
	return result
}

func (w *flowWorld) held(principalID string) (integration.Grant, bool) {
	w.t.Helper()
	held, found, err := w.credentials.ReadGrant(principalID, mcp.IntegrationName(oauthServer))
	if err != nil {
		w.t.Fatal(err)
	}
	return held, found
}

func (w *flowWorld) row(principalID string) (integration.MCPGrant, bool) {
	w.t.Helper()
	grant, found, err := w.store.LoadMCPGrant(w.ctx, principalID, oauthServer)
	if err != nil {
		w.t.Fatal(err)
	}
	return grant, found
}

func (w *flowWorld) status(principalID string) mcp.ServerStatus {
	w.t.Helper()
	status, err := w.service.Status(w.ctx, principalID, oauthServer)
	if err != nil {
		w.t.Fatal(err)
	}
	return status
}

func (w *flowWorld) turn(principalID string) agentruntime.ToolSet {
	w.t.Helper()
	set, err := w.broker.ToolsFor(w.ctx, principalID)
	if err != nil {
		w.t.Fatal(err)
	}
	mcp.WaitForRefreshes(w.service)
	return set
}

// call runs the tool through the broker as a turn does.
func (w *flowWorld) call(principalID, tool string) agentruntime.ToolResult {
	w.t.Helper()
	set := w.turn(principalID)
	if set.Executor == nil {
		w.t.Fatalf("no tools offered to %s", principalID)
	}
	result, err := set.Executor.Execute(w.ctx, agentruntime.ToolCall{ID: "call-1", Name: "mcp_board_" + tool, Arguments: []byte(`{}`)})
	if err != nil {
		w.t.Fatal(err)
	}
	mcp.WaitForRefreshes(w.service)
	return result
}

// execute runs the tool straight on the provider, as Execute does when a turn offered it earlier.
func (w *flowWorld) execute(principalID, tool string) tools.Result {
	w.t.Helper()
	for _, provider := range w.service.Providers() {
		if switched, ok := provider.(integration.Switched); !ok || switched.Switch().Integration != mcp.IntegrationName(oauthServer) {
			continue
		}
		result, err := provider.Execute(w.ctx, principalID, tools.Call{Name: "mcp_board_" + tool, Arguments: []byte(`{}`)})
		if err != nil {
			w.t.Fatal(err)
		}
		return result
	}
	w.t.Fatal("no provider for the board")
	return tools.Result{}
}

// bearers are the bearer tokens the MCP server received, in order.
func (w *flowWorld) bearers() []string {
	var tokens []string
	for _, request := range w.sim.Requests() {
		if token, found := strings.CutPrefix(request.Header.Get("Authorization"), "Bearer "); found {
			tokens = append(tokens, token)
		}
	}
	return tokens
}

func (w *flowWorld) lastCallBearer() string {
	w.t.Helper()
	calls := w.sim.RequestsFor("tools/call")
	if len(calls) == 0 {
		w.t.Fatal("no tools/call reached the server")
	}
	return strings.TrimPrefix(calls[len(calls)-1].Header.Get("Authorization"), "Bearer ")
}

func (w *flowWorld) enabled(principalID string) bool {
	w.t.Helper()
	enabled, err := w.switches.Enabled(w.ctx, principalID, integration.Switch{Integration: mcp.IntegrationName(oauthServer)})
	if err != nil {
		w.t.Fatal(err)
	}
	return enabled
}

func TestOAuthConnectByPasteKeepsEachPrincipalsTokenApart(t *testing.T) {
	w := newFlowWorld(t, "auth.example.org")

	alice := w.connect("alice")
	if alice.Title != "Board" || !slices.Equal(alice.Scopes, []string{"read"}) || alice.Status.State != mcp.StateOn ||
		alice.Status.Grant != mcp.GrantConnected || !alice.Status.OAuth || !slices.Equal(alice.Status.Scopes, []string{"read"}) {
		t.Fatalf("alice's connect = %+v", alice)
	}
	if got := len(w.as.Registrations()); got != 1 {
		t.Fatalf("%d registrations after the first connect", got)
	}
	w.connect("bob")
	if got := len(w.as.Registrations()); got != 1 {
		t.Fatalf("the second principal registered again: %d registrations", got)
	}

	row, _ := w.row("alice")
	bobRow, _ := w.row("bob")
	if row.Resource != w.server.URL || row.Issuer != w.issuer || row.ClientID != w.as.Registrations()[0].ClientID ||
		row.ClientAuthMethod != "none" || !slices.Equal(row.Scopes, []string{"read"}) || row.State != integration.MCPGrantActive ||
		row.TokenEndpoint != w.issuer+oauthsim.TokenPath || row.RevocationEndpoint != w.issuer+oauthsim.RevocationPath ||
		row.PrivateNetwork || len(row.AllowedOrigins) != 0 {
		t.Fatalf("alice's grant row %+v", row)
	}
	if bobRow.ClientID != row.ClientID {
		t.Fatalf("bob's grant has client %q, alice's %q", bobRow.ClientID, row.ClientID)
	}

	aliceHeld, _ := w.held("alice")
	bobHeld, _ := w.held("bob")
	if aliceHeld.AccessToken == bobHeld.AccessToken || aliceHeld.RefreshToken == "" {
		t.Fatal("the principals hold the same token, or no refresh token was kept")
	}
	if got := w.call("alice", "forecast"); got.IsError || !strings.Contains(got.Text, "Sunny") {
		t.Fatalf("alice's call = %+v", got)
	}
	if w.lastCallBearer() != aliceHeld.AccessToken {
		t.Fatal("alice's call did not carry alice's token")
	}
	if got := w.call("bob", "forecast"); got.IsError {
		t.Fatalf("bob's call = %+v", got)
	}
	if w.lastCallBearer() != bobHeld.AccessToken {
		t.Fatal("bob's call did not carry bob's token")
	}
	for _, bearer := range w.bearers() {
		if bearer != aliceHeld.AccessToken && bearer != bobHeld.AccessToken {
			t.Fatal("a request carried a token neither principal holds")
		}
	}
	if w.telemetry.count("connect", "link_sent") != 2 || w.telemetry.count("connect", "connected") != 2 {
		t.Fatalf("connect counts %s", w.telemetry.labels())
	}
}

func TestOAuthHostileDiscoveryIsRefusedBeforeAnyLink(t *testing.T) {
	cases := []struct {
		name       string
		issuerHost string
		setup      func(*flowWorld)
		want       error
	}{
		{"another issuer", "auth.example.org", func(w *flowWorld) {
			w.simOAuth.AuthorizationServers = []string{oauthsim.WrongIssuer}
			w.sim.EnableOAuth(w.simOAuth)
		}, oauth.ErrIssuerMismatch},
		{"no PKCE", "auth.example.org", func(w *flowWorld) {
			w.as.EditMetadata(func(m *oauthsim.Metadata) { m.CodeChallengeMethodsSupported = nil })
		}, oauth.ErrPKCEUnsupported},
		{"a private address the entry is not allowed", "home.example.com", nil, oauth.ErrAddressRefused},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			w := newFlowWorld(t, c.issuerHost)
			if c.setup != nil {
				c.setup(w)
			}
			link, err := w.service.BeginAuthorization(w.ctx, "alice", oauthServer)
			if !errors.Is(err, c.want) || link != "" {
				t.Fatalf("BeginAuthorization = %q, %v; want %v", link, err, c.want)
			}
			if len(w.as.RequestsTo(oauthsim.AuthorizePath)) != 0 || len(w.as.Registrations()) != 0 || len(w.as.TokenRequests()) != 0 {
				t.Fatal("the authorization server was used after discovery failed")
			}
			if got := w.paste("alice", oauthsim.RedirectURL+"?code=x&state=y"); got.Outcome != mcp.PasteNone {
				t.Fatalf("a paste after the refusal = %+v", got)
			}
			if w.telemetry.count("connect", oauth.ClassOf(c.want)) != 1 {
				t.Fatalf("connect counts %s", w.telemetry.labels())
			}
		})
	}
}

func TestOAuthPasteCompletesOnlyThePastersOwnAuthorization(t *testing.T) {
	w := newFlowWorld(t, "auth.example.org")

	first := w.browse(w.begin("alice"))
	if got := w.paste("bob", first); got.Outcome != mcp.PasteNone {
		t.Fatalf("bob's paste of alice's address with nothing pending = %+v", got)
	}
	bobAddress := w.browse(w.begin("bob"))
	if got := w.paste("bob", first); got.Outcome != mcp.PasteUnmatched {
		t.Fatalf("bob's paste of alice's address = %+v", got)
	}

	second := w.browse(w.begin("alice"))
	if got := w.paste("alice", first); got.Outcome != mcp.PasteUnmatched || got.Server != oauthServer {
		t.Fatalf("alice's paste of her replaced authorization = %+v", got)
	}
	if got := w.paste("alice", "see "+second); got.Outcome != mcp.PasteMalformed {
		t.Fatalf("a paste with text around the address = %+v", got)
	}
	stateless, err := url.Parse(second)
	if err != nil {
		t.Fatal(err)
	}
	query := stateless.Query()
	query.Del("state")
	stateless.RawQuery = query.Encode()
	for _, incomplete := range []string{stateless.String(), oauthsim.RedirectURL} {
		if got := w.paste("alice", incomplete); got.Outcome != mcp.PasteMalformed {
			t.Fatalf("a paste without a state = %+v", got)
		}
	}
	if len(w.as.TokenRequests()) != 0 {
		t.Fatal("a code was exchanged before a matching paste")
	}
	if got := w.paste("alice", "  "+second+"\n"); got.Outcome != mcp.PasteConnected {
		t.Fatalf("alice's matching paste = %+v", got)
	}
	if got := w.paste("alice", second); got.Outcome != mcp.PasteNone {
		t.Fatalf("a repeated paste = %+v", got)
	}
	if got := len(w.as.TokenRequests()); got != 1 {
		t.Fatalf("%d token requests; a repeated paste exchanged again", got)
	}
	if got := w.paste("bob", bobAddress); got.Outcome != mcp.PasteConnected {
		t.Fatalf("bob's own paste after the mismatches = %+v", got)
	}
	if w.telemetry.count("connect", oauth.ClassStateUnmatched) != 2 {
		t.Fatalf("connect counts %s", w.telemetry.labels())
	}
}

func TestOAuthDeniedConsentAndAnExpiredLinkStoreNothing(t *testing.T) {
	w := newFlowWorld(t, "auth.example.org")

	w.as.SetDenied(true)
	if got := w.paste("alice", w.browse(w.begin("alice"))); got.Outcome != mcp.PasteDenied || got.Title != "Board" {
		t.Fatalf("a denied consent = %+v", got)
	}
	w.as.SetDenied(false)
	address := w.browse(w.begin("alice"))
	w.clock.Advance(10 * time.Minute)
	if got := w.paste("alice", address); got.Outcome != mcp.PasteExpired {
		t.Fatalf("a paste after ten minutes = %+v", got)
	}
	if got := w.paste("alice", address); got.Outcome != mcp.PasteNone {
		t.Fatalf("a paste after the expired one = %+v", got)
	}
	if _, found := w.row("alice"); found || len(w.as.TokenRequests()) != 0 {
		t.Fatal("a grant was stored or a code exchanged")
	}
	if status := w.status("alice"); status.Grant != mcp.GrantNotConnected || status.State != mcp.StateOff {
		t.Fatalf("status %+v", status)
	}
	if w.telemetry.count("connect", "denied") != 1 || w.telemetry.count("connect", "expired") != 1 {
		t.Fatalf("connect counts %s", w.telemetry.labels())
	}
}

func TestOAuthStaleGrantIsNotSentAndIsRevokedOnItsRecordedTerms(t *testing.T) {
	w := newFlowWorld(t, "home.example.com")
	w.server.OAuth.PrivateNetwork = true
	w.rebuild(w.server)
	w.connect("alice")
	row, _ := w.row("alice")
	if !row.PrivateNetwork || len(row.AllowedOrigins) != 2 || !strings.HasPrefix(w.issuer, row.AllowedOrigins[1]) {
		t.Fatalf("the grant recorded allowance %v %v", row.PrivateNetwork, row.AllowedOrigins)
	}
	held, _ := w.held("alice")
	sent := len(w.sim.Requests())

	moved := w.server
	moved.URL += "?moved=1"
	w.rebuild(moved)
	if status := w.status("alice"); status.Grant != mcp.GrantStale || status.State != mcp.StateNeedsReconnect {
		t.Fatalf("status after the URL changed %+v", status)
	}
	if set := w.turn("alice"); len(set.Definitions) != 0 {
		t.Fatalf("a stale grant offered %v", names(set))
	}
	if got := w.execute("alice", "forecast"); !got.IsError || !strings.Contains(got.Text, "sign-in changed") {
		t.Fatalf("a call with a stale grant = %+v", got)
	}

	reissued := *w.server.OAuth
	reissued.Issuer = rehost(t, w.as.OnOtherPort(w.as.Issuer()), "auth.example.org")
	reissued.PrivateNetwork = false
	elsewhere := w.server
	elsewhere.OAuth = &reissued
	w.rebuild(elsewhere)
	if status := w.status("alice"); status.Grant != mcp.GrantStale {
		t.Fatalf("status after the issuer changed %+v", status)
	}
	if got := w.execute("alice", "forecast"); !got.IsError {
		t.Fatalf("a call with a stale grant = %+v", got)
	}
	if len(w.sim.Requests()) != sent {
		t.Fatal("a stale grant reached the MCP server")
	}

	disconnected, err := w.service.DisconnectOAuth(w.ctx, "alice", oauthServer)
	if err != nil || !disconnected.Removed || disconnected.Revocation != mcp.RevocationRevoked {
		t.Fatalf("DisconnectOAuth = %+v, %v", disconnected, err)
	}
	revocations := w.as.Revocations()
	if len(revocations) != 1 || revocations[0].Token != held.RefreshToken || !revocations[0].Known || revocations[0].TokenTypeHint != oauth.HintRefreshToken {
		t.Fatalf("revocations %d", len(revocations))
	}
	for _, request := range w.as.RequestsTo(oauthsim.RevocationPath) {
		if request.OtherPort {
			t.Fatal("the stale grant was revoked at the new issuer")
		}
	}
}

func TestOAuthKeySwitchNeverSendsTheOldSecret(t *testing.T) {
	w := newFlowWorld(t, "auth.example.org")
	name := mcp.IntegrationName(oauthServer)
	if err := w.credentials.Write("alice", name, aliceKey); err != nil {
		t.Fatal(err)
	}
	if err := w.store.SaveIntegrationConnection(w.ctx, integration.Connection{
		PrincipalID: "alice", Integration: name, TokenKind: integration.TokenKindPersonal, WorkspaceID: w.server.Origin(), WorkspaceName: "Board",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.service.SetEnabled(w.ctx, "alice", oauthServer, true); err != nil {
		t.Fatal(err)
	}

	if status := w.status("alice"); status.Grant != mcp.GrantReconnect || status.State != mcp.StateNeedsReconnect {
		t.Fatalf("an oauth entry over a key = %+v", status)
	}
	if set := w.turn("alice"); len(set.Definitions) != 0 {
		t.Fatalf("a key was offered as a grant: %v", names(set))
	}
	if got := w.execute("alice", "forecast"); !got.IsError || !strings.Contains(got.Text, "lapsed") {
		t.Fatalf("a call over a key = %+v", got)
	}
	if len(w.sim.Requests()) != 0 {
		t.Fatal("the key reached the MCP server")
	}

	w.connect("alice")
	if got := w.call("alice", "forecast"); got.IsError {
		t.Fatalf("a call after connecting = %+v", got)
	}
	held, _ := w.held("alice")
	sent := len(w.sim.Requests())

	keyed := w.server
	keyed.Auth, keyed.OAuth, keyed.KeyHeader, keyed.KeyPrefix = config.MCPAuthKey, nil, "Authorization", "Bearer "
	w.rebuild(keyed)
	if status := w.status("alice"); status.Key != mcp.KeyMissing || status.State != mcp.StateNeedsKey {
		t.Fatalf("a key entry over a grant = %+v", status)
	}
	if set := w.turn("alice"); len(set.Definitions) != 0 {
		t.Fatalf("a grant was offered as a key: %v", names(set))
	}
	if got := w.execute("alice", "forecast"); !got.IsError {
		t.Fatalf("a call over a grant = %+v", got)
	}
	if len(w.sim.Requests()) != sent {
		t.Fatal("the grant's token reached the server as a key")
	}
	for _, bearer := range w.bearers() {
		if bearer == aliceKey {
			t.Fatal("the key was sent")
		}
		if bearer != held.AccessToken {
			t.Fatal("a request carried a token other than the grant's")
		}
	}
}

func TestOAuthDisconnectRemovesTheGrantAndRevokesIt(t *testing.T) {
	w := newFlowWorld(t, "auth.example.org")
	w.connect("alice")
	if got := w.call("alice", "forecast"); got.IsError {
		t.Fatalf("call = %+v", got)
	}
	held, _ := w.held("alice")

	removed, err := w.service.Disconnect(w.ctx, "alice", oauthServer)
	if err != nil || !removed {
		t.Fatalf("Disconnect = %v, %v", removed, err)
	}
	if _, found := w.row("alice"); found {
		t.Fatal("the grant row is still there")
	}
	if _, found := w.held("alice"); found {
		t.Fatal("the credential record is still there")
	}
	if _, bound, err := w.store.LoadIntegrationConnection(w.ctx, "alice", mcp.IntegrationName(oauthServer)); err != nil || bound {
		t.Fatalf("the connection record = %v, %v", bound, err)
	}
	if w.enabled("alice") {
		t.Fatal("the server is still on")
	}
	if revocations := w.as.Revocations(); len(revocations) != 1 || revocations[0].Token != held.RefreshToken || w.as.RefreshTokenLive(held.RefreshToken) {
		t.Fatal("the refresh token was not revoked")
	}
	if status := w.status("alice"); status.Grant != mcp.GrantNotConnected {
		t.Fatalf("status after disconnect %+v", status)
	}

	address := w.browse(w.begin("alice"))
	if _, err := w.service.DisconnectOAuth(w.ctx, "alice", oauthServer); err != nil {
		t.Fatal(err)
	}
	if got := w.paste("alice", address); got.Outcome != mcp.PasteNone {
		t.Fatalf("a paste after disconnecting = %+v", got)
	}

	w.as.EditMetadata(func(m *oauthsim.Metadata) { m.RevocationEndpoint = "" })
	w.connect("bob")
	disconnected, err := w.service.DisconnectOAuth(w.ctx, "bob", oauthServer)
	if err != nil || !disconnected.Removed || disconnected.Revocation != mcp.RevocationUnsupported {
		t.Fatalf("DisconnectOAuth without a revocation endpoint = %+v, %v", disconnected, err)
	}
	if len(w.as.Revocations()) != 1 {
		t.Fatal("a revocation was sent without a recorded endpoint")
	}
}

func TestOAuthDisconnectRevokesBeforeAStepThatFails(t *testing.T) {
	w := newFlowWorld(t, "auth.example.org")
	w.connect("alice")
	held, _ := w.held("alice")

	w.repository.failDelete.Store(true)
	if _, err := w.service.DisconnectOAuth(w.ctx, "alice", oauthServer); err == nil {
		t.Fatal("DisconnectOAuth hid the failed removal of the connection record")
	}
	if _, found := w.row("alice"); found {
		t.Fatal("the grant row is still there")
	}
	if revocations := w.as.Revocations(); len(revocations) != 1 || revocations[0].Token != held.RefreshToken || w.as.RefreshTokenLive(held.RefreshToken) {
		t.Fatal("the removed grant was not revoked")
	}
}

func TestOAuthDisconnectRevokesAGrantWhoseRecordCannotBeRemoved(t *testing.T) {
	w := newFlowWorld(t, "auth.example.org")
	w.connect("alice")
	held, _ := w.held("alice")
	records, err := filepath.Glob(filepath.Join(w.credentialsRoot, "*", mcp.IntegrationName(oauthServer)+".json"))
	if err != nil || len(records) != 1 {
		t.Fatalf("credential records %v, %v", records, err)
	}
	directory := filepath.Dir(records[0])
	if err := os.Chmod(directory, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(directory, 0o700) })

	if _, err := w.service.DisconnectOAuth(w.ctx, "alice", oauthServer); err == nil {
		t.Fatal("DisconnectOAuth hid the failed removal of the credential record")
	}
	if _, found := w.row("alice"); found {
		t.Fatal("the grant row is still there")
	}
	if revocations := w.as.Revocations(); len(revocations) != 1 || revocations[0].Token != held.RefreshToken || w.as.RefreshTokenLive(held.RefreshToken) {
		t.Fatal("the grant whose record could not be removed was not revoked")
	}
}

func TestOAuthOrphanGrantIsRevokedWithTheCAFileRecordedAtConnect(t *testing.T) {
	w := newFlowWorld(t, "auth.example.org")
	caFile := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(caFile, oauthsim.CertificateAuthorityPEM(), 0o600); err != nil {
		t.Fatal(err)
	}
	settings := *w.server.OAuth
	settings.CAFile = caFile
	entry := w.server
	entry.OAuth = &settings
	w.rebuild(entry)
	w.connect("alice")
	w.connect("bob")
	if row, _ := w.row("alice"); row.CAFile != caFile {
		t.Fatalf("the grant recorded the CA file %q", row.CAFile)
	}

	w.rebuild()
	if disconnected, err := w.service.DisconnectOAuth(w.ctx, "alice", oauthServer); err != nil || disconnected.Revocation != mcp.RevocationRevoked {
		t.Fatalf("DisconnectOAuth of the orphan = %+v, %v", disconnected, err)
	}
	if err := os.Remove(caFile); err != nil {
		t.Fatal(err)
	}
	if disconnected, err := w.service.DisconnectOAuth(w.ctx, "bob", oauthServer); err != nil || !disconnected.Removed || disconnected.Revocation != mcp.RevocationFailed {
		t.Fatalf("DisconnectOAuth of an orphan whose recorded CA file is gone = %+v, %v", disconnected, err)
	}
	if revocations := w.as.Revocations(); len(revocations) != 1 {
		t.Fatalf("%d revocations, want alice's alone", len(revocations))
	}
}

func TestOAuthOrphanGrantsAreListedAndCanBeDisconnected(t *testing.T) {
	w := newFlowWorld(t, "auth.example.org")
	w.connect("alice")
	held, _ := w.held("alice")

	w.rebuild()
	orphans, err := w.service.OrphanGrants(w.ctx, "alice")
	if err != nil || len(orphans) != 1 || orphans[0].Server != oauthServer || !slices.Equal(orphans[0].Scopes, []string{"read"}) {
		t.Fatalf("OrphanGrants = %+v, %v", orphans, err)
	}
	if others, _ := w.service.OrphanGrants(w.ctx, "bob"); len(others) != 0 {
		t.Fatalf("bob sees alice's orphan: %+v", others)
	}
	if servers, _ := w.service.Servers(w.ctx, "alice"); len(servers) != 0 {
		t.Fatalf("Servers lists the removed server: %+v", servers)
	}
	if _, err := w.service.Disconnect(w.ctx, "bob", oauthServer); !errors.Is(err, mcp.ErrUnknownServer) {
		t.Fatalf("bob's Disconnect of alice's orphan = %v", err)
	}

	disconnected, err := w.service.DisconnectOAuth(w.ctx, "alice", oauthServer)
	if err != nil || !disconnected.Removed || disconnected.Revocation != mcp.RevocationRevoked {
		t.Fatalf("DisconnectOAuth of the orphan = %+v, %v", disconnected, err)
	}
	if revocations := w.as.Revocations(); len(revocations) != 1 || revocations[0].Token != held.RefreshToken || !revocations[0].Known {
		t.Fatal("the orphan was not revoked")
	}
	if _, found := w.held("alice"); found {
		t.Fatal("the orphan's credential record is still there")
	}
	if orphans, _ := w.service.OrphanGrants(w.ctx, "alice"); len(orphans) != 0 {
		t.Fatalf("orphans after disconnecting %+v", orphans)
	}
}

func TestOAuthDroppedRegistrationFailsThatConnectAndTheNextRegistersAnew(t *testing.T) {
	w := newFlowWorld(t, "auth.example.org")
	w.connect("alice")
	first, _ := w.row("alice")

	address := w.browse(w.begin("alice"))
	w.as.FailNextTokens(oauthsim.FaultInvalidClient)
	if got := w.paste("alice", address); got.Outcome != mcp.PasteFailed || got.Class != oauth.ClassInvalidClient {
		t.Fatalf("a connect the token endpoint refused the client of = %+v", got)
	}
	if _, found, err := w.store.LoadMCPClient(w.ctx, w.issuer, oauthsim.RedirectURL); err != nil || found {
		t.Fatalf("the registration is still stored: %v %v", found, err)
	}
	if kept, found := w.row("alice"); !found || kept.ClientID != first.ClientID || kept.State != integration.MCPGrantActive {
		t.Fatalf("the earlier grant changed: %+v", kept)
	}

	w.connect("alice")
	if got := len(w.as.Registrations()); got != 2 {
		t.Fatalf("%d registrations; the next connect did not register anew", got)
	}
	if again, _ := w.row("alice"); again.ClientID == first.ClientID {
		t.Fatal("the new grant kept the dropped client")
	}
	if w.telemetry.count("connect", oauth.ClassInvalidClient) != 1 {
		t.Fatalf("connect counts %s", w.telemetry.labels())
	}
}

func TestOAuthCountersAndReconnectScopes(t *testing.T) {
	w := newFlowWorld(t, "auth.example.org")
	w.connect("alice")
	if got := w.call("alice", "forecast"); got.IsError {
		t.Fatalf("call = %+v", got)
	}

	w.as.ExpireAccessTokens()
	if got := w.call("alice", "forecast"); got.IsError {
		t.Fatalf("a call after the token expired = %+v", got)
	}
	if w.telemetry.count("refresh", "succeeded") != 1 {
		t.Fatalf("refresh counts %s", w.telemetry.labels())
	}

	w.sim.RequireScopes("alerts", "write")
	if got := w.call("alice", "alerts"); !got.IsError {
		t.Fatalf("a call needing more access = %+v", got)
	}
	if w.telemetry.count("step_up", oauth.ClassNeedsMoreAccess) != 1 {
		t.Fatalf("step-up counts %s", w.telemetry.labels())
	}
	if status := w.status("alice"); status.Grant != mcp.GrantNeedsMoreAccess || status.State != mcp.StateNeedsReconnect {
		t.Fatalf("status after a step-up %+v", status)
	}
	link, err := url.Parse(w.begin("alice"))
	if err != nil {
		t.Fatal(err)
	}
	if got := link.Query().Get("scope"); got != "read write" {
		t.Fatalf("the reconnect asks for %q", got)
	}

	w.as.ExpireAccessTokens()
	w.as.FailNextTokens(oauthsim.FaultInvalidGrant)
	if got := w.call("alice", "forecast"); !got.IsError {
		t.Fatalf("a call after the grant was refused = %+v", got)
	}
	if w.telemetry.count("refresh", oauth.ClassInvalidGrant) != 1 {
		t.Fatalf("refresh counts %s", w.telemetry.labels())
	}
	if status := w.status("alice"); status.Grant != mcp.GrantReconnect {
		t.Fatalf("status after invalid_grant %+v", status)
	}
}

func TestOAuthClientMetadataSelfCheckPassesOncePerProcess(t *testing.T) {
	w := newFlowWorld(t, "auth.example.org")
	w.server.OAuth.Client = config.MCPOAuthClientMetadataDocument
	w.rebuild(w.server)
	fetches := func() int { return len(w.as.RequestsTo(oauthsim.ClientMetadataPath)) }

	if _, err := w.service.BeginAuthorization(w.ctx, "alice", oauthServer); !errors.Is(err, oauth.ErrCIMDMismatch) {
		t.Fatalf("a mismatched document = %v", err)
	}
	if _, err := w.service.BeginAuthorization(w.ctx, "alice", oauthServer); !errors.Is(err, oauth.ErrCIMDMismatch) || fetches() != 2 {
		t.Fatalf("a failed self-check was remembered: %v, %d fetches", err, fetches())
	}
	clientID := rehost(t, w.as.ClientMetadataURL(), "auth.example.org")
	w.as.SetClientMetadata(oauthsim.ClientMetadata{ClientID: clientID, RedirectURIs: []string{oauthsim.RedirectURL}})
	link, err := url.Parse(w.begin("alice"))
	if err != nil {
		t.Fatal(err)
	}
	if link.Query().Get("client_id") != clientID {
		t.Fatal("the link does not name the published client")
	}
	w.begin("bob")
	if fetches() != 3 {
		t.Fatalf("%d fetches; a passed self-check ran again", fetches())
	}
}
