package mcp_test

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vladar107/home-ai-assistant/internal/config"
	"github.com/vladar107/home-ai-assistant/internal/connectors/mcp"
	"github.com/vladar107/home-ai-assistant/internal/connectors/mcp/oauth"
	"github.com/vladar107/home-ai-assistant/internal/httpretry"
	"github.com/vladar107/home-ai-assistant/internal/identity"
	"github.com/vladar107/home-ai-assistant/internal/integration"
	"github.com/vladar107/home-ai-assistant/internal/netguard"
	"github.com/vladar107/home-ai-assistant/internal/store/sqlite"
	"github.com/vladar107/home-ai-assistant/internal/testutil"
	"github.com/vladar107/home-ai-assistant/internal/testutil/mcpsim"
	"github.com/vladar107/home-ai-assistant/internal/testutil/oauthsim"
	"github.com/vladar107/home-ai-assistant/internal/tools"
)

const (
	oauthPrincipal = "alice"
	oauthServer    = "board"
)

// oauthNames is what the injected resolver answers; the guard vets these addresses, and the dialer
// then routes every approved connection to the loopback simulator on the requested port.
var oauthNames = map[string][]netip.Addr{
	"mcp.example.com":  {netip.MustParseAddr("93.184.215.14")},
	"auth.example.org": {netip.MustParseAddr("93.184.215.15")},
	"home.example.com": {netip.MustParseAddr("10.0.0.7")},
}

type oauthResolver struct{}

func (oauthResolver) LookupNetIP(_ context.Context, _, host string) ([]netip.Addr, error) {
	addresses, found := oauthNames[strings.ToLower(host)]
	if !found {
		return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
	}
	return addresses, nil
}

func dialLoopback(ctx context.Context, network, address string) (net.Conn, error) {
	_, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	var dialer net.Dialer
	return dialer.DialContext(ctx, network, net.JoinHostPort("127.0.0.1", port))
}

func guardOptions() netguard.Options {
	return netguard.Options{Resolver: oauthResolver{}, Dial: dialLoopback, ExtraRoots: oauthsim.CertificateAuthorityPEM()}
}

func rehost(t *testing.T, raw, host string) string {
	t.Helper()
	parsed, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	parsed.Host = net.JoinHostPort(host, parsed.Port())
	return parsed.String()
}

// oauthWorld is alice's grant for an oauth server: the MCP server and its authorization server
// reached through the entry's guard by public-looking names, the grant row in a real store and
// the tokens in a credential record.
type oauthWorld struct {
	t           *testing.T
	sim         *mcpsim.Simulator
	as          *oauthsim.Simulator
	server      config.MCPServer
	clock       *clock
	dbPath      string
	store       *sqlite.Store
	credentials *integration.Credentials
	refreshers  *oauth.Refreshers
	logs        *lockedBuffer
	logger      *slog.Logger
	transport   http.RoundTripper
	source      *oauth.TokenSource
	issued      oauthsim.Tokens
}

