package oauth_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/vladar107/home-ai-assistant/internal/config"
	"github.com/vladar107/home-ai-assistant/internal/connectors/mcp/oauth"
	"github.com/vladar107/home-ai-assistant/internal/testutil/oauthsim"
)

func TestOverBroadGrantIsRevokedAndRefused(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name             string
		refreshTokens    bool
		revocationStatus int
		wantHints        []string
		wantRevocation   error
	}{
		{"both tokens are revoked", true, 0, []string{oauth.HintRefreshToken, oauth.HintAccessToken}, nil},
		{"without a refresh token, the access token is revoked", false, 0, []string{oauth.HintAccessToken}, nil},
		{"a failed revocation is reported", true, http.StatusServiceUnavailable, []string{oauth.HintRefreshToken, oauth.HintAccessToken}, oauth.ErrUnavailable},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := newFlow(t, nil)
			f.as.SetExtraScopes("admin")
			f.as.SetRefreshTokens(c.refreshTokens)
			f.as.SetRevocationStatus(c.revocationStatus)
			pending := f.begin(markedRandom())
			_, err := f.complete(pending, f.browse(pending))
			if !errors.Is(err, oauth.ErrScopeExceeded) || oauth.ClassOf(err) != oauth.ClassScopeExceeded {
				t.Fatalf("err = %v, want scope_exceeded", err)
			}
			assertClean(t, err)
			var excess *oauth.ScopeError
			if !errors.As(err, &excess) || !reflect.DeepEqual(excess.Excess, []string{"admin"}) {
				t.Fatalf("excess = %+v, want admin", excess)
			}
			if excess.Revocation != c.wantRevocation {
				t.Fatalf("revocation outcome = %v, want %v", excess.Revocation, c.wantRevocation)
			}
			assertClean(t, excess.Revocation)
			var hints []string
			for _, revocation := range f.as.Revocations() {
				if revocation.ClientID != oauthsim.ClientID {
					t.Fatalf("revoked as %q", revocation.ClientID)
				}
				hints = append(hints, revocation.TokenTypeHint)
			}
			if !reflect.DeepEqual(hints, c.wantHints) {
				t.Fatalf("revoked %v, want %v", hints, c.wantHints)
			}
			if c.wantRevocation == nil && !f.as.Revocations()[0].Known {
				t.Fatal("the first revocation named no live token")
			}
		})
	}
}

func TestResponseWithoutScopeGrantsTheRequestedSet(t *testing.T) {
	t.Parallel()
	f := newFlow(t, nil)
	f.as.SetOmitScope(true)
	pending := f.begin(nil)
	tokens, err := f.complete(pending, f.browse(pending))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(tokens.Scopes, []string{"read"}) {
		t.Fatalf("granted %v, want the requested read", tokens.Scopes)
	}
}

func TestTokenEndpointFailures(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		fault oauthsim.Fault
		want  error
	}{
		{"invalid_grant", oauthsim.FaultInvalidGrant, oauth.ErrInvalidGrant},
		{"invalid_client", oauthsim.FaultInvalidClient, oauth.ErrInvalidClient},
		{"another OAuth error", oauthsim.FaultInvalidRequest, oauth.ErrTokenRefused},
		{"rate limited", oauthsim.FaultRateLimited, oauth.ErrUnavailable},
		{"server error", oauthsim.FaultServerError, oauth.ErrUnavailable},
		{"not a token response", oauthsim.FaultMalformed, oauth.ErrTokenMalformed},
		{"not Bearer", oauthsim.FaultTokenType, oauth.ErrTokenMalformed},
		{"no access token", oauthsim.FaultNoAccessToken, oauth.ErrTokenMalformed},
		{"connection closed", oauthsim.FaultClose, oauth.ErrUnavailable},
		{"hanging", oauthsim.FaultHang, oauth.ErrUnavailable},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := newFlow(t, nil)
			f.as.FailNextTokens(c.fault)
			pending := f.begin(markedRandom())
			paste, err := oauth.ParsePaste(f.browse(pending), oauthsim.RedirectURL)
			if err != nil {
				t.Fatal(err)
			}
			code, err := pending.Verify(paste)
			if err != nil {
				t.Fatal(err)
			}
			ctx := t.Context()
			if c.fault == oauthsim.FaultHang {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, 500*time.Millisecond)
				defer cancel()
			}
			_, err = oauth.Exchange(ctx, f.guard, pending, code)
			if !errors.Is(err, c.want) {
				t.Fatalf("err = %v (%s), want %v", err, oauth.ClassOf(err), c.want)
			}
			assertClean(t, err, code)
			if requests := f.as.TokenRequests(); len(requests) != 1 {
				t.Fatalf("token requests = %d, want exactly one, never retried", len(requests))
			}
		})
	}
}

