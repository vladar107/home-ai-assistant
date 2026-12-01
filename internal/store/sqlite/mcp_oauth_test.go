package sqlite

import (
	"reflect"
	"testing"
	"time"

	"github.com/vladar107/home-ai-assistant/internal/integration"
)

var mcpOAuthBase = time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)

func testMCPGrant(principalID string) integration.MCPGrant {
	return integration.MCPGrant{
		PrincipalID:        principalID,
		Server:             "board",
		Resource:           "https://mcp.example.com/mcp",
		Issuer:             "https://auth.example.com/tenant",
		ClientID:           "https://client.example.org/oauth/client.json",
		ClientAuthMethod:   "none",
		Scopes:             []string{"read", "offline_access"},
		TokenEndpoint:      "https://auth.example.com/tenant/token",
		RevocationEndpoint: "https://auth.example.com/tenant/revoke",
		PrivateNetwork:     true,
		AllowedOrigins:     []string{"https://mcp.example.com", "https://auth.example.com"},
		CAFile:             "/run/secrets/home-ca.pem",
	}
}

func loadMCPGrant(t *testing.T, store *Store, principalID, server string) (integration.MCPGrant, bool) {
	t.Helper()
	grant, found, err := store.LoadMCPGrant(t.Context(), principalID, server)
	if err != nil {
		t.Fatal(err)
	}
	return grant, found
}

func TestMCPGrantRoundTripsAndIsInvisibleToAnotherPrincipal(t *testing.T) {
	t.Parallel()
	store, ctx := openTestStore(t)
	store.SetClock(func() time.Time { return mcpOAuthBase })

	saved := testMCPGrant("alice")
	saved.State, saved.StepUps, saved.RefreshedAt = integration.MCPGrantRefused, 5, mcpOAuthBase.Add(time.Hour)
	if err := store.SaveMCPGrant(ctx, saved); err != nil {
		t.Fatal(err)
	}
	want := testMCPGrant("alice")
	want.State, want.ConnectedAt = integration.MCPGrantActive, mcpOAuthBase
	got, found := loadMCPGrant(t, store, "alice", "board")
	if !found || !reflect.DeepEqual(got, want) {
		t.Fatalf("LoadMCPGrant = %+v %v, want %+v", got, found, want)
	}

	if _, found := loadMCPGrant(t, store, "bob", "board"); found {
		t.Fatal("bob loads alice's grant")
	}
	if grants, err := store.ListMCPGrants(ctx, "bob"); err != nil || len(grants) != 0 {
		t.Fatalf("ListMCPGrants(bob) = %+v %v, want none", grants, err)
	}
	if grants, err := store.ListMCPGrants(ctx, "alice"); err != nil || len(grants) != 1 || !reflect.DeepEqual(grants[0], want) {
		t.Fatalf("ListMCPGrants(alice) = %+v %v, want %+v", grants, err, want)
	}
	for _, update := range []func() (bool, error){
		func() (bool, error) { return store.DeleteMCPGrant(ctx, "bob", "board") },
		func() (bool, error) {
			return store.SetMCPGrantState(ctx, "bob", "board", integration.MCPGrantReconnect)
		},
		func() (bool, error) {
			return store.RecordMCPGrantRefresh(ctx, "bob", "board", []string{"write"}, mcpOAuthBase)
		},
		func() (bool, error) {
			return store.SetMCPGrantStepUp(ctx, "bob", "board", integration.MCPGrantRefused, 3, mcpOAuthBase, []string{"write"})
		},
	} {
		if changed, err := update(); err != nil || changed {
			t.Fatalf("bob's change to alice's grant = %v %v, want none", changed, err)
		}
	}
	if got, _ := loadMCPGrant(t, store, "alice", "board"); !reflect.DeepEqual(got, want) {
		t.Fatalf("alice's grant changed to %+v", got)
	}

	bob := testMCPGrant("bob")
	bob.RevocationEndpoint, bob.PrivateNetwork, bob.Scopes, bob.AllowedOrigins, bob.CAFile = "", false, nil, nil, ""
	if err := store.SaveMCPGrant(ctx, bob); err != nil {
		t.Fatal(err)
	}
	gotBob, _ := loadMCPGrant(t, store, "bob", "board")
	if gotBob.RevocationEndpoint != "" || gotBob.PrivateNetwork || len(gotBob.Scopes) != 0 || len(gotBob.AllowedOrigins) != 0 || gotBob.CAFile != "" {
		t.Fatalf("bob's grant = %+v, want no revocation endpoint, allowance, CA file or scopes", gotBob)
	}

	if deleted, err := store.DeleteMCPGrant(ctx, "alice", "board"); err != nil || !deleted {
		t.Fatalf("DeleteMCPGrant = %v %v", deleted, err)
	}
	if _, found := loadMCPGrant(t, store, "alice", "board"); found {
		t.Fatal("alice's grant survives its deletion")
	}
	if _, found := loadMCPGrant(t, store, "bob", "board"); !found {
		t.Fatal("deleting alice's grant removed bob's")
	}
}

