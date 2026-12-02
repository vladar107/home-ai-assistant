package mcp_test

import (
	"context"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/vladar107/home-ai-assistant/internal/config"
	"github.com/vladar107/home-ai-assistant/internal/connectors/mcp"
	"github.com/vladar107/home-ai-assistant/internal/connectors/mcp/oauth"
	"github.com/vladar107/home-ai-assistant/internal/integration"
	"github.com/vladar107/home-ai-assistant/internal/testutil/mcpsim"
	"github.com/vladar107/home-ai-assistant/internal/testutil/oauthsim"
)

// failingGrants fails saving a grant row on demand, as a full disk would.
type failingGrants struct {
	integration.MCPGrants
	failSave atomic.Bool
}

func (g *failingGrants) SaveMCPGrant(ctx context.Context, grant integration.MCPGrant) error {
	if g.failSave.Load() {
		return errors.New("saving the grant failed")
	}
	return g.MCPGrants.SaveMCPGrant(ctx, grant)
}

// failingRepository fails removing a connection record on demand.
type failingRepository struct {
	integration.Repository
	failDelete atomic.Bool
}

func (r *failingRepository) DeleteIntegrationConnection(ctx context.Context, principalID, name string) (bool, error) {
	if r.failDelete.Load() {
		return false, errors.New("removing the connection record failed")
	}
	return r.Repository.DeleteIntegrationConnection(ctx, principalID, name)
}

// registeredEntry is the entry as the operator's registered client with secret, which the
// authorization server knows.
func (w *flowWorld) registeredEntry(clientID, secret string) config.MCPServer {
	w.t.Helper()
	secretFile := filepath.Join(w.t.TempDir(), "client-secret")
	if err := os.WriteFile(secretFile, []byte(secret), 0o600); err != nil {
		w.t.Fatal(err)
	}
	w.as.AddClient(oauthsim.Client{ID: clientID, Secret: secret, RedirectURIs: []string{oauthsim.RedirectURL}})
	settings := *w.server.OAuth
	settings.Client, settings.ClientID, settings.ClientSecretFile = config.MCPOAuthClientRegistered, clientID, secretFile
	entry := w.server
	entry.OAuth = &settings
	return entry
}

func TestOAuthStaleRegisteredGrantNeverSendsTheEntrysSecret(t *testing.T) {
	cases := []struct {
		name   string
		change func(*flowWorld) config.MCPServer
	}{
		{"another issuer", func(w *flowWorld) config.MCPServer {
			moved := w.registeredEntry("registered-client", oauthsim.Marker+"-other-secret")
			moved.OAuth.Issuer = rehost(w.t, w.as.OnOtherPort(w.as.Issuer()), "auth.example.org")
			return moved
		}},
		{"a rotated client at the same issuer", func(w *flowWorld) config.MCPServer {
			return w.registeredEntry("rotated-client", oauthsim.Marker+"-rotated-secret")
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			w := newFlowWorld(t, "auth.example.org")
			w.rebuild(w.registeredEntry("registered-client", oauthsim.ClientSecret))
			w.connect("alice")
			if row, _ := w.row("alice"); row.ClientAuthMethod != string(oauth.AuthClientSecretBasic) {
				t.Fatalf("the registered client authenticated with %q", row.ClientAuthMethod)
			}
			tokenRequests, sent := len(w.as.TokenRequests()), len(w.sim.Requests())

			w.rebuild(c.change(w))
			if status := w.status("alice"); status.Grant != mcp.GrantStale || status.State != mcp.StateNeedsReconnect {
				t.Fatalf("status %+v", status)
			}
			if got := w.execute("alice", "forecast"); !got.IsError {
				t.Fatalf("a call with a stale grant = %+v", got)
			}
			disconnected, err := w.service.DisconnectOAuth(w.ctx, "alice", oauthServer)
			if err != nil || !disconnected.Removed || disconnected.Revocation != mcp.RevocationFailed {
				t.Fatalf("DisconnectOAuth = %+v, %v", disconnected, err)
			}
			if len(w.as.RequestsTo(oauthsim.RevocationPath)) != 0 || len(w.as.TokenRequests()) != tokenRequests || len(w.sim.Requests()) != sent {
				t.Fatal("the stale registered grant was sent somewhere")
			}
		})
	}
}