func TestRegisteredClientAuthentication(t *testing.T) {
	t.Parallel()
	const clientID = "registered-client"
	secret := oauthsim.ClientSecret + ":+/%&="
	cases := []struct {
		name       string
		secret     bool
		advertised []string
		want       oauth.AuthMethod
	}{
		{"secret, both methods listed", true, []string{"none", "client_secret_basic", "client_secret_post"}, oauth.AuthClientSecretBasic},
		{"secret, only post listed", true, []string{"none", "client_secret_post"}, oauth.AuthClientSecretPost},
		{"secret, neither listed", true, []string{"private_key_jwt"}, oauth.AuthClientSecretBasic},
		{"secret, nothing listed", true, nil, oauth.AuthClientSecretBasic},
		{"no secret", false, []string{"client_secret_basic", "client_secret_post"}, oauth.AuthNone},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := newFlow(t, func(w *world) {
				w.settings.Client = config.MCPOAuthClientRegistered
				w.settings.ClientID = clientID
				if c.secret {
					w.settings.ClientSecretFile = filepath.Join(t.TempDir(), "client-secret")
					if err := os.WriteFile(w.settings.ClientSecretFile, []byte(secret+"\n"), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				w.as.EditMetadata(func(m *oauthsim.Metadata) { m.TokenEndpointAuthMethodsSupported = c.advertised })
			})
			registered := oauthsim.Client{ID: clientID, AuthMethod: string(c.want), RedirectURIs: []string{oauthsim.RedirectURL}}
			if c.secret {
				registered.Secret = secret
			}
			f.as.AddClient(registered)
			client, err := oauth.RegisteredClient(f.settings, f.found.TokenEndpointAuthMethods)
			if err != nil {
				t.Fatal(err)
			}
			if client.ID() != clientID || client.Method() != c.want {
				t.Fatalf("client %s uses %q, want %q", client.ID(), client.Method(), c.want)
			}
			if printed := fmt.Sprintf("%v %+v %#v %s", client, client, client, client); strings.Contains(printed, oauthsim.Marker) {
				t.Fatalf("the client prints its secret: %s", printed)
			}
			f.client = client

			pending := f.begin(nil)
			tokens, err := f.complete(pending, f.browse(pending))
			if err != nil {
				t.Fatal(err)
			}
			requests := f.as.TokenRequests()
			if len(requests) != 1 || requests[0].AuthMethod != string(c.want) || requests[0].Status != http.StatusOK {
				t.Fatalf("token requests = %+v, want one authenticated by %s", requests, c.want)
			}

			if err := oauth.Revoke(t.Context(), f.guard, f.found.RevocationEndpoint, client, tokens.RefreshToken, oauth.HintRefreshToken); err != nil {
				t.Fatal(err)
			}
			if revocations := f.as.Revocations(); len(revocations) != 1 || !revocations[0].Known {
				t.Fatalf("revocations = %+v, want the refresh token revoked", revocations)
			}
			if _, live := f.as.Introspect(tokens.AccessToken); live {
				t.Fatal("the access token outlived its revoked grant")
			}
		})
	}
}