func TestMCPGrantUpdatesAndFreshConnect(t *testing.T) {
	t.Parallel()
	store, ctx := openTestStore(t)
	store.SetClock(func() time.Time { return mcpOAuthBase })
	if err := store.SaveMCPGrant(ctx, testMCPGrant("alice")); err != nil {
		t.Fatal(err)
	}

	refreshed := mcpOAuthBase.Add(50 * time.Minute)
	if changed, err := store.RecordMCPGrantRefresh(ctx, "alice", "board", []string{"read"}, refreshed); err != nil || !changed {
		t.Fatalf("RecordMCPGrantRefresh = %v %v", changed, err)
	}
	window := mcpOAuthBase.Add(2 * time.Hour)
	if changed, err := store.SetMCPGrantStepUp(ctx, "alice", "board", integration.MCPGrantNeedsMoreAccess, 2, window, []string{"read", "write"}); err != nil || !changed {
		t.Fatalf("SetMCPGrantStepUp = %v %v", changed, err)
	}
	got, _ := loadMCPGrant(t, store, "alice", "board")
	if !reflect.DeepEqual(got.Scopes, []string{"read"}) || !got.RefreshedAt.Equal(refreshed) || !reflect.DeepEqual(got.StepUpScopes, []string{"read", "write"}) ||
		got.State != integration.MCPGrantNeedsMoreAccess || got.StepUps != 2 || !got.StepUpWindowStart.Equal(window) {
		t.Fatalf("updated grant = %+v", got)
	}
	if changed, err := store.SetMCPGrantState(ctx, "alice", "board", integration.MCPGrantReconnect); err != nil || !changed {
		t.Fatalf("SetMCPGrantState = %v %v", changed, err)
	}
	if got, _ := loadMCPGrant(t, store, "alice", "board"); got.State != integration.MCPGrantReconnect || got.StepUps != 2 {
		t.Fatalf("grant after state change = %+v", got)
	}
	if _, err := store.SetMCPGrantState(ctx, "alice", "board", integration.MCPGrantState("paused")); err == nil {
		t.Fatal("an unknown state was stored")
	}
	unknownMethod := testMCPGrant("alice")
	unknownMethod.ClientAuthMethod = "private_key_jwt"
	if err := store.SaveMCPGrant(ctx, unknownMethod); err == nil {
		t.Fatal("an unknown client authentication method was stored")
	}

	reconnected := mcpOAuthBase.Add(24 * time.Hour)
	store.SetClock(func() time.Time { return reconnected })
	again := testMCPGrant("alice")
	again.ClientID, again.ClientAuthMethod = "client-registered-2", "client_secret_post"
	if err := store.SaveMCPGrant(ctx, again); err != nil {
		t.Fatal(err)
	}
	want := again
	want.State, want.ConnectedAt = integration.MCPGrantActive, reconnected
	want.StepUps, want.StepUpWindowStart = 2, window
	if got, _ := loadMCPGrant(t, store, "alice", "board"); !reflect.DeepEqual(got, want) {
		t.Fatalf("reconnected grant = %+v, want %+v", got, want)
	}
}