func TestOAuthReconnectRevokesTheReplacedGrantOnItsRecordedTerms(t *testing.T) {
	t.Run("same issuer and client", func(t *testing.T) {
		w := newFlowWorld(t, "auth.example.org")
		w.connect("alice")
		w.connect("alice")
		if revocations := w.as.Revocations(); len(revocations) != 0 {
			t.Fatalf("%d revocations; a grant the new one supersedes was revoked", len(revocations))
		}
		if got := w.call("alice", "forecast"); got.IsError {
			t.Fatalf("the new grant does not work: %+v", got)
		}
	})
	t.Run("stale grant of another issuer", func(t *testing.T) {
		w := newFlowWorld(t, "auth.example.org")
		w.connect("alice")
		old, _ := w.held("alice")

		// The authorization server moves to its other port under a new issuer.
		issuer := rehost(t, w.as.OnOtherPort(w.as.Issuer()), "auth.example.org")
		moveEndpoint := func(loopback string) string { return rehost(t, w.as.OnOtherPort(loopback), "auth.example.org") }
		w.as.EditMetadata(func(m *oauthsim.Metadata) {
			m.Issuer = issuer
			m.AuthorizationEndpoint = moveEndpoint(w.as.AuthorizationEndpoint())
			m.TokenEndpoint = moveEndpoint(w.as.TokenEndpoint())
			m.RevocationEndpoint = moveEndpoint(w.as.RevocationEndpoint())
			m.RegistrationEndpoint = moveEndpoint(w.as.RegistrationEndpoint())
		})
		w.simOAuth.AuthorizationServers = []string{issuer}
		w.sim.EnableOAuth(w.simOAuth)
		moved := w.server
		settings := *w.server.OAuth
		settings.Issuer = issuer
		moved.OAuth = &settings
		w.issuer = issuer
		w.rebuild(moved)
		w.connect("alice")
		revocations := w.as.Revocations()
		if len(revocations) != 1 || revocations[0].Token != old.RefreshToken || !revocations[0].Known {
			t.Fatalf("%d revocations; the stale grant was not revoked", len(revocations))
		}
		if got := w.call("alice", "forecast"); got.IsError {
			t.Fatalf("the new grant does not work: %+v", got)
		}
		for _, request := range w.as.RequestsTo(oauthsim.RevocationPath) {
			if request.OtherPort {
				t.Fatal("the stale grant was revoked at the new grant's endpoint")
			}
		}
	})
}

func TestOAuthAKeyEntryRevokesAndRemovesTheGrantItReplaces(t *testing.T) {
	w := newFlowWorld(t, "auth.example.org")
	plain := mcpsim.New(t)
	plain.SetTools(weatherTools(), 0)
	keyed := config.MCPServer{
		Name: oauthServer, Title: "Board", URL: plain.URL(), Auth: config.MCPAuthKey,
		KeyHeader: "Authorization", KeyPrefix: "Bearer ", Tools: allow("forecast"),
	}

	w.connect("alice")
	first, _ := w.held("alice")
	w.rebuild(keyed)
	if _, err := w.service.Disconnect(w.ctx, "alice", oauthServer); err != nil {
		t.Fatal(err)
	}
	if revocations := w.as.Revocations(); len(revocations) != 1 || revocations[0].Token != first.RefreshToken || !revocations[0].Known {
		t.Fatal("the key Disconnect did not revoke the grant")
	}
	if _, found := w.row("alice"); found {
		t.Fatal("the key Disconnect left the grant row")
	}

	w.rebuild(w.server)
	w.connect("alice")
	second, _ := w.held("alice")
	w.rebuild(keyed)
	if _, err := w.service.Connect(w.ctx, "alice", oauthServer, aliceKey); err != nil {
		t.Fatal(err)
	}
	if revocations := w.as.Revocations(); len(revocations) != 2 || revocations[1].Token != second.RefreshToken || !revocations[1].Known {
		t.Fatal("the key Connect did not revoke the grant")
	}
	if _, found := w.row("alice"); found {
		t.Fatal("the key Connect left the grant row")
	}
	if key, found, err := w.credentials.Read("alice", mcp.IntegrationName(oauthServer)); err != nil || !found || key != aliceKey {
		t.Fatalf("the key was not stored: %v %v", found, err)
	}
	for _, request := range plain.Requests() {
		if strings.Contains(request.Header.Get("Authorization"), oauthsim.Marker) {
			t.Fatal("a grant's token reached the key server")
		}
	}
}