func TestRegisteredClientNeedsAReadableSecret(t *testing.T) {
	t.Parallel()
	settings := config.MCPOAuth{Client: config.MCPOAuthClientRegistered, ClientID: "registered-client"}
	settings.ClientSecretFile = filepath.Join(t.TempDir(), "missing")
	if _, err := oauth.RegisteredClient(settings, nil); !errors.Is(err, oauth.ErrInvalidEntry) {
		t.Fatalf("a missing secret file gave %v", err)
	}
	settings.ClientSecretFile = filepath.Join(t.TempDir(), "blank")
	if err := os.WriteFile(settings.ClientSecretFile, []byte(" \n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := oauth.RegisteredClient(settings, nil); !errors.Is(err, oauth.ErrInvalidEntry) {
		t.Fatalf("a blank secret file gave %v", err)
	}
}

func TestRevocationFailuresAreClasses(t *testing.T) {
	t.Parallel()
	f := newFlow(t, nil)
	tokens := f.as.Issue(oauthsim.ClientID, f.serverURL, "read")
	endpoint := f.found.RevocationEndpoint

	f.as.SetRevocationStatus(http.StatusServiceUnavailable)
	err := oauth.Revoke(t.Context(), f.guard, endpoint, f.client, tokens.RefreshToken, oauth.HintRefreshToken)
	if !errors.Is(err, oauth.ErrUnavailable) {
		t.Fatalf("a 503 gave %v", err)
	}
	assertClean(t, err)

	f.as.SetRevocationStatus(http.StatusBadRequest)
	err = oauth.Revoke(t.Context(), f.guard, endpoint, f.client, tokens.RefreshToken, oauth.HintRefreshToken)
	if !errors.Is(err, oauth.ErrRevocation) {
		t.Fatalf("a 400 gave %v", err)
	}
	assertClean(t, err)

	f.as.SetRevocationStatus(0)
	err = oauth.Revoke(t.Context(), f.guard, endpoint, oauth.PublicClient("unknown-client"), tokens.RefreshToken, oauth.HintRefreshToken)
	if !errors.Is(err, oauth.ErrInvalidClient) {
		t.Fatalf("an unknown client gave %v", err)
	}
	assertClean(t, err)

	if err := oauth.Revoke(t.Context(), f.guard, endpoint, f.client, tokens.AccessToken, oauth.HintAccessToken); err != nil {
		t.Fatal(err)
	}
	if _, live := f.as.Introspect(tokens.AccessToken); live {
		t.Fatal("the access token outlived its revocation")
	}
	if !f.as.RefreshTokenLive(tokens.RefreshToken) {
		t.Fatal("revoking the access token revoked the refresh token")
	}
}

func TestLowercaseBearerIsAccepted(t *testing.T) {
	t.Parallel()
	f := newFlow(t, nil)
	f.as.FailNextTokens(oauthsim.FaultLowercaseTokenType)
	pending := f.begin(nil)
	tokens, err := f.complete(pending, f.browse(pending))
	if err != nil {
		t.Fatalf("token_type bearer was refused: %v", err)
	}
	if _, live := f.as.Introspect(tokens.AccessToken); !live {
		t.Fatal("the access token is not live")
	}
}

// For answers the simulator does not give.
func cannedEndpoint(t *testing.T, status int, body string) (*oauth.Guard, string) {
	t.Helper()
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	server.TLS = oauthsim.ServerTLSConfig()
	server.StartTLS()
	t.Cleanup(server.Close)
	endpoint := "https://auth.example.org:" + portOf(t, server.URL) + "/token"
	settings := config.MCPOAuth{Issuer: "https://auth.example.org", Scopes: []string{"read"}}
	guard, err := oauth.NewGuard("https://mcp.example.com/mcp", settings, testOptions())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(guard.CloseIdleConnections)
	return guard, endpoint
}

func exchangeWithAnswer(t *testing.T, status int, body string) (oauth.Tokens, error) {
	t.Helper()
	guard, endpoint := cannedEndpoint(t, status, body)
	pending, err := oauth.Begin(oauth.AuthorizationRequest{
		Discovery: oauth.Discovery{
			Resource:              "https://mcp.example.com/mcp",
			Issuer:                "https://auth.example.org",
			AuthorizationEndpoint: "https://auth.example.org/authorize",
			TokenEndpoint:         endpoint,
		},
		Client:      oauth.PublicClient(oauthsim.ClientID),
		RedirectURL: oauthsim.RedirectURL,
		Scopes:      []string{"read"},
		Maximum:     []string{"read"},
		Random:      markedRandom(),
	})
	if err != nil {
		t.Fatal(err)
	}
	return oauth.Exchange(t.Context(), guard, pending, oauthsim.Marker+"-code")
}

func TestExpiresInIsReadLeniently(t *testing.T) {
	t.Parallel()
	const year = 365 * 24 * time.Hour
	cases := []struct {
		name      string
		expiresIn string
		want      time.Duration
		err       error
	}{
		{"a number", `3600`, time.Hour, nil},
		{"a numeric string", `"3600"`, time.Hour, nil},
		{"an integral float", `3600.0`, time.Hour, nil},
		{"an exponent", `3.6e3`, time.Hour, nil},
		{"absent", ``, 0, nil},
		{"null", `null`, 0, nil},
		{"zero", `0`, 0, nil},
		{"negative", `-5`, 0, nil},
		{"beyond a year", `1e30`, year, nil},
		{"a huge numeric string", `"99999999999999999999"`, year, nil},
		{"a fraction", `3600.5`, 0, oauth.ErrTokenMalformed},
		{"a word", `"soon"`, 0, oauth.ErrTokenMalformed},
		{"a boolean", `true`, 0, oauth.ErrTokenMalformed},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			body := `{"access_token":"` + oauthsim.Marker + `-access","token_type":"Bearer"`
			if c.expiresIn != "" {
				body += `,"expires_in":` + c.expiresIn
			}
			tokens, err := exchangeWithAnswer(t, http.StatusOK, body+"}")
			if !errors.Is(err, c.err) || (c.err == nil && err != nil) {
				t.Fatalf("err = %v, want %v", err, c.err)
			}
			assertClean(t, err)
			if tokens.ExpiresIn != c.want {
				t.Fatalf("lifetime = %v, want %v", tokens.ExpiresIn, c.want)
			}
		})
	}
}