func newOAuthWorld(t *testing.T) *oauthWorld {
	t.Helper()
	httpretry.WithoutWaits(t)
	w := &oauthWorld{
		t: t, sim: mcpsim.NewTLS(t), as: oauthsim.New(t, oauthsim.WithTLS()),
		clock: &clock{now: time.Date(2026, time.December, 1, 9, 0, 0, 0, time.UTC)}, refreshers: oauth.NewRefreshers(), logs: &lockedBuffer{},
	}
	w.logger = slog.New(slog.NewTextHandler(w.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	t.Cleanup(func() {
		if text := w.logs.String(); strings.Contains(text, oauthsim.Marker) {
			t.Errorf("a token reached the logs:\n%s", text)
		}
	})
	w.as.SetClock(w.clock.Now)
	issuer := rehost(t, w.as.Issuer(), "auth.example.org")
	w.server = config.MCPServer{
		Name: oauthServer, Title: "Board", URL: rehost(t, w.sim.URL(), "mcp.example.com"), Auth: config.MCPAuthOAuth,
		OAuth: &config.MCPOAuth{Issuer: issuer, Scopes: []string{"read", "write"}, Client: config.MCPOAuthClientDynamic},
		Tools: []config.MCPTool{{Name: "forecast"}, {Name: "alerts"}},
	}
	w.sim.EnableOAuth(mcpsim.OAuth{Server: w.as, Resource: w.server.URL})
	w.sim.SetTools(weatherTools(), 0)
	w.sim.SetResult("forecast", mcpsim.Result{Content: []mcpsim.Content{mcpsim.Text("Sunny")}})

	w.dbPath = filepath.Join(t.TempDir(), "assistant.sqlite")
	w.store = testutil.OpenStore(t, w.dbPath)
	w.store.SetClock(w.clock.Now)
	t.Cleanup(func() { _ = w.store.Close() })
	if err := w.store.BootstrapConfiguredPrincipals(t.Context(), []identity.ConfiguredPrincipal{
		{ID: oauthPrincipal, DisplayName: "Alice", TelegramUserID: 101},
		{ID: "bob", DisplayName: "Bob", TelegramUserID: 102},
	}); err != nil {
		t.Fatal(err)
	}
	var err error
	if w.credentials, err = integration.NewCredentials(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	if w.transport, err = mcp.GuardTransport(w.server, guardOptions()); err != nil {
		t.Fatal(err)
	}
	w.source = w.sourceFor(oauthPrincipal)
	w.connect()
	return w
}

func (w *oauthWorld) sourceFor(principalID string) *oauth.TokenSource {
	w.t.Helper()
	source, err := oauth.NewTokenSource(oauth.TokenSourceConfig{
		PrincipalID: principalID, Server: oauthServer, Integration: mcp.IntegrationName(oauthServer),
		ServerURL: w.server.URL, Settings: *w.server.OAuth, Grants: w.store, Credentials: w.credentials,
		Refreshers: w.refreshers, Network: guardOptions(), Now: w.clock.Now, Logger: w.logger,
	})
	if err != nil {
		w.t.Fatal(err)
	}
	return source
}

// connect stores a fresh grant of read for alice, as a Connect or a reconnect does.
func (w *oauthWorld) connect() {
	w.t.Helper()
	w.issued = w.connectAs(oauthPrincipal, []string{"read"}, "read")
}

// connectAs stores a fresh grant whose row records scopes, with tokens issued for tokenScopes.
func (w *oauthWorld) connectAs(principalID string, scopes []string, tokenScopes ...string) oauthsim.Tokens {
	w.t.Helper()
	issued := w.as.Issue(oauthsim.ClientID, w.server.URL, tokenScopes...)
	err := w.store.SaveMCPGrant(w.t.Context(), integration.MCPGrant{
		PrincipalID: principalID, Server: oauthServer, Resource: w.server.URL, Issuer: w.server.OAuth.Issuer,
		ClientID: oauthsim.ClientID, ClientAuthMethod: string(oauth.AuthNone), Scopes: scopes,
		TokenEndpoint: w.server.OAuth.Issuer + oauthsim.TokenPath,
	})
	if err != nil {
		w.t.Fatal(err)
	}
	record := integration.Grant{RefreshToken: issued.RefreshToken, AccessToken: issued.AccessToken, AccessExpiry: issued.Expires}
	if err := w.credentials.WriteGrant(principalID, mcp.IntegrationName(oauthServer), record); err != nil {
		w.t.Fatal(err)
	}
	return issued
}

func (w *oauthWorld) client() *mcp.Client {
	w.t.Helper()
	client, err := mcp.New(mcp.Options{URL: w.server.URL, Authorize: w.source, Transport: w.transport})
	if err != nil {
		w.t.Fatal(err)
	}
	w.t.Cleanup(func() { client.Close(context.Background()) })
	return client
}

func (w *oauthWorld) row() integration.MCPGrant {
	w.t.Helper()
	grant, found, err := w.store.LoadMCPGrant(w.t.Context(), oauthPrincipal, oauthServer)
	if err != nil || !found {
		w.t.Fatalf("LoadMCPGrant = %v %v", found, err)
	}
	return grant
}

func (w *oauthWorld) heldAccess() string {
	w.t.Helper()
	record, found, err := w.credentials.ReadGrant(oauthPrincipal, mcp.IntegrationName(oauthServer))
	if err != nil || !found {
		w.t.Fatalf("ReadGrant = %v %v", found, err)
	}
	return record.AccessToken
}

func wantClass(t *testing.T, err, want error) {
	t.Helper()
	if !errors.Is(err, want) {
		t.Fatalf("got %v, want %v", err, want)
	}
	if strings.Contains(err.Error(), oauthsim.Marker) {
		t.Fatalf("the error carries a token: %v", err)
	}
}

func TestOAuthRequestsCarryTheBearerToken(t *testing.T) {
	w := newOAuthWorld(t)
	w.sim.SetStateful(true)
	client := w.client()

	if _, err := client.ListTools(testContext(t)); err != nil {
		t.Fatal(err)
	}
	if _, err := client.CallTool(testContext(t), "forecast", nil); err != nil {
		t.Fatal(err)
	}
	requests := w.sim.Requests()
	if got := rpcMethods(requests); !slices.Equal(got, []string{"initialize", "notifications/initialized", "tools/list", "tools/call"}) {
		t.Fatalf("methods %v", got)
	}
	for _, request := range requests {
		if request.Header.Get("Authorization") != "Bearer "+w.issued.AccessToken {
			t.Fatalf("%s did not carry the grant's bearer token", request.RPCMethod)
		}
	}
	if w.as.Refreshes() != 0 {
		t.Fatalf("refreshed %d times", w.as.Refreshes())
	}
}

func TestOAuthUnauthorizedRefreshesOnceAndKeepsTheSession(t *testing.T) {
	w := newOAuthWorld(t)
	w.sim.SetStateful(true)
	client := w.client()
	if _, err := client.ListTools(testContext(t)); err != nil {
		t.Fatal(err)
	}

	w.as.ExpireAccessTokens()
	result, err := client.CallTool(testContext(t), "forecast", nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := result.Texts(); len(got) != 1 || got[0] != "Sunny" {
		t.Fatalf("result %+v", result)
	}
	if w.as.Refreshes() != 1 {
		t.Fatalf("refreshed %d times", w.as.Refreshes())
	}
	refreshed := w.heldAccess()
	if refreshed == w.issued.AccessToken {
		t.Fatal("the refreshed token was not stored")
	}
	requests := w.sim.Requests()
	if got := rpcMethods(requests); !slices.Equal(got, []string{"initialize", "notifications/initialized", "tools/list", "tools/call", "tools/call"}) {
		t.Fatalf("methods %v", got)
	}
	session := requests[1].SessionID
	if session == "" || len(w.sim.Sessions()) != 1 {
		t.Fatalf("session %q of %d", session, len(w.sim.Sessions()))
	}
	for _, request := range requests[1:] {
		if request.SessionID != session {
			t.Fatalf("%s left the session", request.RPCMethod)
		}
	}
	if requests[3].Header.Get("Authorization") != "Bearer "+w.issued.AccessToken || requests[4].Header.Get("Authorization") != "Bearer "+refreshed {
		t.Fatal("the retry did not carry the refreshed token")
	}
}

func TestOAuthSecondUnauthorizedAsksForAReconnect(t *testing.T) {
	w := newOAuthWorld(t)
	w.as.AddResource("https://other.example.com/mcp")
	w.sim.EnableOAuth(mcpsim.OAuth{Server: w.as, Resource: "https://other.example.com/mcp"})
	client := w.client()

	_, err := client.ListTools(testContext(t))
	wantClass(t, err, mcp.ErrReconnect)
	if w.as.Refreshes() != 1 {
		t.Fatalf("refreshed %d times", w.as.Refreshes())
	}
	if got := len(w.sim.Requests()); got != 2 {
		t.Fatalf("the server got %d requests, want the first and its retry", got)
	}
	if row := w.row(); row.State != integration.MCPGrantReconnect {
		t.Fatalf("state %s", row.State)
	}

	requests, tokens := len(w.sim.Requests()), len(w.as.TokenRequests())
	_, err = client.ListTools(testContext(t))
	wantClass(t, err, mcp.ErrReconnect)
	if len(w.sim.Requests()) != requests || len(w.as.TokenRequests()) != tokens {
		t.Fatal("a grant that needs a reconnect still reached a server")
	}
}

func TestOAuthStepUpNeedsMoreAccessThenRefuses(t *testing.T) {
	w := newOAuthWorld(t)
	w.sim.RequireScopes("forecast", "write")
	client := w.client()
	start := w.clock.Now()

	_, err := client.CallTool(testContext(t), "forecast", nil)
	wantClass(t, err, mcp.ErrNeedsMoreAccess)
	if row := w.row(); row.State != integration.MCPGrantNeedsMoreAccess || row.StepUps != 1 || !row.StepUpWindowStart.Equal(start) {
		t.Fatalf("grant %+v", row)
	}
	if got := oauth.ReconnectScopes(w.row()); !slices.Equal(got, []string{"read", "write"}) {
		t.Fatalf("a reconnect would ask for %v", got)
	}

	_, err = client.CallTool(testContext(t), "forecast", nil)
	wantClass(t, err, mcp.ErrNeedsMoreAccess)
	if row := w.row(); row.StepUps != 1 {
		t.Fatalf("a grant already asking for more access counted again: %d", row.StepUps)
	}

	// The reconnects are real ones through SaveMCPGrant, which keeps the count within the window.
	w.clock.Advance(time.Hour)
	w.connect()
	if row := w.row(); row.State != integration.MCPGrantActive || row.StepUps != 1 || row.StepUpScopes != nil {
		t.Fatalf("reconnected grant %+v", row)
	}
	_, err = client.CallTool(testContext(t), "forecast", nil)
	wantClass(t, err, mcp.ErrNeedsMoreAccess)
	if row := w.row(); row.State != integration.MCPGrantNeedsMoreAccess || row.StepUps != 2 {
		t.Fatalf("grant %+v", row)
	}

	w.clock.Advance(time.Hour)
	w.connect()
	_, err = client.CallTool(testContext(t), "forecast", nil)
	wantClass(t, err, mcp.ErrAccessRefused)
	if row := w.row(); row.State != integration.MCPGrantRefused || row.StepUps != 3 {
		t.Fatalf("grant %+v", row)
	}

	requests := len(w.sim.Requests())
	_, err = client.CallTool(testContext(t), "forecast", nil)
	wantClass(t, err, mcp.ErrAccessRefused)
	if len(w.sim.Requests()) != requests {
		t.Fatal("a refused grant still reached the server")
	}

	w.clock.Advance(time.Hour)
	w.connect()
	_, err = client.CallTool(testContext(t), "forecast", nil)
	wantClass(t, err, mcp.ErrAccessRefused)
	if row := w.row(); row.State != integration.MCPGrantRefused || row.StepUps != 4 {
		t.Fatalf("a reconnect within the window reopened the loop: %+v", row)
	}
}

func TestOAuthStepUpScopesSurviveARestart(t *testing.T) {
	w := newOAuthWorld(t)
	w.sim.RequireScopes("forecast", "write")
	_, err := w.client().CallTool(testContext(t), "forecast", nil)
	wantClass(t, err, mcp.ErrNeedsMoreAccess)

	reopened := testutil.OpenStore(t, w.dbPath)
	t.Cleanup(func() { _ = reopened.Close() })
	row, found, err := reopened.LoadMCPGrant(t.Context(), oauthPrincipal, oauthServer)
	if err != nil || !found {
		t.Fatalf("LoadMCPGrant = %v %v", found, err)
	}
	if got := oauth.ReconnectScopes(row); !slices.Equal(got, []string{"read", "write"}) || row.State != integration.MCPGrantNeedsMoreAccess {
		t.Fatalf("after a restart a reconnect would ask for %v from %+v", got, row)
	}
}

func TestOAuthChallengeForHeldScopesIsRefusedWithoutMarkingTheGrant(t *testing.T) {
	w := newOAuthWorld(t)
	w.issued = w.connectAs(oauthPrincipal, []string{"read", "write"}, "read")
	w.sim.RequireScopes("forecast", "write")

	_, err := w.client().CallTool(testContext(t), "forecast", nil)
	wantClass(t, err, mcp.ErrUnauthorized)
	if row := w.row(); row.State != integration.MCPGrantActive || row.StepUps != 0 || row.StepUpScopes != nil {
		t.Fatalf("grant %+v", row)
	}
}

func TestOAuthStepUpForAnotherTokenChangesNothing(t *testing.T) {
	w := newOAuthWorld(t)
	err := w.source.StepUp(t.Context(), "an-earlier-token", []string{"write"})
	if !errors.Is(err, oauth.ErrUnavailable) {
		t.Fatalf("got %v", err)
	}
	if row := w.row(); row.State != integration.MCPGrantActive || row.StepUps != 0 || row.StepUpScopes != nil {
		t.Fatalf("grant %+v", row)
	}
}

// deleteAnswers answers every DELETE itself with status and challenge, as a server refusing to end
// a session would; other requests pass through.
type deleteAnswers struct {
	base      http.RoundTripper
	status    int
	challenge string
}

func (d deleteAnswers) RoundTrip(request *http.Request) (*http.Response, error) {
	if request.Method != http.MethodDelete {
		return d.base.RoundTrip(request)
	}
	header := http.Header{}
	header.Set("WWW-Authenticate", d.challenge)
	return &http.Response{StatusCode: d.status, Header: header, Body: http.NoBody, Request: request}, nil
}

func TestOAuthEndingASessionNeverRefreshesOrChangesTheGrant(t *testing.T) {
	cases := []struct {
		name      string
		status    int
		challenge string
	}{
		{"unauthorized", http.StatusUnauthorized, `Bearer error="invalid_token"`},
		{"insufficient scope", http.StatusForbidden, `Bearer error="insufficient_scope", scope="write"`},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			w := newOAuthWorld(t)
			w.sim.SetStateful(true)
			client, err := mcp.New(mcp.Options{URL: w.server.URL, Authorize: w.source, Transport: deleteAnswers{w.transport, test.status, test.challenge}})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := client.ListTools(testContext(t)); err != nil {
				t.Fatal(err)
			}
			client.Close(context.Background())
			if row := w.row(); row.State != integration.MCPGrantActive || row.StepUps != 0 || len(w.as.TokenRequests()) != 0 {
				t.Fatalf("ending the session changed %+v after %d token requests", row, len(w.as.TokenRequests()))
			}
		})
	}

	t.Run("expired token", func(t *testing.T) {
		w := newOAuthWorld(t)
		w.sim.SetStateful(true)
		client := w.client()
		if _, err := client.ListTools(testContext(t)); err != nil {
			t.Fatal(err)
		}
		w.clock.Advance(w.issued.Expires.Sub(w.clock.Now()))
		client.Close(context.Background())
		if len(w.as.TokenRequests()) != 0 {
			t.Fatalf("ending the session with an expired token made %d token requests", len(w.as.TokenRequests()))
		}
		for _, request := range w.sim.Requests() {
			if request.HTTPMethod == http.MethodDelete {
				t.Fatal("a DELETE went out with an expired token")
			}
		}
	})
}

// barrier holds the requests carrying the armed token until count of them have arrived, so they
// reach the server together.
type barrier struct {
	base    http.RoundTripper
	count   int
	all     chan struct{}
	mu      sync.Mutex
	token   string
	arrived int
}

func (b *barrier) arm(token string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.token = token
}

func (b *barrier) RoundTrip(request *http.Request) (*http.Response, error) {
	b.mu.Lock()
	held := b.token != "" && request.Header.Get("Authorization") == "Bearer "+b.token
	if held {
		b.arrived++
		if b.arrived == b.count {
			close(b.all)
		}
	}
	b.mu.Unlock()
	if held {
		select {
		case <-b.all:
		case <-request.Context().Done():
			return nil, request.Context().Err()
		}
	}
	return b.base.RoundTrip(request)
}

func TestOAuthConcurrentUnauthorizedCallsRefreshOnce(t *testing.T) {
	w := newOAuthWorld(t)
	gate := &barrier{base: w.transport, count: 2, all: make(chan struct{})}
	client, err := mcp.New(mcp.Options{URL: w.server.URL, Authorize: w.source, Transport: gate})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { client.Close(context.Background()) })
	if err := client.Initialize(testContext(t)); err != nil {
		t.Fatal(err)
	}
	gate.arm(w.issued.AccessToken)
	w.as.ExpireAccessTokens()

	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i := range errs {
		wg.Go(func() { _, errs[i] = client.CallTool(testContext(t), "forecast", nil) })
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if w.as.Refreshes() != 1 {
		t.Fatalf("refreshed %d times", w.as.Refreshes())
	}
	refreshed := "Bearer " + w.heldAccess()
	var old, retried int
	for _, request := range w.sim.RequestsFor("tools/call") {
		switch request.Header.Get("Authorization") {
		case "Bearer " + w.issued.AccessToken:
			old++
		case refreshed:
			retried++
		}
	}
	if old != 2 || retried != 2 {
		t.Fatalf("calls with the old token %d, retried with the refreshed one %d", old, retried)
	}
}

func TestOAuthExecuteWithoutAGrantAsksForAReconnect(t *testing.T) {
	w := newOAuthWorld(t)
	if _, err := w.credentials.Remove(oauthPrincipal, mcp.IntegrationName(oauthServer)); err != nil {
		t.Fatal(err)
	}
	service := w.service()
	result, err := service.Providers()[0].Execute(t.Context(), oauthPrincipal, tools.Call{Name: "mcp_board_forecast", Arguments: json.RawMessage(`{}`)})
	if err != nil {
		t.Fatal(err)
	}
	if !result.IsError || !strings.Contains(result.Text, "reconnect it in /settings") {
		t.Fatalf("result %+v", result)
	}
	if got := len(w.sim.Requests()); got != 0 {
		t.Fatalf("the server got %d requests without a grant's token", got)
	}
}

func TestOAuthPrincipalsKeepTheirOwnSessionsAndLists(t *testing.T) {
	w := newOAuthWorld(t)
	w.sim.SetStateful(true)
	service := w.service()
	bobIssued := w.connectAs("bob", []string{"read"}, "read")
	bobSource := w.sourceFor("bob")
	bobRow, _, err := w.store.LoadMCPGrant(t.Context(), "bob", oauthServer)
	if err != nil {
		t.Fatal(err)
	}

	for _, principal := range []struct {
		id     string
		row    integration.MCPGrant
		source *oauth.TokenSource
	}{{oauthPrincipal, w.row(), w.source}, {"bob", bobRow, bobSource}} {
		if got := mcp.GrantTools(service, principal.id, oauthServer, principal.row, principal.source, w.transport); len(got) != 2 {
			t.Fatalf("%s is offered %v", principal.id, got)
		}
	}
	alice, err := mcp.GrantSession(service, oauthPrincipal, oauthServer, w.row(), w.source, w.transport)
	if err != nil {
		t.Fatal(err)
	}
	bob, err := mcp.GrantSession(service, "bob", oauthServer, bobRow, bobSource, w.transport)
	if err != nil {
		t.Fatal(err)
	}
	if alice == bob || len(w.sim.Sessions()) != 2 {
		t.Fatalf("alice and bob share a session: %d open", len(w.sim.Sessions()))
	}
	listings := w.sim.RequestsFor("tools/list")
	if len(listings) != 2 || listings[0].Header.Get("Authorization") == listings[1].Header.Get("Authorization") {
		t.Fatalf("%d listings, want one with each principal's token", len(listings))
	}
	for _, listing := range listings {
		if token := listing.Header.Get("Authorization"); token != "Bearer "+w.issued.AccessToken && token != "Bearer "+bobIssued.AccessToken {
			t.Fatal("a listing carried neither principal's token")
		}
	}
}

func TestOAuthStepUpWindowStartsAgainAfterADay(t *testing.T) {
	w := newOAuthWorld(t)
	w.sim.RequireScopes("forecast", "write")
	client := w.client()
	for range 2 {
		_, err := client.CallTool(testContext(t), "forecast", nil)
		wantClass(t, err, mcp.ErrNeedsMoreAccess)
		w.clock.Advance(time.Hour)
		w.connect()
	}

	w.clock.Advance(24 * time.Hour)
	w.connect()
	_, err := client.CallTool(testContext(t), "forecast", nil)
	wantClass(t, err, mcp.ErrNeedsMoreAccess)
	if row := w.row(); row.State != integration.MCPGrantNeedsMoreAccess || row.StepUps != 1 || !row.StepUpWindowStart.Equal(w.clock.Now()) {
		t.Fatalf("grant %+v", row)
	}
}

func TestOAuthChallengeBeyondTheMaximumIsRefused(t *testing.T) {
	w := newOAuthWorld(t)
	w.sim.RequireScopes("forecast", "admin")
	client := w.client()

	_, err := client.CallTool(testContext(t), "forecast", nil)
	wantClass(t, err, mcp.ErrScopeExceeded)
	if row := w.row(); row.State != integration.MCPGrantActive || row.StepUps != 0 {
		t.Fatalf("grant %+v", row)
	}
	if row := w.row(); row.StepUpScopes != nil {
		t.Fatalf("a reconnect would ask for %v", row.StepUpScopes)
	}
	if !strings.Contains(w.logs.String(), "excess=[admin]") {
		t.Fatalf("the operator's log does not name the excess:\n%s", w.logs.String())
	}
}

func TestOAuthRedirectIsRefusedWithoutTheToken(t *testing.T) {
	w := newOAuthWorld(t)
	target := mcpsim.NewTLS(t)
	w.sim.RedirectTo(rehost(t, target.URL(), "mcp.example.com"))
	client := w.client()

	_, err := client.ListTools(testContext(t))
	wantClass(t, err, mcp.ErrRedirect)
	if got := target.Requests(); len(got) != 0 {
		t.Fatalf("the redirect target received %d requests", len(got))
	}
}

func TestOAuthClientRequiresTheGuardAndNoKey(t *testing.T) {
	w := newOAuthWorld(t)
	for name, options := range map[string]mcp.Options{
		"no transport": {URL: w.server.URL, Authorize: w.source},
		"with a key":   {URL: w.server.URL, Authorize: w.source, Transport: w.transport, HeaderName: "Authorization", HeaderValue: credential},
	} {
		if _, err := mcp.New(options); !errors.Is(err, mcp.ErrInvalidOptions) {
			t.Fatalf("%s: got %v", name, err)
		}
	}
}

func TestGuardTransportAllowsAHomeAddressOnlyWithTheAllowance(t *testing.T) {
	w := newOAuthWorld(t)
	home := w.server
	home.URL = rehost(t, w.sim.URL(), "home.example.com")
	w.sim.EnableOAuth(mcpsim.OAuth{Server: w.as, Resource: home.URL})
	issued := w.as.Issue(oauthsim.ClientID, home.URL, "read")

	for _, allowed := range []bool{false, true} {
		settings := *w.server.OAuth
		settings.PrivateNetwork = allowed
		home.OAuth = &settings
		transport, err := mcp.GuardTransport(home, guardOptions())
		if err != nil {
			t.Fatal(err)
		}
		client, err := mcp.New(mcp.Options{URL: home.URL, Authorize: fixedToken(issued.AccessToken), Transport: transport})
		if err != nil {
			t.Fatal(err)
		}
		err = client.Initialize(testContext(t))
		client.Close(context.Background())
		switch {
		case allowed && err != nil:
			t.Fatalf("the allowed home address failed: %v", err)
		case !allowed:
			wantClass(t, err, mcp.ErrAddressRefused)
		}
	}
}

// fixedToken is a grant whose token never changes, for a test about the transport alone.
type fixedToken string

func (f fixedToken) Token(context.Context) (string, error)  { return string(f), nil }
func (f fixedToken) Current(context.Context) (string, bool) { return string(f), true }
func (f fixedToken) ForceRefresh(context.Context, string) (string, error) {
	return "", oauth.ErrReconnect
}
func (f fixedToken) Rejected(context.Context, string) error { return oauth.ErrReconnect }
func (f fixedToken) StepUp(context.Context, string, []string) error {
	return oauth.ErrNeedsMoreAccess
}

func TestOAuthFailuresTellTheModelWhatTheUserCanDo(t *testing.T) {
	w := newOAuthWorld(t)
	service := w.service()
	for err, want := range map[error]string{
		mcp.ErrReconnect:       "reconnect it in /settings",
		mcp.ErrNeedsMoreAccess: "needs more access than the user granted; they can reconnect it in /settings",
		mcp.ErrAccessRefused:   "until the user reconnects it in /settings",
		mcp.ErrScopeExceeded:   "more access than the household allows",
	} {
		text := mcp.FailureText(service, oauthServer, err)
		if !strings.Contains(text, want) || strings.Contains(text, "://") {
			t.Fatalf("%v reads %q", err, text)
		}
	}
}

func (w *oauthWorld) service() *mcp.Service {
	w.t.Helper()
	switches, err := integration.NewSwitches(w.store, w.logger)
	if err != nil {
		w.t.Fatal(err)
	}
	service, err := mcp.NewService(mcp.Config{
		Servers: []config.MCPServer{w.server}, Credentials: w.credentials, Repository: w.store, Switches: switches,
		Logger: w.logger, Now: w.clock.Now, Grants: w.store, Clients: w.store, Refreshers: w.refreshers,
		OAuthRedirectURL: oauthsim.RedirectURL, Network: guardOptions(),
	})
	if err != nil {
		w.t.Fatal(err)
	}
	if err := service.Start(w.t.Context()); err != nil {
		w.t.Fatal(err)
	}
	w.t.Cleanup(func() { _ = service.Shutdown(context.Background()) })
	return service
}

func TestOAuthSessionAndListAreKeyedByTheGrant(t *testing.T) {
	w := newOAuthWorld(t)
	w.sim.SetStateful(true)
	service := w.service()
	if got := len(w.sim.Requests()); got != 0 {
		t.Fatalf("starting reached the oauth server %d times", got)
	}
	listings := func() int { return len(w.sim.RequestsFor("tools/list")) }
	want := []string{"mcp_board_forecast", "mcp_board_alerts"}

	if got := mcp.GrantTools(service, oauthPrincipal, oauthServer, w.row(), w.source, w.transport); !slices.Equal(got, want) {
		t.Fatalf("offered %v", got)
	}
	first, err := mcp.GrantSession(service, oauthPrincipal, oauthServer, w.row(), w.source, w.transport)
	if err != nil {
		t.Fatal(err)
	}
	w.as.ExpireAccessTokens()
	if _, err := first.CallTool(testContext(t), "forecast", nil); err != nil {
		t.Fatal(err)
	}
	if w.as.Refreshes() != 1 || w.row().RefreshedAt.IsZero() {
		t.Fatalf("refreshed %d times", w.as.Refreshes())
	}

	again, err := mcp.GrantSession(service, oauthPrincipal, oauthServer, w.row(), w.source, w.transport)
	if err != nil {
		t.Fatal(err)
	}
	if again != first {
		t.Fatal("a refresh replaced the session")
	}
	if got := mcp.GrantTools(service, oauthPrincipal, oauthServer, w.row(), w.source, w.transport); !slices.Equal(got, want) || listings() != 1 {
		t.Fatalf("after a refresh: offered %v after %d listings", got, listings())
	}

	w.clock.Advance(time.Minute)
	w.connect()
	reconnected, err := mcp.GrantSession(service, oauthPrincipal, oauthServer, w.row(), w.source, w.transport)
	if err != nil {
		t.Fatal(err)
	}
	if reconnected == first {
		t.Fatal("a reconnect kept the session")
	}
	if got := mcp.GrantTools(service, oauthPrincipal, oauthServer, w.row(), w.source, w.transport); !slices.Equal(got, want) || listings() != 2 {
		t.Fatalf("after a reconnect: offered %v after %d listings", got, listings())
	}
	mcp.WaitForRefreshes(service)
	if got := len(w.sim.Sessions()); got != 1 {
		t.Fatalf("%d sessions open, want the reconnected one alone", got)
	}
}
