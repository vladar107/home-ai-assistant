package oauth_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vladar107/home-ai-assistant/internal/config"
	"github.com/vladar107/home-ai-assistant/internal/connectors/mcp/oauth"
	"github.com/vladar107/home-ai-assistant/internal/identity"
	"github.com/vladar107/home-ai-assistant/internal/integration"
	"github.com/vladar107/home-ai-assistant/internal/netguard"
	"github.com/vladar107/home-ai-assistant/internal/store/sqlite"
	"github.com/vladar107/home-ai-assistant/internal/testutil"
	"github.com/vladar107/home-ai-assistant/internal/testutil/oauthsim"
)

const (
	grantPrincipal   = "alice"
	grantServer      = "board"
	grantIntegration = "mcp-board"
)

var grantStart = time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)

type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Set(now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = now
}

type logBuffer struct {
	mu     sync.Mutex
	buffer bytes.Buffer
}

func (b *logBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buffer.Write(p)
}

func (b *logBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buffer.String()
}

// grantWorld is a world where alice has connected the server: a grant row in a real store and a
// credential record, with one clock for the store, the token sources and the simulator.
type grantWorld struct {
	*world
	clock       *fakeClock
	dbPath      string
	store       *sqlite.Store
	root        string
	credentials *integration.Credentials
	logs        *logBuffer
	refreshers  *oauth.Refreshers
	holds       *dialHold
	resource    string
	issued      oauthsim.Tokens
}

func newGrantWorld(t *testing.T) *grantWorld {
	t.Helper()
	g := &grantWorld{world: newWorld(t, ""), clock: &fakeClock{now: grantStart}, logs: &logBuffer{}, refreshers: oauth.NewRefreshers(), holds: &dialHold{}}
	g.base.Dial = g.holds.dial
	g.as.SetClock(g.clock.Now)
	resource, err := oauth.EntryResource(g.serverURL, g.settings)
	if err != nil {
		t.Fatal(err)
	}
	g.resource = resource
	g.dbPath = filepath.Join(t.TempDir(), "assistant.sqlite")
	g.store = testutil.OpenStore(t, g.dbPath)
	g.store.SetClock(g.clock.Now)
	t.Cleanup(func() { _ = g.store.Close() })
	principal := identity.ConfiguredPrincipal{ID: grantPrincipal, DisplayName: "Alice", TelegramUserID: 101}
	if err := g.store.BootstrapConfiguredPrincipals(t.Context(), []identity.ConfiguredPrincipal{principal}); err != nil {
		t.Fatal(err)
	}
	g.root = t.TempDir()
	if g.credentials, err = integration.NewCredentials(g.root); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if logs := g.logs.String(); strings.Contains(logs, oauthsim.Marker) {
			t.Errorf("logs carry a token:\n%s", logs)
		}
	})
	return g
}

// connect issues tokens for read and stores them as alice's grant.
func (g *grantWorld) connect() {
	g.t.Helper()
	g.issued = g.as.Issue(oauthsim.ClientID, g.resource, "read")
	err := g.store.SaveMCPGrant(g.t.Context(), integration.MCPGrant{
		PrincipalID:        grantPrincipal,
		Server:             grantServer,
		Resource:           g.resource,
		Issuer:             g.issuer,
		ClientID:           oauthsim.ClientID,
		ClientAuthMethod:   string(oauth.AuthNone),
		Scopes:             []string{"read"},
		TokenEndpoint:      g.issuer + oauthsim.TokenPath,
		RevocationEndpoint: g.issuer + oauthsim.RevocationPath,
	})
	if err != nil {
		g.t.Fatal(err)
	}
	record := integration.Grant{RefreshToken: g.issued.RefreshToken, AccessToken: g.issued.AccessToken, AccessExpiry: g.issued.Expires}
	if err := g.credentials.WriteGrant(grantPrincipal, grantIntegration, record); err != nil {
		g.t.Fatal(err)
	}
}

func (g *grantWorld) source() *oauth.TokenSource {
	g.t.Helper()
	return g.sourceOver(g.base)
}