func TestOversizedAnswersAreNotDiscoveryFailures(t *testing.T) {
	t.Parallel()
	oversized := `{"error":"` + strings.Repeat("x", oauth.MaximumResponseBytes) + `"}`

	_, err := exchangeWithAnswer(t, http.StatusOK, oversized)
	if !errors.Is(err, oauth.ErrTokenMalformed) {
		t.Fatalf("an oversized token response gave %v (%s)", err, oauth.ClassOf(err))
	}
	_, err = exchangeWithAnswer(t, http.StatusBadRequest, oversized)
	if !errors.Is(err, oauth.ErrTokenMalformed) {
		t.Fatalf("an oversized token error gave %v (%s)", err, oauth.ClassOf(err))
	}

	guard, endpoint := cannedEndpoint(t, http.StatusBadRequest, oversized)
	err = oauth.Revoke(t.Context(), guard, endpoint, oauth.PublicClient(oauthsim.ClientID), oauthsim.Marker+"-token", oauth.HintAccessToken)
	if !errors.Is(err, oauth.ErrRevocation) {
		t.Fatalf("an oversized revocation answer gave %v (%s)", err, oauth.ClassOf(err))
	}
}

func TestRecordedClient(t *testing.T) {
	t.Parallel()
	secretFile := filepath.Join(t.TempDir(), "client-secret")
	if err := os.WriteFile(secretFile, []byte(oauthsim.ClientSecret+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	withSecret := config.MCPOAuth{Client: config.MCPOAuthClientRegistered, ClientID: "registered-client", ClientSecretFile: secretFile}
	public := config.MCPOAuth{Client: config.MCPOAuthClientDynamic}
	cases := []struct {
		name     string
		settings config.MCPOAuth
		clientID string
		method   oauth.AuthMethod
		err      error
	}{
		{"basic with a secret", withSecret, "registered-client", oauth.AuthClientSecretBasic, nil},
		{"post with a secret", withSecret, "registered-client", oauth.AuthClientSecretPost, nil},
		{"none", public, "dynamic-client", oauth.AuthNone, nil},
		{"basic without a secret", public, "dynamic-client", oauth.AuthClientSecretBasic, oauth.ErrInvalidEntry},
		{"post without a secret", public, "dynamic-client", oauth.AuthClientSecretPost, oauth.ErrInvalidEntry},
		{"an unknown method", withSecret, "registered-client", oauth.AuthMethod("private_key_jwt"), oauth.ErrInvalidEntry},
		{"no client ID", public, "", oauth.AuthNone, oauth.ErrInvalidEntry},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			client, err := oauth.RecordedClient(c.settings, c.clientID, c.method)
			if !errors.Is(err, c.err) || (c.err == nil && err != nil) {
				t.Fatalf("err = %v, want %v", err, c.err)
			}
			if c.err == nil && (client.ID() != c.clientID || client.Method() != c.method) {
				t.Fatalf("client %s uses %q, want %s with %q", client.ID(), client.Method(), c.clientID, c.method)
			}
		})
	}
}

