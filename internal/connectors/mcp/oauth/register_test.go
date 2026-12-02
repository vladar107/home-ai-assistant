package oauth_test

import (
	"bytes"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/vladar107/home-ai-assistant/internal/connectors/mcp/oauth"
	"github.com/vladar107/home-ai-assistant/internal/integration"
	"github.com/vladar107/home-ai-assistant/internal/store/sqlite"
	"github.com/vladar107/home-ai-assistant/internal/testutil"
	"github.com/vladar107/home-ai-assistant/internal/testutil/oauthsim"
)

const registeredClientName = "home agent test client"

// registry is a discovered dynamic world with the household's stored registrations.
type registry struct {
	*flow
	store     *sqlite.Store
	registrar *oauth.Registrar
}

func newRegistry(t *testing.T) *registry {
	t.Helper()
	store := testutil.OpenStore(t, filepath.Join(t.TempDir(), "home-agent.db"))
	t.Cleanup(func() { _ = store.Close() })
	return &registry{flow: newFlow(t, nil), store: store, registrar: oauth.NewRegistrar(store, registeredClientName, slog.New(slog.DiscardHandler))}
}

// connect plays one user's Connect: the household's client, consent, and the code exchange, with
// a failed exchange handed to the registrar.
func (r *registry) connect() (oauth.ClientAuth, *oauth.Pending, oauth.Tokens, error) {
	r.t.Helper()
	client, err := r.registrar.Client(r.t.Context(), r.guard, r.found, oauthsim.RedirectURL)
	if err != nil {
		return oauth.ClientAuth{}, nil, oauth.Tokens{}, err
	}
	r.client = client
	pending := r.begin(nil)
	tokens, err := r.complete(pending, r.browse(pending))
	if err != nil {
		return client, pending, oauth.Tokens{}, r.registrar.ExchangeFailed(r.t.Context(), pending, err)
	}
	return client, pending, tokens, nil
}

func (r *registry) stored(issuer, redirect string) (integration.MCPClient, bool) {
	r.t.Helper()
	row, found, err := r.store.LoadMCPClient(r.t.Context(), issuer, redirect)
	if err != nil {
		r.t.Fatal(err)
	}
	return row, found
}

// refresh refreshes a grant at the token endpoint as the public client clientID.
func (r *registry) refresh(clientID, refreshToken string) int {
	r.t.Helper()
	form := url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {refreshToken},
		"resource":      {r.found.Resource},
		"client_id":     {clientID},
	}
	response, err := r.guard.Client().PostForm(r.found.TokenEndpoint, form)
	if err != nil {
		r.t.Fatal(err)
	}
	_ = response.Body.Close()
	return response.StatusCode
}

func TestDynamicRegistrationIsSharedByUsers(t *testing.T) {
	t.Parallel()
	r := newRegistry(t)
	first, _, _, err := r.connect()
	if err != nil {
		t.Fatal(err)
	}
	second, _, _, err := r.connect()
	if err != nil {
		t.Fatal(err)
	}
	restarted, err := oauth.NewRegistrar(r.store, registeredClientName, slog.New(slog.DiscardHandler)).Client(t.Context(), r.guard, r.found, oauthsim.RedirectURL)
	if err != nil {
		t.Fatal(err)
	}

	registrations := r.as.Registrations()
	if len(registrations) != 1 || registrations[0].Status != http.StatusCreated {
		t.Fatalf("registrations = %+v, want one", registrations)
	}
	clientID := registrations[0].ClientID
	for _, client := range []oauth.ClientAuth{first, second, restarted} {
		if client.ID() != clientID || client.Method() != oauth.AuthNone {
			t.Fatalf("client %s uses %q, want the registered %s with none", client.ID(), client.Method(), clientID)
		}
	}
	want := map[string]any{
		"redirect_uris":              []any{oauthsim.RedirectURL},
		"token_endpoint_auth_method": "none",
		"grant_types":                []any{"authorization_code", "refresh_token"},
		"response_types":             []any{"code"},
		"application_type":           "native",
		"client_name":                registeredClientName,
	}
	if !reflect.DeepEqual(registrations[0].Request, want) {
		t.Fatalf("registration request = %v, want %v", registrations[0].Request, want)
	}
	for _, request := range r.as.TokenRequests() {
		if request.ClientID != clientID || request.AuthMethod != "none" || request.Status != http.StatusOK {
			t.Fatalf("token request %+v, want the registered public client", request)
		}
	}
	if row, found := r.stored(r.issuer, oauthsim.RedirectURL); !found || row.ClientID != clientID || row.RegisteredAt.IsZero() {
		t.Fatalf("stored registration = %+v (found %v), want %s", row, found, clientID)
	}
}