// sourceOver is a token source whose refreshes reach the network through network.
func (g *grantWorld) sourceOver(network netguard.Options) *oauth.TokenSource {
	g.t.Helper()
	source, err := oauth.NewTokenSource(oauth.TokenSourceConfig{
		PrincipalID: grantPrincipal,
		Server:      grantServer,
		Integration: grantIntegration,
		ServerURL:   g.serverURL,
		Settings:    g.settings,
		Grants:      g.store,
		Credentials: g.credentials,
		Refreshers:  g.refreshers,
		Network:     network,
		Now:         g.clock.Now,
		Logger:      slog.New(slog.NewTextHandler(g.logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
	})
	if err != nil {
		g.t.Fatal(err)
	}
	return source
}

func (g *grantWorld) held() integration.Grant {
	g.t.Helper()
	record, found, err := g.credentials.ReadGrant(grantPrincipal, grantIntegration)
	if err != nil || !found {
		g.t.Fatalf("ReadGrant = %v %v", found, err)
	}
	return record
}

func (g *grantWorld) row() integration.MCPGrant {
	g.t.Helper()
	grant, found, err := g.store.LoadMCPGrant(g.t.Context(), grantPrincipal, grantServer)
	if err != nil || !found {
		g.t.Fatalf("LoadMCPGrant = %v %v", found, err)
	}
	return grant
}

func (g *grantWorld) tokenRequests() int { return len(g.as.TokenRequests()) }

// at sets the clock to the issued access token's expiry plus offset.
func (g *grantWorld) at(offset time.Duration) { g.clock.Set(g.issued.Expires.Add(offset)) }

func (g *grantWorld) wantToken(source *oauth.TokenSource, want string) {
	g.t.Helper()
	token, err := source.Token(g.t.Context())
	if err != nil {
		g.t.Fatalf("Token: %v", err)
	}
	if token != want {
		g.t.Fatal("Token returned another access token than expected")
	}
}

func (g *grantWorld) wantError(source *oauth.TokenSource, want error) error {
	g.t.Helper()
	token, err := source.Token(g.t.Context())
	if !errors.Is(err, want) || token != "" {
		g.t.Fatalf("Token = %t, %v (%s), want %v", token != "", err, oauth.ClassOf(err), want)
	}
	assertClean(g.t, err, g.issued.AccessToken, g.issued.RefreshToken)
	return err
}

func TestTokenRefreshesWithinAMinuteOfExpiry(t *testing.T) {
	t.Parallel()
	g := newGrantWorld(t)
	g.connect()
	source := g.source()

	g.at(-time.Minute - time.Second)
	g.wantToken(source, g.issued.AccessToken)
	if g.tokenRequests() != 0 {
		t.Fatal("a token more than a minute from expiry was refreshed")
	}

	g.at(-30 * time.Second)
	token, err := source.Token(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if token == g.issued.AccessToken {
		t.Fatal("the token about to expire was returned")
	}
	if info, live := g.as.Introspect(token); !live || info.Resource != g.resource {
		t.Fatalf("refreshed token live = %v for %q", live, info.Resource)
	}
	requests := g.as.TokenRequests()
	if len(requests) != 1 || g.as.Refreshes() != 1 {
		t.Fatalf("token requests = %d, refreshes = %d, want one", len(requests), g.as.Refreshes())
	}
	form := requests[0].Form
	if form.Get("grant_type") != "refresh_token" || form.Get("refresh_token") != g.issued.RefreshToken ||
		form.Get("resource") != g.resource || requests[0].ClientID != oauthsim.ClientID {
		t.Fatalf("refresh request carries grant_type %q, resource %q, client %q", form.Get("grant_type"), form.Get("resource"), requests[0].ClientID)
	}
	held := g.held()
	if held.AccessToken != token || held.RefreshToken == g.issued.RefreshToken || !g.as.RefreshTokenLive(held.RefreshToken) {
		t.Fatal("the rotation was not stored")
	}
	if !held.AccessExpiry.Equal(g.clock.Now().Add(time.Hour)) {
		t.Fatalf("stored expiry %v, want an hour from now", held.AccessExpiry)
	}
	if g.as.RefreshTokenLive(g.issued.RefreshToken) {
		t.Fatal("the rotated-out refresh token is still live")
	}
	row := g.row()
	if !row.RefreshedAt.Equal(g.clock.Now()) || !reflect.DeepEqual(row.Scopes, []string{"read"}) || row.State != integration.MCPGrantActive {
		t.Fatalf("row after refresh = %+v", row)
	}
	g.wantToken(source, token)
	if g.tokenRequests() != 1 {
		t.Fatal("a fresh token was refreshed again")
	}
}

func TestConcurrentCallersCauseOneRefresh(t *testing.T) {
	t.Parallel()
	g := newGrantWorld(t)
	g.connect()
	sources := []*oauth.TokenSource{g.source(), g.source()}
	g.at(time.Second)

	tokens := make([]string, 40)
	errs := make([]error, len(tokens))
	var group sync.WaitGroup
	for i := range tokens {
		group.Go(func() { tokens[i], errs[i] = sources[i%2].Token(t.Context()) })
	}
	group.Wait()
	for i := range tokens {
		if errs[i] != nil {
			t.Fatalf("caller %d: %v", i, errs[i])
		}
		if tokens[i] != tokens[0] || tokens[i] == g.issued.AccessToken {
			t.Fatalf("caller %d got another token", i)
		}
	}
	if refreshes, requests := g.as.Refreshes(), g.tokenRequests(); refreshes != 1 || requests != 1 {
		t.Fatalf("refreshes = %d, token requests = %d, want one", refreshes, requests)
	}
}

func TestRotationSurvivesARestart(t *testing.T) {
	t.Parallel()
	g := newGrantWorld(t)
	g.connect()
	g.at(time.Second)
	first, err := g.source().Token(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	rotated := g.held()

	if err := g.store.Close(); err != nil {
		t.Fatal(err)
	}
	if g.store, err = sqlite.Open(t.Context(), g.dbPath); err != nil {
		t.Fatal(err)
	}
	if g.credentials, err = integration.NewCredentials(g.root); err != nil {
		t.Fatal(err)
	}
	g.refreshers = oauth.NewRefreshers()
	g.clock.Set(rotated.AccessExpiry.Add(time.Second))
	second, err := g.source().Token(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if second == first {
		t.Fatal("the expired token was returned after the restart")
	}
	requests := g.as.TokenRequests()
	if len(requests) != 2 || requests[1].Form.Get("refresh_token") != rotated.RefreshToken || g.as.Refreshes() != 2 {
		t.Fatal("the restarted source did not refresh with the rotated token")
	}
	if g.as.RefreshTokenLive(g.issued.RefreshToken) {
		t.Fatal("the first refresh token is still live")
	}
}

func TestRefreshWithoutRotationKeepsTheHeldRefreshToken(t *testing.T) {
	t.Parallel()
	g := newGrantWorld(t)
	g.connect()
	g.as.SetRefreshTokens(false)
	g.at(time.Second)
	token, err := g.source().Token(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if held := g.held(); held.AccessToken != token || held.RefreshToken != g.issued.RefreshToken {
		t.Fatal("the held refresh token was not kept")
	}
}

func TestRefreshThatLosesTheGrantAsksForAReconnect(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		fault oauthsim.Fault
		cause error
	}{
		{"invalid_grant", oauthsim.FaultInvalidGrant, oauth.ErrInvalidGrant},
		{"invalid_client", oauthsim.FaultInvalidClient, oauth.ErrInvalidClient},
		{"another 4xx", oauthsim.FaultInvalidRequest, oauth.ErrTokenRefused},
		{"a 200 that is not a token response", oauthsim.FaultMalformed, oauth.ErrTokenMalformed},
		{"a token type other than Bearer", oauthsim.FaultTokenType, oauth.ErrTokenMalformed},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			g := newGrantWorld(t)
			g.connect()
			source := g.source()
			g.as.FailNextTokens(c.fault)
			g.at(-30 * time.Second)
			err := g.wantError(source, oauth.ErrReconnect)
			if !errors.Is(err, c.cause) || oauth.ClassOf(err) != oauth.ClassReconnect {
				t.Fatalf("err = %v, want reconnect beside %v", err, c.cause)
			}
			if g.row().State != integration.MCPGrantReconnect {
				t.Fatal("the row does not ask for a reconnect")
			}
			g.wantError(source, oauth.ErrReconnect)
			g.wantError(g.source(), oauth.ErrReconnect)
			if g.tokenRequests() != 1 {
				t.Fatalf("token requests = %d, want the lost grant remembered", g.tokenRequests())
			}
		})
	}
}

func TestUnavailableRefreshKeepsTheGrantAndBacksOff(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		fault   oauthsim.Fault
		wait    time.Duration
		timeout time.Duration
	}{
		{"connection closed", oauthsim.FaultClose, time.Minute, 0},
		{"hanging", oauthsim.FaultHang, time.Minute, 300 * time.Millisecond},
		{"server error", oauthsim.FaultServerError, time.Minute, 0},
		{"rate limited with Retry-After", oauthsim.FaultRateLimited, oauthsim.RetryAfterSeconds * time.Second, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			g := newGrantWorld(t)
			g.connect()
			network := g.base
			network.Timeout = c.timeout
			g.as.FailNextTokens(c.fault)

			failedAt := g.issued.Expires.Add(-10 * time.Second)
			g.clock.Set(failedAt)
			g.wantToken(g.sourceOver(network), g.issued.AccessToken)
			source := g.source()
			g.wantToken(g.source(), g.issued.AccessToken)
			if g.tokenRequests() != 1 || g.row().State != integration.MCPGrantActive {
				t.Fatalf("token requests = %d, state %s, want one and the grant kept", g.tokenRequests(), g.row().State)
			}

			g.at(5 * time.Second)
			g.wantError(source, oauth.ErrUnavailable)
			g.clock.Set(failedAt.Add(c.wait - time.Second))
			g.wantError(source, oauth.ErrUnavailable)
			if g.tokenRequests() != 1 {
				t.Fatalf("token requests = %d, want none during the backoff", g.tokenRequests())
			}

			g.clock.Set(failedAt.Add(c.wait))
			token, err := source.Token(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			requests := g.as.TokenRequests()
			if len(requests) != 2 || requests[1].Form.Get("refresh_token") != g.issued.RefreshToken || token != g.held().AccessToken {
				t.Fatal("the retry did not refresh with the same refresh token")
			}
			if g.row().State != integration.MCPGrantActive {
				t.Fatal("the grant was not kept")
			}
		})
	}
}

func TestBackoffDoublesToFifteenMinutes(t *testing.T) {
	t.Parallel()
	g := newGrantWorld(t)
	g.connect()
	source := g.source()
	g.as.SetTokenFault(oauthsim.FaultServerError)
	last := g.issued.Expires.Add(time.Second)
	g.clock.Set(last)
	g.wantError(source, oauth.ErrUnavailable)
	for i, delay := range []time.Duration{1, 2, 4, 8, 15, 15} {
		delay *= time.Minute
		g.clock.Set(last.Add(delay - time.Second))
		g.wantError(source, oauth.ErrUnavailable)
		if g.tokenRequests() != i+1 {
			t.Fatalf("retried before %v", delay)
		}
		last = last.Add(delay)
		g.clock.Set(last)
		g.wantError(source, oauth.ErrUnavailable)
		if g.tokenRequests() != i+2 {
			t.Fatalf("did not retry after %v", delay)
		}
	}
	if g.row().State != integration.MCPGrantActive {
		t.Fatal("backing off lost the grant")
	}
}

func TestLostResponseSurfacesLaterAsInvalidGrant(t *testing.T) {
	t.Parallel()
	g := newGrantWorld(t)
	g.connect()
	source := g.source()
	g.as.FailNextTokens(oauthsim.FaultLoseResponse)
	g.at(time.Second)
	g.wantError(source, oauth.ErrUnavailable)
	if g.as.RefreshTokenLive(g.issued.RefreshToken) || g.row().State != integration.MCPGrantActive {
		t.Fatal("the simulator did not rotate, or the grant was not kept")
	}

	g.at(time.Second + time.Minute)
	err := g.wantError(source, oauth.ErrReconnect)
	if !errors.Is(err, oauth.ErrInvalidGrant) || g.row().State != integration.MCPGrantReconnect {
		t.Fatalf("err = %v, want invalid_grant and a reconnect", err)
	}
}

func TestOverBroadRefreshIsRevokedAndAsksForAReconnect(t *testing.T) {
	t.Parallel()
	g := newGrantWorld(t)
	g.connect()
	source := g.source()
	g.as.SetExtraScopes("admin")
	g.at(time.Second)
	err := g.wantError(source, oauth.ErrReconnect)
	var excess *oauth.ScopeError
	if !errors.Is(err, oauth.ErrScopeExceeded) || !errors.As(err, &excess) || !reflect.DeepEqual(excess.Excess, []string{"admin"}) {
		t.Fatalf("err = %v, want scope_exceeded for admin", err)
	}
	var hints []string
	for _, revocation := range g.as.Revocations() {
		hints = append(hints, revocation.TokenTypeHint)
	}
	if !reflect.DeepEqual(hints, []string{oauth.HintRefreshToken, oauth.HintAccessToken}) || !g.as.Revocations()[0].Known {
		t.Fatalf("revoked %v, want both tokens, the live refresh token first", hints)
	}
	revocations := g.as.Revocations()
	if _, live := g.as.Introspect(revocations[1].Token); live || g.as.RefreshTokenLive(revocations[0].Token) {
		t.Fatal("the over-broad tokens are still live at the server")
	}
	if g.held().AccessToken != g.issued.AccessToken || g.row().State != integration.MCPGrantReconnect {
		t.Fatal("the over-broad tokens were stored, or the row does not ask for a reconnect")
	}
	g.wantError(source, oauth.ErrReconnect)
	if g.tokenRequests() != 1 {
		t.Fatal("the refused grant was refreshed again")
	}
}

func TestFailedWriteOfTheRotationAsksForAReconnect(t *testing.T) {
	t.Parallel()
	g := newGrantWorld(t)
	g.connect()
	source := g.source()
	directory := filepath.Join(g.root, grantPrincipal)
	if err := os.Chmod(directory, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(directory, 0o700) })

	g.at(time.Second)
	g.wantError(source, oauth.ErrReconnect)
	if g.row().State != integration.MCPGrantReconnect || g.as.Refreshes() != 1 {
		t.Fatal("the failed write did not ask for a reconnect")
	}
	if !strings.Contains(g.logs.String(), "mcp.oauth.refresh.write_failed") {
		t.Fatal("the failed write was not logged")
	}
	g.wantError(source, oauth.ErrReconnect)
	if g.tokenRequests() != 1 {
		t.Fatal("the lost grant was refreshed again")
	}
}

func TestWithoutARefreshTokenTheAccessTokenServesUntilExpiry(t *testing.T) {
	t.Parallel()
	g := newGrantWorld(t)
	g.as.SetRefreshTokens(false)
	g.connect()
	source := g.source()

	g.at(-30 * time.Second)
	g.wantToken(source, g.issued.AccessToken)
	g.at(0)
	g.wantError(source, oauth.ErrReconnect)
	if g.row().State != integration.MCPGrantReconnect || g.tokenRequests() != 0 {
		t.Fatal("an expired grant without a refresh token did not ask for a reconnect")
	}
}

func TestForceRefreshReplacesTheRejectedToken(t *testing.T) {
	t.Parallel()
	g := newGrantWorld(t)
	g.connect()
	source := g.source()
	refreshed, err := source.ForceRefresh(t.Context(), g.issued.AccessToken)
	if err != nil {
		t.Fatal(err)
	}
	if refreshed == g.issued.AccessToken || g.as.Refreshes() != 1 {
		t.Fatal("a rejected fresh token was not refreshed")
	}
	again, err := g.source().ForceRefresh(t.Context(), g.issued.AccessToken)
	if err != nil || again != refreshed || g.tokenRequests() != 1 {
		t.Fatalf("a second rejection of the replaced token refreshed again: %v", err)
	}

	g.as.SetTokenFault(oauthsim.FaultServerError)
	if _, err := source.ForceRefresh(t.Context(), refreshed); !errors.Is(err, oauth.ErrUnavailable) {
		t.Fatalf("err = %v, want unavailable while the rejected token cannot be refreshed", err)
	}
	g.wantToken(source, refreshed)
}

func TestForceRefreshWithoutARefreshTokenAsksForAReconnect(t *testing.T) {
	t.Parallel()
	g := newGrantWorld(t)
	g.as.SetRefreshTokens(false)
	g.connect()
	if _, err := g.source().ForceRefresh(t.Context(), g.issued.AccessToken); !errors.Is(err, oauth.ErrReconnect) {
		t.Fatalf("err = %v, want reconnect", err)
	}
	if g.row().State != integration.MCPGrantReconnect || g.tokenRequests() != 0 {
		t.Fatal("the rejected grant without a refresh token did not ask for a reconnect")
	}
}

// recordConnectTerms saves alice's grant again with the outbound terms edit gives it, as a Connect
// under another entry would have recorded them.
func (g *grantWorld) recordConnectTerms(edit func(*integration.MCPGrant)) {
	g.t.Helper()
	grant := g.row()
	edit(&grant)
	if err := g.store.SaveMCPGrant(g.t.Context(), grant); err != nil {
		g.t.Fatal(err)
	}
}

func TestRefreshTrustsTheEntrysCurrentCAFile(t *testing.T) {
	t.Parallel()
	g := newGrantWorld(t)
	g.connect()
	g.recordConnectTerms(func(grant *integration.MCPGrant) { grant.CAFile = filepath.Join(t.TempDir(), "moved-ca.pem") })
	caFile := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(caFile, oauthsim.CertificateAuthorityPEM(), 0o600); err != nil {
		t.Fatal(err)
	}
	g.settings.CAFile = caFile
	g.base.ExtraRoots = nil
	g.at(time.Second)
	token, err := g.source().Token(t.Context())
	if err != nil || token == g.issued.AccessToken || g.as.Refreshes() != 1 {
		t.Fatalf("refresh with the entry's moved CA file = %v; refreshes %d", err, g.as.Refreshes())
	}
}

func TestRefreshFollowsTheEntrysPrivateNetworkAllowance(t *testing.T) {
	t.Parallel()
	setup := func(t *testing.T, allowed bool) *grantWorld {
		g := newGrantWorld(t)
		g.moveIssuer("home.example.org")
		g.settings.Issuer = g.issuer
		g.connect()
		g.recordConnectTerms(func(grant *integration.MCPGrant) {
			grant.PrivateNetwork = true
			grant.AllowedOrigins = []string{"https://home.example.org:" + g.asPort}
		})
		g.settings.PrivateNetwork = allowed
		g.at(time.Second)
		return g
	}

	t.Run("allowed", func(t *testing.T) {
		t.Parallel()
		g := setup(t, true)
		if token, err := g.source().Token(t.Context()); err != nil || token == g.issued.AccessToken {
			t.Fatalf("refresh at a home address the entry allows = %v", err)
		}
	})
	t.Run("no longer allowed", func(t *testing.T) {
		t.Parallel()
		g := setup(t, false)
		g.wantError(g.source(), oauth.ErrReconnect)
		if g.tokenRequests() != 0 {
			t.Fatal("the refresh reached a home address the entry no longer allows")
		}
	})
}

func TestGrantThatCannotBeUsedIsRefusedWithoutAToken(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		change    func(*grantWorld)
		want      error
		wantState integration.MCPGrantState
	}{
		{"needs more access still works", func(g *grantWorld) { g.setState(integration.MCPGrantNeedsMoreAccess) }, nil, integration.MCPGrantNeedsMoreAccess},
		{"refused", func(g *grantWorld) { g.setState(integration.MCPGrantRefused) }, oauth.ErrGrantRefused, integration.MCPGrantRefused},
		{"reconnect", func(g *grantWorld) { g.setState(integration.MCPGrantReconnect) }, oauth.ErrReconnect, integration.MCPGrantReconnect},
		{"no credential record", func(g *grantWorld) {
			if _, err := g.credentials.Remove(grantPrincipal, grantIntegration); err != nil {
				g.t.Fatal(err)
			}
		}, oauth.ErrReconnect, integration.MCPGrantReconnect},
		{"another issuer in the catalog", func(g *grantWorld) { g.settings.Issuer = oauthsim.WrongIssuer }, oauth.ErrReconnect, integration.MCPGrantActive},
		{"another resource in the catalog", func(g *grantWorld) { g.settings.Resource = "https://mcp.example.com/other" }, oauth.ErrReconnect, integration.MCPGrantActive},
		{"another registered client in the catalog", func(g *grantWorld) {
			g.settings.Client, g.settings.ClientID = config.MCPOAuthClientRegistered, "rotated-client"
		}, oauth.ErrReconnect, integration.MCPGrantActive},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			g := newGrantWorld(t)
			g.connect()
			c.change(g)
			g.at(time.Second)
			if c.want == nil {
				if _, err := g.source().Token(t.Context()); err != nil {
					t.Fatal(err)
				}
			} else {
				g.wantError(g.source(), c.want)
				if g.tokenRequests() != 0 {
					t.Fatal("an unusable grant reached the token endpoint")
				}
			}
			if state := g.row().State; state != c.wantState {
				t.Fatalf("state = %s, want %s", state, c.wantState)
			}
		})
	}
}