func TestRecordedClientAuthenticatesTheRefreshAndRevocation(t *testing.T) {
	t.Parallel()
	const clientID = "registered-client"
	secretFile := filepath.Join(t.TempDir(), "client-secret")
	if err := os.WriteFile(secretFile, []byte(oauthsim.ClientSecret), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, method := range []oauth.AuthMethod{oauth.AuthClientSecretBasic, oauth.AuthClientSecretPost} {
		t.Run(string(method), func(t *testing.T) {
			t.Parallel()
			g := newGrantWorld(t)
			g.settings.Client, g.settings.ClientID, g.settings.ClientSecretFile = config.MCPOAuthClientRegistered, clientID, secretFile
			g.as.AddClient(oauthsim.Client{ID: clientID, Secret: oauthsim.ClientSecret, AuthMethod: string(method), RedirectURIs: []string{oauthsim.RedirectURL}})
			g.connectAs(clientID, method)

			g.at(time.Second)
			token, err := g.source().Token(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			held := g.held()
			if token == g.issued.AccessToken || token != held.AccessToken || held.RefreshToken == g.issued.RefreshToken {
				t.Fatal("the refresh stored no new tokens")
			}
			requests := g.as.TokenRequests()
			if len(requests) != 1 || requests[0].GrantType != "refresh_token" || requests[0].ClientID != clientID || requests[0].AuthMethod != string(method) || requests[0].Status != http.StatusOK {
				t.Fatalf("%d token requests, want one refresh that authenticates with %s", len(requests), method)
			}

			client, err := oauth.RecordedClient(g.settings, clientID, method)
			if err != nil {
				t.Fatal(err)
			}
			guard, err := oauth.NewGuard(g.serverURL, g.settings, g.base)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(guard.CloseIdleConnections)
			if err := oauth.Revoke(t.Context(), guard, g.issuer+oauthsim.RevocationPath, client, held.RefreshToken, oauth.HintRefreshToken); err != nil {
				t.Fatal(err)
			}
			if revocations := g.as.Revocations(); len(revocations) != 1 || !revocations[0].Known || revocations[0].ClientID != clientID {
				t.Fatalf("%d revocations, want the refresh token revoked", len(revocations))
			}
		})
	}
}