func TestChangedIssuerOrRedirectRegistersAnew(t *testing.T) {
	t.Parallel()
	r := newRegistry(t)
	original, err := r.registrar.Client(t.Context(), r.guard, r.found, oauthsim.RedirectURL)
	if err != nil {
		t.Fatal(err)
	}
	originalIssuer := r.issuer

	r.moveIssuer("client.example.org")
	r.settings.Issuer = r.issuer
	r.config.AuthorizationServers = []string{r.issuer}
	moved, err := r.discover()
	if err != nil {
		t.Fatal(err)
	}
	guard, err := oauth.NewGuard(r.serverURL, r.settings, r.base)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(guard.CloseIdleConnections)
	atMoved, err := r.registrar.Client(t.Context(), guard, moved, oauthsim.RedirectURL)
	if err != nil {
		t.Fatal(err)
	}
	const otherRedirect = "http://127.0.0.1:53683/mcp/oauth/callback"
	atOtherRedirect, err := r.registrar.Client(t.Context(), guard, moved, otherRedirect)
	if err != nil {
		t.Fatal(err)
	}

	if registrations := r.as.Registrations(); len(registrations) != 3 {
		t.Fatalf("registrations = %d, want one per issuer and redirect", len(registrations))
	}
	ids := map[string]bool{original.ID(): true, atMoved.ID(): true, atOtherRedirect.ID(): true}
	if len(ids) != 3 {
		t.Fatalf("client IDs %v are not distinct", ids)
	}
	for _, c := range []struct {
		issuer, redirect string
		client           oauth.ClientAuth
	}{
		{originalIssuer, oauthsim.RedirectURL, original},
		{r.issuer, oauthsim.RedirectURL, atMoved},
		{r.issuer, otherRedirect, atOtherRedirect},
	} {
		if row, found := r.stored(c.issuer, c.redirect); !found || row.ClientID != c.client.ID() {
			t.Fatalf("stored registration for %s %s = %+v (found %v), want %s", c.issuer, c.redirect, row, found, c.client.ID())
		}
	}
}

func TestInvalidClientDuringConnectReplacesTheRegistration(t *testing.T) {
	t.Parallel()
	r := newRegistry(t)
	old, _, grant, err := r.connect()
	if err != nil {
		t.Fatal(err)
	}

	r.as.FailNextTokens(oauthsim.FaultInvalidClient)
	_, stale, _, err := r.connect()
	if !errors.Is(err, oauth.ErrRegistrationDropped) || oauth.ClassOf(err) != oauth.ClassInvalidClient {
		t.Fatalf("err = %v (%s), want the registration dropped", err, oauth.ClassOf(err))
	}
	assertClean(t, err)
	if _, found := r.stored(r.issuer, oauthsim.RedirectURL); found {
		t.Fatal("the refused registration is still stored")
	}

	renewed, _, _, err := r.connect()
	if err != nil {
		t.Fatal(err)
	}
	if renewed.ID() == old.ID() {
		t.Fatalf("the next Connect reused the refused client %s", old.ID())
	}
	if registrations := r.as.Registrations(); len(registrations) != 2 || registrations[1].ClientID != renewed.ID() {
		t.Fatalf("registrations = %+v, want a second one for the next Connect", registrations)
	}

	if err := r.registrar.ExchangeFailed(t.Context(), stale, oauth.ErrInvalidClient); !errors.Is(err, oauth.ErrRegistrationDropped) {
		t.Fatalf("a late invalid_client gave %v", err)
	}
	if row, found := r.stored(r.issuer, oauthsim.RedirectURL); !found || row.ClientID != renewed.ID() {
		t.Fatalf("a late invalid_client for the old client took the new registration: %+v (found %v)", row, found)
	}

	if status := r.refresh(old.ID(), grant.RefreshToken); status != http.StatusOK {
		t.Fatalf("the earlier user's grant refreshed with %d", status)
	}
	requests := r.as.TokenRequests()
	if last := requests[len(requests)-1]; last.GrantType != "refresh_token" || last.ClientID != old.ID() {
		t.Fatalf("refresh request %+v, want one as the grant's own client %s", last, old.ID())
	}
}