// A reconnect keeps the count of requests for more access while their window is open, so a server
// cannot loop the user through consent, and starts it afresh once the window has passed.
func TestMCPGrantReconnectKeepsTheStepUpWindowUntilItPasses(t *testing.T) {
	t.Parallel()
	store, ctx := openTestStore(t)
	now := mcpOAuthBase
	store.SetClock(func() time.Time { return now })
	if err := store.SaveMCPGrant(ctx, testMCPGrant("alice")); err != nil {
		t.Fatal(err)
	}
	window := mcpOAuthBase.Add(time.Hour)
	if _, err := store.SetMCPGrantStepUp(ctx, "alice", "board", integration.MCPGrantRefused, 3, window, []string{"read", "write"}); err != nil {
		t.Fatal(err)
	}

	now = window.Add(integration.MCPStepUpWindow - time.Millisecond)
	if err := store.SaveMCPGrant(ctx, testMCPGrant("alice")); err != nil {
		t.Fatal(err)
	}
	got, _ := loadMCPGrant(t, store, "alice", "board")
	if got.State != integration.MCPGrantActive || got.StepUps != 3 || !got.StepUpWindowStart.Equal(window) || got.StepUpScopes != nil {
		t.Fatalf("grant reconnected inside the window = %+v", got)
	}

	now = window.Add(integration.MCPStepUpWindow)
	if err := store.SaveMCPGrant(ctx, testMCPGrant("alice")); err != nil {
		t.Fatal(err)
	}
	got, _ = loadMCPGrant(t, store, "alice", "board")
	if got.State != integration.MCPGrantActive || got.StepUps != 0 || !got.StepUpWindowStart.IsZero() {
		t.Fatalf("grant reconnected after the window = %+v", got)
	}
}

func TestMCPClientRoundTripsPerIssuerAndRedirect(t *testing.T) {
	t.Parallel()
	store, ctx := openTestStore(t)
	store.SetClock(func() time.Time { return mcpOAuthBase })
	const issuer, otherIssuer = "https://auth.example.com", "https://auth.example.org"
	const redirect, otherRedirect = "http://127.0.0.1:8765/mcp/callback", "http://127.0.0.1:8766/mcp/callback"
	for _, client := range []integration.MCPClient{
		{Issuer: issuer, RedirectURI: redirect, ClientID: "client-a"},
		{Issuer: issuer, RedirectURI: otherRedirect, ClientID: "client-b"},
		{Issuer: otherIssuer, RedirectURI: redirect, ClientID: "client-c"},
	} {
		if err := store.SaveMCPClient(ctx, client); err != nil {
			t.Fatal(err)
		}
	}
	for _, want := range []integration.MCPClient{
		{Issuer: issuer, RedirectURI: redirect, ClientID: "client-a", RegisteredAt: mcpOAuthBase},
		{Issuer: issuer, RedirectURI: otherRedirect, ClientID: "client-b", RegisteredAt: mcpOAuthBase},
		{Issuer: otherIssuer, RedirectURI: redirect, ClientID: "client-c", RegisteredAt: mcpOAuthBase},
	} {
		got, found, err := store.LoadMCPClient(ctx, want.Issuer, want.RedirectURI)
		if err != nil || !found || got != want {
			t.Fatalf("LoadMCPClient = %+v %v %v, want %+v", got, found, err, want)
		}
	}
	if _, found, err := store.LoadMCPClient(ctx, otherIssuer, otherRedirect); err != nil || found {
		t.Fatalf("an unregistered pair loads: %v %v", found, err)
	}

	later := mcpOAuthBase.Add(time.Hour)
	store.SetClock(func() time.Time { return later })
	if err := store.SaveMCPClient(ctx, integration.MCPClient{Issuer: issuer, RedirectURI: redirect, ClientID: "client-a2"}); err != nil {
		t.Fatal(err)
	}
	if deleted, err := store.DeleteMCPClient(ctx, issuer, redirect, "client-a"); err != nil || deleted {
		t.Fatalf("deleting the replaced client = %v %v, want nothing deleted", deleted, err)
	}
	want := integration.MCPClient{Issuer: issuer, RedirectURI: redirect, ClientID: "client-a2", RegisteredAt: later}
	if got, found, err := store.LoadMCPClient(ctx, issuer, redirect); err != nil || !found || got != want {
		t.Fatalf("LoadMCPClient = %+v %v %v, want %+v", got, found, err, want)
	}
	if deleted, err := store.DeleteMCPClient(ctx, issuer, redirect, "client-a2"); err != nil || !deleted {
		t.Fatalf("DeleteMCPClient = %v %v", deleted, err)
	}
	if _, found, _ := store.LoadMCPClient(ctx, issuer, redirect); found {
		t.Fatal("the deleted client still loads")
	}
	if _, found, _ := store.LoadMCPClient(ctx, issuer, otherRedirect); !found {
		t.Fatal("deleting one redirect's client removed another's")
	}
}