func TestDeletedGrantAsksForAReconnect(t *testing.T) {
	t.Parallel()
	g := newGrantWorld(t)
	g.connect()
	if _, err := g.store.DeleteMCPGrant(t.Context(), grantPrincipal, grantServer); err != nil {
		t.Fatal(err)
	}
	g.wantError(g.source(), oauth.ErrReconnect)
}

func (g *grantWorld) setState(state integration.MCPGrantState) {
	g.t.Helper()
	if found, err := g.store.SetMCPGrantState(g.t.Context(), grantPrincipal, grantServer, state); err != nil || !found {
		g.t.Fatalf("SetMCPGrantState = %v %v", found, err)
	}
}

// dialHold holds the next connection a guard dials until it is released, so a test can act while
// a refresh is on its way.
type dialHold struct {
	mu      sync.Mutex
	release chan struct{}
	entered chan struct{}
}

// hold arms the hold for the next dial. entered closes when that dial waits.
func (h *dialHold) hold() (entered <-chan struct{}, release func()) {
	h.mu.Lock()
	defer h.mu.Unlock()
	gate := make(chan struct{})
	h.release, h.entered = gate, make(chan struct{})
	return h.entered, sync.OnceFunc(func() { close(gate) })
}

func (h *dialHold) dial(ctx context.Context, network, address string) (net.Conn, error) {
	h.mu.Lock()
	release, entered := h.release, h.entered
	h.release, h.entered = nil, nil
	h.mu.Unlock()
	if release != nil {
		close(entered)
		select {
		case <-release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return dialByPort(ctx, network, address)
}

// refreshDuring starts a refresh, runs change while its request is held before it is sent, under
// the grant's lock as a Connect or Disconnect takes it, and returns the refresh's outcome.
func (g *grantWorld) refreshDuring(change func()) (string, error) {
	g.t.Helper()
	entered, release := g.holds.hold()
	defer release()
	type outcome struct {
		token string
		err   error
	}
	done := make(chan outcome, 1)
	source := g.source()
	go func() {
		token, err := source.Token(g.t.Context())
		done <- outcome{token, err}
	}()
	<-entered
	unlock, err := g.refreshers.Lock(g.t.Context(), grantPrincipal, grantServer)
	if err != nil {
		g.t.Fatal(err)
	}
	change()
	unlock()
	release()
	result := <-done
	return result.token, result.err
}

func TestDisconnectDuringARefreshRevokesTheRotation(t *testing.T) {
	t.Parallel()
	g := newGrantWorld(t)
	g.connect()
	g.at(time.Second)
	_, err := g.refreshDuring(func() {
		if _, err := g.store.DeleteMCPGrant(t.Context(), grantPrincipal, grantServer); err != nil {
			t.Fatal(err)
		}
		if _, err := g.credentials.Remove(grantPrincipal, grantIntegration); err != nil {
			t.Fatal(err)
		}
	})
	if !errors.Is(err, oauth.ErrReconnect) {
		t.Fatalf("err = %v, want reconnect", err)
	}
	assertClean(t, err)
	if _, found, err := g.credentials.ReadGrant(grantPrincipal, grantIntegration); err != nil || found {
		t.Fatalf("the rotation was written after the Disconnect: %v %v", found, err)
	}
	g.wantRotationRevoked()
}

func TestReconnectDuringARefreshKeepsTheNewGrant(t *testing.T) {
	t.Parallel()
	g := newGrantWorld(t)
	g.connect()
	g.at(time.Second)
	token, err := g.refreshDuring(g.connect)
	if err != nil {
		t.Fatal(err)
	}
	held := g.held()
	if token != g.issued.AccessToken || held.AccessToken != g.issued.AccessToken || held.RefreshToken != g.issued.RefreshToken {
		t.Fatal("the reconnected grant was not the one kept and returned")
	}
	if !g.as.RefreshTokenLive(g.issued.RefreshToken) || g.row().State != integration.MCPGrantActive {
		t.Fatal("the reconnected grant was harmed")
	}
	g.wantRotationRevoked()
}

// wantRotationRevoked checks that the one refresh's tokens were revoked, and nothing else.
func (g *grantWorld) wantRotationRevoked() {
	g.t.Helper()
	if g.as.Refreshes() != 1 {
		g.t.Fatalf("refreshes = %d, want one", g.as.Refreshes())
	}
	var hints []string
	for _, revocation := range g.as.Revocations() {
		if !revocation.Known && revocation.TokenTypeHint == oauth.HintRefreshToken {
			g.t.Fatal("the revoked refresh token was not the live rotated one")
		}
		if revocation.Token == g.issued.AccessToken || revocation.Token == g.issued.RefreshToken {
			g.t.Fatal("a token of the stored grant was revoked")
		}
		hints = append(hints, revocation.TokenTypeHint)
	}
	if !reflect.DeepEqual(hints, []string{oauth.HintRefreshToken, oauth.HintAccessToken}) {
		g.t.Fatalf("revoked %v, want the rotated refresh and access tokens", hints)
	}
}

func TestCallerThatGivesUpStillGetsTheRotationStored(t *testing.T) {
	t.Parallel()
	g := newGrantWorld(t)
	g.connect()
	g.at(time.Second)
	entered, release := g.holds.hold()
	defer release()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	source := g.source()
	go func() {
		_, err := source.Token(ctx)
		done <- err
	}()
	<-entered
	cancel()
	if err := <-done; !errors.Is(err, oauth.ErrCancelled) {
		t.Fatalf("err = %v, want cancelled", err)
	}
	release()

	token, err := source.Token(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if token == g.issued.AccessToken || g.held().AccessToken != token || g.as.Refreshes() != 1 || g.tokenRequests() != 1 {
		t.Fatal("the rotation of the abandoned refresh was not stored and used")
	}
	if strings.Contains(g.logs.String(), "level=ERROR") {
		t.Fatalf("giving up was logged as an error:\n%s", g.logs.String())
	}
}

func TestRefreshersWaitForTheRotationInFlight(t *testing.T) {
	t.Parallel()
	g := newGrantWorld(t)
	g.connect()
	g.at(time.Second)
	if err := g.refreshers.Wait(t.Context()); err != nil {
		t.Fatalf("Wait with no refresh in flight = %v", err)
	}
	entered, release := g.holds.hold()
	defer release()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	source := g.source()
	go func() {
		_, err := source.Token(ctx)
		done <- err
	}()
	<-entered
	cancel()
	<-done

	gaveUp, stop := context.WithCancel(t.Context())
	stop()
	if err := g.refreshers.Wait(gaveUp); !errors.Is(err, context.Canceled) {
		t.Fatalf("Wait while the refresh is held = %v, want it to wait", err)
	}
	release()
	if err := g.refreshers.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	if g.held().AccessToken == g.issued.AccessToken || g.as.Refreshes() != 1 {
		t.Fatal("Wait returned before the rotation was stored")
	}
}

func TestOverBroadRefreshWithoutRotationRevokesTheHeldRefreshToken(t *testing.T) {
	t.Parallel()
	g := newGrantWorld(t)
	g.connect()
	g.as.SetRefreshTokens(false)
	g.as.SetExtraScopes("admin")
	g.at(time.Second)
	err := g.wantError(g.source(), oauth.ErrReconnect)
	if !errors.Is(err, oauth.ErrScopeExceeded) {
		t.Fatalf("err = %v, want scope_exceeded", err)
	}
	revocations := g.as.Revocations()
	if len(revocations) != 2 || revocations[0].Token != g.issued.RefreshToken || !revocations[0].Known ||
		revocations[1].TokenTypeHint != oauth.HintAccessToken {
		t.Fatal("the held refresh token and the new access token were not both revoked")
	}
	if g.as.RefreshTokenLive(g.issued.RefreshToken) || g.row().State != integration.MCPGrantReconnect {
		t.Fatal("the over-broad grant is still live, or the row does not ask for a reconnect")
	}
}

func TestGrantClientSendsTheEntrysSecretOnlyToItsOwnGrant(t *testing.T) {
	t.Parallel()
	secretFile := filepath.Join(t.TempDir(), "client-secret")
	if err := os.WriteFile(secretFile, []byte(oauthsim.ClientSecret), 0o600); err != nil {
		t.Fatal(err)
	}
	registered := config.MCPOAuth{Issuer: "https://auth.example.org", Client: config.MCPOAuthClientRegistered, ClientID: "registered-client", ClientSecretFile: secretFile}
	grant := integration.MCPGrant{Issuer: registered.Issuer, ClientID: "registered-client", ClientAuthMethod: string(oauth.AuthClientSecretBasic)}
	public := grant
	public.ClientID, public.ClientAuthMethod = "dynamic-client", string(oauth.AuthNone)
	elsewhere := registered
	elsewhere.Issuer = "https://auth.example.net"
	rotated := registered
	rotated.ClientID = "rotated-client"
	dynamic := config.MCPOAuth{Issuer: registered.Issuer, Client: config.MCPOAuthClientDynamic}
	cases := []struct {
		name     string
		settings config.MCPOAuth
		grant    integration.MCPGrant
		method   oauth.AuthMethod
		err      error
	}{
		{"its own registered client", registered, grant, oauth.AuthClientSecretBasic, nil},
		{"a registered client at another issuer", elsewhere, grant, "", oauth.ErrInvalidEntry},
		{"a rotated registered client", rotated, grant, "", oauth.ErrInvalidEntry},
		{"an entry that is no longer registered", dynamic, grant, "", oauth.ErrInvalidEntry},
		{"a public grant under another issuer", elsewhere, public, oauth.AuthNone, nil},
		{"a public grant of a dynamic entry", dynamic, public, oauth.AuthNone, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			client, err := oauth.GrantClient(c.settings, c.grant)
			if !errors.Is(err, c.err) || (c.err == nil && err != nil) {
				t.Fatalf("err = %v, want %v", err, c.err)
			}
			if c.err == nil && (client.ID() != c.grant.ClientID || client.Method() != c.method) {
				t.Fatalf("client %s uses %q, want %q", client.ID(), client.Method(), c.method)
			}
		})
	}
}