func TestFailingRegistrationStoreIsUnavailable(t *testing.T) {
	t.Parallel()
	r := newRegistry(t)
	_, pending, _, err := r.connect()
	if err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	registrar := oauth.NewRegistrar(r.store, registeredClientName, slog.New(slog.NewTextHandler(&logs, nil)))
	if err := r.store.Close(); err != nil {
		t.Fatal(err)
	}

	if _, err := registrar.Client(t.Context(), r.guard, r.found, oauthsim.RedirectURL); !errors.Is(err, oauth.ErrUnavailable) {
		t.Fatalf("err = %v, want unavailable", err)
	}
	if err := registrar.ExchangeFailed(t.Context(), pending, oauth.ErrInvalidClient); !errors.Is(err, oauth.ErrRegistrationDropped) {
		t.Fatalf("a failed delete gave %v, want the registration dropped", err)
	}
	if got := strings.Count(logs.String(), "mcp.oauth.registration.store_failed"); got != 2 {
		t.Fatalf("store failures logged %d times, want 2:\n%s", got, logs.String())
	}
	if len(r.as.Registrations()) != 1 {
		t.Fatal("a failed load registered anew")
	}
}

func TestOtherExchangeFailuresKeepTheRegistration(t *testing.T) {
	t.Parallel()
	r := newRegistry(t)
	r.as.FailNextTokens(oauthsim.FaultInvalidGrant)
	client, _, _, err := r.connect()
	if !errors.Is(err, oauth.ErrInvalidGrant) {
		t.Fatalf("err = %v, want invalid_grant as it is", err)
	}
	if row, found := r.stored(r.issuer, oauthsim.RedirectURL); !found || row.ClientID != client.ID() {
		t.Fatalf("stored registration = %+v (found %v), want it kept", row, found)
	}
}

func TestRefusedRegistrationsSaveNothing(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		reply oauthsim.RegistrationReply
	}{
		{"a client secret", oauthsim.RegistrationWithSecret},
		{"another authentication method", oauthsim.RegistrationOtherMethod},
		{"a refused request", oauthsim.RegistrationRefused},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r := newRegistry(t)
			r.as.SetRegistration(c.reply)
			_, err := r.registrar.Client(t.Context(), r.guard, r.found, oauthsim.RedirectURL)
			if !errors.Is(err, oauth.ErrDynamicUnsupported) || oauth.ClassOf(err) != oauth.ClassDynamicUnsupported {
				t.Fatalf("err = %v (%s), want dynamic_unsupported", err, oauth.ClassOf(err))
			}
			assertClean(t, err)
			if _, found := r.stored(r.issuer, oauthsim.RedirectURL); found {
				t.Fatal("a refused registration was saved")
			}
		})
	}
}