func TestOAuthReconnectHoldsAChallengeToTheMaximum(t *testing.T) {
	w := newFlowWorld(t, "auth.example.org")
	w.connect("alice")

	w.simOAuth.Scopes = []string{"write"}
	w.sim.EnableOAuth(w.simOAuth)
	link, err := url.Parse(w.begin("alice"))
	if err != nil {
		t.Fatal(err)
	}
	if got := link.Query().Get("scope"); got != "read write" {
		t.Fatalf("the reconnect asks for %q", got)
	}

	w.simOAuth.Scopes = []string{"admin"}
	w.sim.EnableOAuth(w.simOAuth)
	if _, err := w.service.BeginAuthorization(w.ctx, "alice", oauthServer); !errors.Is(err, oauth.ErrScopeExceeded) {
		t.Fatalf("a reconnect challenged beyond the maximum = %v", err)
	}
}

func TestOAuthReconnectAsksForTheScopesTheServerNowNames(t *testing.T) {
	w := newFlowWorld(t, "auth.example.org")
	w.connect("alice")

	w.simOAuth.ScopesSupported = []string{"read", "write"}
	w.sim.EnableOAuth(w.simOAuth)
	link, err := url.Parse(w.begin("alice"))
	if err != nil {
		t.Fatal(err)
	}
	if got := link.Query().Get("scope"); got != "read write" {
		t.Fatalf("the reconnect asks for %q", got)
	}
}

func TestOAuthConcurrentPastesExchangeOnce(t *testing.T) {
	w := newFlowWorld(t, "auth.example.org")
	address := w.browse(w.begin("alice"))
	results := make([]mcp.PasteResult, 2)
	var wg sync.WaitGroup
	for i := range results {
		wg.Go(func() {
			result, err := w.service.CompletePaste(w.ctx, "alice", address)
			if err != nil {
				t.Error(err)
			}
			results[i] = result
		})
	}
	wg.Wait()
	outcomes := []mcp.PasteOutcome{results[0].Outcome, results[1].Outcome}
	slices.Sort(outcomes)
	if !slices.Equal(outcomes, []mcp.PasteOutcome{mcp.PasteConnected, mcp.PasteNone}) {
		t.Fatalf("outcomes %v", outcomes)
	}
	if got := len(w.as.TokenRequests()); got != 1 {
		t.Fatalf("%d token requests for one address", got)
	}
}

func TestOAuthGrantThatCannotBeSavedIsRemovedAndRevoked(t *testing.T) {
	w := newFlowWorld(t, "auth.example.org")
	w.connect("alice")
	old, _ := w.held("alice")
	kept, _ := w.row("alice")

	w.grants.failSave.Store(true)
	result, err := w.service.CompletePaste(w.ctx, "alice", w.browse(w.begin("alice")))
	if err == nil || result.Outcome != mcp.PasteFailed {
		t.Fatalf("CompletePaste = %+v, %v", result, err)
	}
	if _, found := w.held("alice"); found {
		t.Fatal("the credential record of the unsaved grant is still there")
	}
	if row, _ := w.row("alice"); row.ClientID != kept.ClientID || !row.ConnectedAt.Equal(kept.ConnectedAt) {
		t.Fatal("the earlier grant row changed")
	}
	revocations := w.as.Revocations()
	if len(revocations) != 2 || !revocations[0].Known ||
		revocations[0].TokenTypeHint != oauth.HintRefreshToken || revocations[1].TokenTypeHint != oauth.HintAccessToken {
		t.Fatalf("%d revocations, want the new refresh and access tokens alone", len(revocations))
	}
	if !w.as.RefreshTokenLive(old.RefreshToken) {
		t.Fatal("the replaced grant of the same issuer and client was revoked")
	}
	if status := w.status("alice"); status.Grant != mcp.GrantReconnect {
		t.Fatalf("status %+v", status)
	}
}