func TestRegistrationAnswers(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		status int
		body   string
		want   error
	}{
		{"no authentication method named", http.StatusCreated, `{"client_id":"canned-client","registration_access_token":"` + oauthsim.Marker + `"}`, nil},
		{"200 instead of 201", http.StatusOK, `{"client_id":"canned-client","token_endpoint_auth_method":"none"}`, nil},
		{"no client ID", http.StatusCreated, `{"token_endpoint_auth_method":"none"}`, oauth.ErrMalformed},
		{"a client ID with a space", http.StatusCreated, `{"client_id":"canned client"}`, oauth.ErrMalformed},
		{"an oversized client ID", http.StatusCreated, `{"client_id":"` + strings.Repeat("c", 2049) + `"}`, oauth.ErrMalformed},
		{"not JSON", http.StatusCreated, oauthsim.Marker, oauth.ErrMalformed},
		{"a secret of another type", http.StatusCreated, `{"client_id":"canned-client","client_secret":42}`, oauth.ErrMalformed},
		{"no content", http.StatusNoContent, "", oauth.ErrMalformed},
		{"initial access token required", http.StatusUnauthorized, `{"error":"invalid_token","error_description":"` + oauthsim.ErrorDescription + `"}`, oauth.ErrDynamicUnsupported},
		{"server error", http.StatusServiceUnavailable, oauthsim.ErrorDescription, oauth.ErrUnavailable},
		{"oversized", http.StatusCreated, `{"client_id":"canned-client","pad":"` + strings.Repeat("x", oauth.MaximumResponseBytes) + `"}`, oauth.ErrTooLarge},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			guard, endpoint := cannedEndpoint(t, c.status, c.body)
			store := testutil.OpenStore(t, filepath.Join(t.TempDir(), "home-agent.db"))
			t.Cleanup(func() { _ = store.Close() })
			discovery := oauth.Discovery{Issuer: "https://auth.example.org", RegistrationEndpoint: endpoint}
			client, err := oauth.NewRegistrar(store, registeredClientName, slog.New(slog.DiscardHandler)).Client(t.Context(), guard, discovery, oauthsim.RedirectURL)
			if c.want == nil {
				if err != nil || client.ID() != "canned-client" {
					t.Fatalf("client %s, err %v, want canned-client", client.ID(), err)
				}
				return
			}
			if !errors.Is(err, c.want) {
				t.Fatalf("err = %v (%s), want %v", err, oauth.ClassOf(err), c.want)
			}
			assertClean(t, err)
			if _, found, err := store.LoadMCPClient(t.Context(), discovery.Issuer, oauthsim.RedirectURL); err != nil || found {
				t.Fatalf("a failed registration was saved (err %v)", err)
			}
		})
	}
}

func TestNoRegistrationEndpointIsDynamicUnsupported(t *testing.T) {
	t.Parallel()
	r := newRegistry(t)
	found := r.found
	found.RegistrationEndpoint = ""
	if _, err := r.registrar.Client(t.Context(), r.guard, found, oauthsim.RedirectURL); !errors.Is(err, oauth.ErrDynamicUnsupported) {
		t.Fatalf("err = %v, want dynamic_unsupported", err)
	}
	if registrations := r.as.Registrations(); len(registrations) != 0 {
		t.Fatalf("registrations = %d, want none", len(registrations))
	}
}

func TestConcurrentFirstConnectsRegisterOnce(t *testing.T) {
	t.Parallel()
	r := newRegistry(t)
	const callers = 8
	ids := make([]string, callers)
	errs := make([]error, callers)
	var wg sync.WaitGroup
	for i := range callers {
		wg.Go(func() {
			client, err := r.registrar.Client(t.Context(), r.guard, r.found, oauthsim.RedirectURL)
			ids[i], errs[i] = client.ID(), err
		})
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		t.Fatal(err)
	}
	registrations := r.as.Registrations()
	if len(registrations) != 1 {
		t.Fatalf("registrations = %d, want one", len(registrations))
	}
	for _, id := range ids {
		if id != registrations[0].ClientID {
			t.Fatalf("client IDs %v, want all %s", ids, registrations[0].ClientID)
		}
	}
}
