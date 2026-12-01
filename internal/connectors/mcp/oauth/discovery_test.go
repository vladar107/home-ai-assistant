package oauth_test

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/vladar107/home-ai-assistant/internal/config"
	"github.com/vladar107/home-ai-assistant/internal/connectors/mcp/oauth"
	"github.com/vladar107/home-ai-assistant/internal/netguard"
	"github.com/vladar107/home-ai-assistant/internal/testutil/mcpsim"
	"github.com/vladar107/home-ai-assistant/internal/testutil/oauthsim"
)

// names maps the host names the tests use to what a resolver would answer. The guard vets these
// answers, and the dialer then routes every approved connection to the loopback simulator
// listening on the requested port.
var names = map[string][]netip.Addr{
	"mcp.example.com":     {netip.MustParseAddr("93.184.215.14")},
	"auth.example.org":    {netip.MustParseAddr("93.184.215.14")},
	"client.example.org":  {netip.MustParseAddr("93.184.215.14")},
	"home.example.com":    {netip.MustParseAddr("10.0.0.7")},
	"home.example.org":    {netip.MustParseAddr("10.0.0.8")},
	"private.example.net": {netip.MustParseAddr("10.0.0.9")},
}

type resolver struct{}

func (resolver) LookupNetIP(_ context.Context, _, host string) ([]netip.Addr, error) {
	addresses, found := names[strings.ToLower(host)]
	if !found {
		return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
	}
	return addresses, nil
}

func dialByPort(ctx context.Context, network, address string) (net.Conn, error) {
	_, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	var dialer net.Dialer
	return dialer.DialContext(ctx, network, net.JoinHostPort("127.0.0.1", port))
}

// testOptions are the guard options a test injects: the resolver, the dialer, and the
// simulators' root, which no system pool holds.
func testOptions() netguard.Options {
	return netguard.Options{Resolver: resolver{}, Dial: dialByPort, ExtraRoots: oauthsim.CertificateAuthorityPEM()}
}

func portOf(t *testing.T, raw string) string {
	t.Helper()
	parsed, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return parsed.Port()
}

// world is an MCP server and its authorization server, both reached by public-looking names.
type world struct {
	t         *testing.T
	mcp       *mcpsim.Simulator
	as        *oauthsim.Simulator
	mcpPort   string
	asPort    string
	serverURL string
	issuer    string
	config    mcpsim.OAuth
	settings  config.MCPOAuth
	base      netguard.Options
}

func newWorld(t *testing.T, issuerPath string) *world {
	t.Helper()
	w := &world{t: t, mcp: mcpsim.NewTLS(t), as: oauthsim.New(t, oauthsim.WithTLS(), oauthsim.WithIssuerPath(issuerPath))}
	w.mcpPort = portOf(t, w.mcp.URL())
	w.asPort = portOf(t, w.as.URL())
	w.serverURL = "https://mcp.example.com:" + w.mcpPort + mcpsim.Path
	w.moveIssuer("auth.example.org")
	w.config = mcpsim.OAuth{
		Server:               w.as,
		Resource:             w.serverURL,
		Scopes:               []string{"read"},
		AuthorizationServers: []string{w.issuer},
		ScopesSupported:      []string{"read", "write"},
		ResourceMetadataURL:  w.prmURL(),
	}
	w.settings = config.MCPOAuth{Issuer: w.issuer, Scopes: []string{"read"}, Client: config.MCPOAuthClientDynamic}
	w.base = testOptions()
	return w
}

// moveIssuer publishes the authorization server's metadata under host, at its own port.
func (w *world) moveIssuer(host string) {
	rehost := func(raw string) string {
		parsed, err := url.Parse(raw)
		if err != nil {
			w.t.Fatal(err)
		}
		parsed.Host = net.JoinHostPort(host, parsed.Port())
		return parsed.String()
	}
	w.issuer = rehost(w.as.Issuer())
	w.as.EditMetadata(func(m *oauthsim.Metadata) {
		for _, field := range []*string{&m.Issuer, &m.AuthorizationEndpoint, &m.TokenEndpoint, &m.RevocationEndpoint, &m.RegistrationEndpoint} {
			if *field != "" {
				*field = rehost(*field)
			}
		}
	})
}

func (w *world) prmURL() string {
	return "https://mcp.example.com:" + w.mcpPort + "/.well-known/oauth-protected-resource" + mcpsim.Path
}

func (w *world) rootPRMURL() string {
	return "https://mcp.example.com:" + w.mcpPort + "/.well-known/oauth-protected-resource"
}

func (w *world) discover() (oauth.Discovery, error) {
	w.t.Helper()
	w.mcp.EnableOAuth(w.config)
	guard, err := oauth.NewGuard(w.serverURL, w.settings, w.base)
	if err != nil {
		w.t.Fatal(err)
	}
	w.t.Cleanup(guard.CloseIdleConnections)
	return oauth.Discover(w.t.Context(), guard, w.serverURL, w.settings, handshake)
}

var handshake = oauth.Handshake{Revision: mcpsim.Revision20251125, ClientName: "oauth-test-client", ClientVersion: "1.2.3"}

func (w *world) prmFetches() int {
	fetches := 0
	for _, request := range w.mcp.Requests() {
		if request.HTTPMethod == http.MethodGet {
			fetches++
		}
	}
	return fetches
}

func (w *world) metadataPaths() []string {
	var paths []string
	for _, request := range w.as.Requests() {
		paths = append(paths, request.Path)
	}
	return paths
}

func TestDiscoveryFindsTheProtectedResourceMetadata(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name            string
		challenge       mcpsim.Challenge
		prm             mcpsim.PRMServe
		header          func(*world) string
		wantFetches     int
		challengeScopes []string
		resourceScopes  []string
	}{
		{"resource_metadata from the header", mcpsim.ChallengeFull, mcpsim.PRMRootOnly, (*world).rootPRMURL, 1, []string{"read"}, []string{"read", "write"}},
		{"header without scope", mcpsim.ChallengeNoScope, mcpsim.PRMBoth, (*world).prmURL, 1, nil, []string{"read", "write"}},
		{"path-inserted well-known URI", mcpsim.ChallengeNone, mcpsim.PRMPathInsertedOnly, nil, 1, nil, []string{"read", "write"}},
		{"path-inserted before the root", mcpsim.ChallengeNone, mcpsim.PRMBoth, nil, 1, nil, []string{"read", "write"}},
		{"root well-known URI", mcpsim.ChallengeNone, mcpsim.PRMRootOnly, nil, 2, nil, []string{"read", "write"}},
		{"no PRM: the pinned issuer", mcpsim.ChallengeFull, mcpsim.PRMNone, nil, 2, []string{"read"}, nil},
		{"no PRM and no challenge", mcpsim.ChallengeNone, mcpsim.PRMNone, nil, 2, nil, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t, "")
			w.config.Challenge, w.config.PRM, w.config.ResourceMetadataURL = c.challenge, c.prm, ""
			if c.header != nil {
				w.config.ResourceMetadataURL = c.header(w)
			}
			found, err := w.discover()
			if err != nil {
				t.Fatal(err)
			}
			want := oauth.Discovery{
				Resource:                        w.serverURL,
				Issuer:                          w.issuer,
				AuthorizationEndpoint:           w.issuer + oauthsim.AuthorizePath,
				TokenEndpoint:                   w.issuer + oauthsim.TokenPath,
				RevocationEndpoint:              w.issuer + oauthsim.RevocationPath,
				RegistrationEndpoint:            w.issuer + oauthsim.RegistrationPath,
				ChallengeScopes:                 c.challengeScopes,
				ResourceScopes:                  c.resourceScopes,
				IssParameterSupported:           true,
				TokenEndpointAuthMethods:        []string{"none", "client_secret_basic", "client_secret_post"},
				ClientMetadataDocumentSupported: true,
			}
			if !reflect.DeepEqual(found, want) {
				t.Fatalf("discovered\n%+v\nwant\n%+v", found, want)
			}
			if fetches := w.prmFetches(); fetches != c.wantFetches {
				t.Fatalf("%d PRM fetches, want %d", fetches, c.wantFetches)
			}
			initializes := w.mcp.RequestsFor("initialize")
			if len(initializes) != 1 {
				t.Fatalf("%d initialize probes, want 1", len(initializes))
			}
			var params struct {
				ProtocolVersion string            `json:"protocolVersion"`
				ClientInfo      map[string]string `json:"clientInfo"`
			}
			if err := json.Unmarshal(initializes[0].Params, &params); err != nil ||
				params.ProtocolVersion != handshake.Revision || params.ClientInfo["name"] != handshake.ClientName ||
				params.ClientInfo["version"] != handshake.ClientVersion || initializes[0].Header.Get("Authorization") != "" {
				t.Fatalf("the probe sent %s, %v", initializes[0].Params, err)
			}
		})
	}
}

func TestWellKnownResourceURIsKeepTheQuery(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "")
	// The catalog URL names the authorization server's listener, which records each query and has
	// no protected resource metadata, so discovery falls through to the pinned issuer.
	w.serverURL = "https://auth.example.org:" + w.asPort + "/mcp?tenant=one"
	w.config.PRM = mcpsim.PRMNone
	if _, err := w.discover(); err != nil {
		t.Fatal(err)
	}
	var queried []string
	for _, request := range w.as.Requests() {
		if strings.HasPrefix(request.Path, "/.well-known/oauth-protected-resource") {
			queried = append(queried, request.Path+"?"+request.Query.Encode())
		}
	}
	want := []string{"/.well-known/oauth-protected-resource/mcp?tenant=one", "/.well-known/oauth-protected-resource?tenant=one"}
	if !reflect.DeepEqual(queried, want) {
		t.Fatalf("fetched %v, want %v", queried, want)
	}
}

func TestDiscoveryRecordsWhatLaterStepsNeed(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "")
	w.as.EditMetadata(func(m *oauthsim.Metadata) {
		m.ScopesSupported = []string{"read", "offline_access"}
		m.RevocationEndpoint = ""
		m.AuthorizationResponseIssParameterSupported = false
		m.TokenEndpointAuthMethodsSupported = []string{"client_secret_post"}
	})
	w.settings.Client = config.MCPOAuthClientRegistered
	w.settings.Resource = "https://mcp.example.com:" + w.mcpPort
	w.config.Resource = w.settings.Resource
	found, err := w.discover()
	if err != nil {
		t.Fatal(err)
	}
	if found.Resource != w.settings.Resource || found.RevocationEndpoint != "" || found.IssParameterSupported ||
		!reflect.DeepEqual(found.ServerScopes, []string{"read", "offline_access"}) ||
		!reflect.DeepEqual(found.TokenEndpointAuthMethods, []string{"client_secret_post"}) {
		t.Fatalf("discovered %+v", found)
	}
}

func TestDiscoveryRunsAfreshEveryTime(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "")
	for range 2 {
		if _, err := w.discover(); err != nil {
			t.Fatal(err)
		}
	}
	if initializes, metadata := len(w.mcp.RequestsFor("initialize")), len(w.as.Requests()); initializes != 2 || metadata != 2 {
		t.Fatalf("%d probes and %d metadata fetches, want 2 of each", initializes, metadata)
	}
	w.as.EditMetadata(func(m *oauthsim.Metadata) { m.CodeChallengeMethodsSupported = nil })
	if _, err := w.discover(); oauth.ClassOf(err) != oauth.ClassPKCEUnsupported {
		t.Fatalf("a changed server was not seen: %v", err)
	}
}

func TestMetadataOrder(t *testing.T) {
	t.Parallel()
	const (
		rfc8414 = "/.well-known/oauth-authorization-server"
		oidc    = "/.well-known/openid-configuration"
	)
	cases := []struct {
		name       string
		issuerPath string
		published  oauthsim.Discovery
		want       []string
		found      bool
	}{
		{"no path, RFC 8414", "", oauthsim.DiscoveryRFC8414, []string{rfc8414}, true},
		{"no path, RFC 8414 first", "", oauthsim.DiscoveryRFC8414 | oauthsim.DiscoveryOIDC, []string{rfc8414}, true},
		{"no path, OIDC", "", oauthsim.DiscoveryOIDC, []string{rfc8414, oidc}, true},
		{"no path, none", "", 0, []string{rfc8414, oidc}, false},
		{"path, RFC 8414 inserted", "/tenant", oauthsim.DiscoveryRFC8414, []string{rfc8414 + "/tenant"}, true},
		{"path, every form", "/tenant", oauthsim.DiscoveryRFC8414 | oauthsim.DiscoveryOIDC | oauthsim.DiscoveryOIDCAppended, []string{rfc8414 + "/tenant"}, true},
		{"path, OIDC inserted", "/tenant", oauthsim.DiscoveryOIDC | oauthsim.DiscoveryOIDCAppended, []string{rfc8414 + "/tenant", oidc + "/tenant"}, true},
		{"path, OIDC appended", "/tenant", oauthsim.DiscoveryOIDCAppended, []string{rfc8414 + "/tenant", oidc + "/tenant", "/tenant" + oidc}, true},
		{"path, none", "/tenant", 0, []string{rfc8414 + "/tenant", oidc + "/tenant", "/tenant" + oidc}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t, c.issuerPath)
			w.as.SetDiscovery(c.published)
			found, err := w.discover()
			if c.found && (err != nil || found.Issuer != w.issuer) {
				t.Fatalf("discovered %+v, %v", found, err)
			}
			if !c.found && oauth.ClassOf(err) != oauth.ClassDiscovery {
				t.Fatalf("got %v, want the discovery class", err)
			}
			if paths := w.metadataPaths(); !reflect.DeepEqual(paths, c.want) {
				t.Fatalf("fetched %v, want %v", paths, c.want)
			}
		})
	}
}

func TestDiscoveryFailures(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		setup func(*world)
		want  error
	}{
		{"probe answered 503", func(w *world) { w.mcp.SetDown(true) }, oauth.ErrUnavailable},
		{"probe redirected", func(w *world) {
			w.mcp.RedirectTo("https://mcp.example.com:" + w.mcpPort + "/elsewhere")
		}, oauth.ErrRedirect},
		{"resource_metadata from the header not found", func(w *world) {
			w.config.ResourceMetadataURL = "https://mcp.example.com:" + w.mcpPort + "/.well-known/missing"
		}, oauth.ErrDiscovery},
		{"oversized PRM", func(w *world) {
			w.config.ResourceMetadataURL = "https://auth.example.org:" + w.asPort + "/.well-known/oauth-authorization-server"
			w.as.EditMetadata(func(m *oauthsim.Metadata) {
				m.Extra = map[string]any{"padding": strings.Repeat("x", oauth.MaximumResponseBytes)}
			})
		}, oauth.ErrTooLarge},
		{"unresolvable token endpoint", func(w *world) {
			w.as.EditMetadata(func(m *oauthsim.Metadata) {
				m.TokenEndpoint = "https://unknown.example.com:" + w.asPort + oauthsim.TokenPath
			})
		}, oauth.ErrUnavailable},
		{"PRM resource differing only by host case", func(w *world) {
			w.config.AdvertisedResource = strings.Replace(w.serverURL, "mcp.example.com", "MCP.example.com", 1)
		}, oauth.ErrResourceMismatch},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t, "")
			c.setup(w)
			found, err := w.discover()
			if !errors.Is(err, c.want) {
				t.Fatalf("got %+v, %v; want %v", found, err, c.want)
			}
			if strings.Contains(err.Error(), "://") || strings.Contains(err.Error(), "example") {
				t.Fatalf("the error carries an address: %v", err)
			}
		})
	}
}

func TestDiscoveryRefusals(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		setup func(*world)
		class string
		// silent says the authorization server must have received no request at all.
		silent bool
	}{
		{"PRM names another resource", func(w *world) {
			w.config.AdvertisedResource = "https://other.example.com/mcp"
		}, oauth.ClassResourceMismatch, true},
		{"PRM resource differs by a trailing slash", func(w *world) {
			w.config.AdvertisedResource = w.serverURL + "/"
		}, oauth.ClassResourceMismatch, true},
		{"PRM without the pinned issuer", func(w *world) {
			w.config.AuthorizationServers = []string{w.as.OtherPortURL()}
		}, oauth.ClassIssuerMismatch, true},
		{"PRM names the issuer with a trailing slash", func(w *world) {
			w.config.AuthorizationServers = []string{w.issuer + "/"}
		}, oauth.ClassIssuerMismatch, true},
		{"PRM names the issuer in another case", func(w *world) {
			w.config.AuthorizationServers = []string{strings.Replace(w.issuer, "auth.example.org", "AUTH.example.org", 1)}
		}, oauth.ClassIssuerMismatch, true},
		{"metadata issuer with a trailing slash", func(w *world) {
			w.as.EditMetadata(func(m *oauthsim.Metadata) { m.Issuer += "/" })
		}, oauth.ClassIssuerMismatch, false},
		{"metadata issuer in another case", func(w *world) {
			w.as.EditMetadata(func(m *oauthsim.Metadata) {
				m.Issuer = strings.Replace(m.Issuer, "auth.example.org", "AUTH.example.org", 1)
			})
		}, oauth.ClassIssuerMismatch, false},
		{"metadata of another issuer", func(w *world) {
			w.as.EditMetadata(func(m *oauthsim.Metadata) { m.Issuer = oauthsim.WrongIssuer })
		}, oauth.ClassIssuerMismatch, false},
		{"no code_challenge_methods_supported", func(w *world) {
			w.as.EditMetadata(func(m *oauthsim.Metadata) { m.CodeChallengeMethodsSupported = nil })
		}, oauth.ClassPKCEUnsupported, false},
		{"plain PKCE only", func(w *world) {
			w.as.EditMetadata(func(m *oauthsim.Metadata) { m.CodeChallengeMethodsSupported = []string{"plain"} })
		}, oauth.ClassPKCEUnsupported, false},
		{"metadata_document entry against a server without CIMD", func(w *world) {
			w.settings.Client = config.MCPOAuthClientMetadataDocument
			w.as.EditMetadata(func(m *oauthsim.Metadata) { m.ClientIDMetadataDocumentSupported = false })
		}, oauth.ClassCIMDUnsupported, false},
		{"dynamic entry against a server without registration", func(w *world) {
			w.as.EditMetadata(func(m *oauthsim.Metadata) { m.RegistrationEndpoint = "" })
		}, oauth.ClassDynamicUnsupported, false},
		{"javascript: authorization endpoint", func(w *world) {
			w.as.EditMetadata(func(m *oauthsim.Metadata) { m.AuthorizationEndpoint = oauthsim.JavaScriptURL })
		}, oauth.ClassSSRFRefused, false},
		{"plain HTTP authorization endpoint", func(w *world) {
			w.as.EditMetadata(func(m *oauthsim.Metadata) {
				m.AuthorizationEndpoint = strings.Replace(m.AuthorizationEndpoint, "https:", "http:", 1)
			})
		}, oauth.ClassSSRFRefused, false},
		{"plain HTTP token endpoint", func(w *world) {
			w.as.EditMetadata(func(m *oauthsim.Metadata) { m.TokenEndpoint = strings.Replace(m.TokenEndpoint, "https:", "http:", 1) })
		}, oauth.ClassSSRFRefused, false},
		{"no token endpoint", func(w *world) {
			w.as.EditMetadata(func(m *oauthsim.Metadata) { m.TokenEndpoint = "" })
		}, oauth.ClassDiscovery, false},
		{"resource_metadata at another loopback port", func(w *world) {
			w.config.ResourceMetadataURL = w.as.OtherPortURL() + "/.well-known/oauth-protected-resource"
		}, oauth.ClassSSRFRefused, true},
		{"resource_metadata at a private address", func(w *world) {
			w.config.ResourceMetadataURL = "https://home.example.org:" + w.asPort + "/.well-known/oauth-protected-resource"
		}, oauth.ClassSSRFRefused, true},
		{"resource_metadata over plain HTTP", func(w *world) {
			w.config.ResourceMetadataURL = strings.Replace(w.prmURL(), "https:", "http:", 1)
		}, oauth.ClassSSRFRefused, true},
		{"redirecting PRM", func(w *world) {
			w.config.RedirectPRM = w.as.OtherPortURL() + "/prm"
		}, oauth.ClassSSRFRefused, true},
		{"authorization server at another loopback port", func(w *world) {
			w.settings.Issuer = w.as.OtherPortURL()
			w.config.AuthorizationServers = []string{w.settings.Issuer}
		}, oauth.ClassSSRFRefused, true},
		{"authorization server at a private address", func(w *world) {
			w.moveIssuer("home.example.org")
			w.settings.Issuer = w.issuer
			w.config.AuthorizationServers = []string{w.issuer}
		}, oauth.ClassSSRFRefused, true},
		{"token endpoint at another loopback port", func(w *world) {
			w.as.EditMetadata(func(m *oauthsim.Metadata) { m.TokenEndpoint = w.as.OnOtherPort(w.as.TokenEndpoint()) })
		}, oauth.ClassSSRFRefused, false},
		{"token endpoint at a private address", func(w *world) {
			w.as.EditMetadata(func(m *oauthsim.Metadata) {
				m.TokenEndpoint = "https://private.example.net:" + w.asPort + oauthsim.TokenPath
			})
		}, oauth.ClassSSRFRefused, false},
		{"token endpoint at a private address beside an allowed issuer", func(w *world) {
			w.settings.PrivateNetwork = true
			w.as.EditMetadata(func(m *oauthsim.Metadata) {
				m.TokenEndpoint = "https://private.example.net:" + w.asPort + oauthsim.TokenPath
			})
		}, oauth.ClassSSRFRefused, false},
		{"revocation endpoint at a private address", func(w *world) {
			w.as.EditMetadata(func(m *oauthsim.Metadata) {
				m.RevocationEndpoint = "https://private.example.net:" + w.asPort + oauthsim.RevocationPath
			})
		}, oauth.ClassSSRFRefused, false},
		{"registration endpoint at another loopback port", func(w *world) {
			w.as.EditMetadata(func(m *oauthsim.Metadata) { m.RegistrationEndpoint = w.as.OnOtherPort(w.as.RegistrationEndpoint()) })
		}, oauth.ClassSSRFRefused, false},
		{"redirecting metadata", func(w *world) {
			w.as.RedirectMetadata(w.as.OtherPortURL() + "/metadata")
		}, oauth.ClassSSRFRefused, false},
		{"oversized metadata", func(w *world) {
			w.as.EditMetadata(func(m *oauthsim.Metadata) {
				m.Extra = map[string]any{"padding": strings.Repeat("x", oauth.MaximumResponseBytes)}
			})
		}, oauth.ClassDiscovery, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t, "")
			c.setup(w)
			found, err := w.discover()
			if oauth.ClassOf(err) != c.class {
				t.Fatalf("got %+v, %v; want class %s", found, err, c.class)
			}
			if strings.Contains(err.Error(), "://") || strings.Contains(err.Error(), "example") {
				t.Fatalf("the error carries an address: %v", err)
			}
			for _, request := range w.as.Requests() {
				if request.OtherPort || c.silent {
					t.Fatalf("the authorization server received %+v", request)
				}
			}
		})
	}
}

func TestPrivateNetworkAllowance(t *testing.T) {
	t.Parallel()
	setup := func(t *testing.T, allowed bool) *world {
		w := newWorld(t, "")
		w.serverURL = "https://home.example.com:" + w.mcpPort + mcpsim.Path
		w.moveIssuer("home.example.org")
		w.config.Resource = w.serverURL
		w.config.ResourceMetadataURL = strings.Replace(w.prmURL(), "mcp.example.com", "home.example.com", 1)
		w.config.AuthorizationServers = []string{w.issuer}
		w.settings.Issuer = w.issuer
		w.base.ExtraRoots = nil
		if allowed {
			caFile := filepath.Join(t.TempDir(), "ca.pem")
			if err := os.WriteFile(caFile, oauthsim.CertificateAuthorityPEM(), 0o600); err != nil {
				t.Fatal(err)
			}
			w.settings.PrivateNetwork = true
			w.settings.CAFile = caFile
		}
		return w
	}

	t.Run("allowed", func(t *testing.T) {
		t.Parallel()
		w := setup(t, true)
		found, err := w.discover()
		if err != nil || found.Issuer != w.issuer || found.Resource != w.serverURL {
			t.Fatalf("discovered %+v, %v", found, err)
		}
	})
	t.Run("not allowed", func(t *testing.T) {
		t.Parallel()
		w := setup(t, false)
		_, err := w.discover()
		if oauth.ClassOf(err) != oauth.ClassSSRFRefused {
			t.Fatalf("got %v, want the ssrf_refused class", err)
		}
		if requests := len(w.mcp.Requests()) + len(w.as.Requests()); requests != 0 {
			t.Fatalf("%d requests reached the simulators", requests)
		}
	})
}

func TestCanonicalResource(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"https://mcp.example.com/mcp":            "https://mcp.example.com/mcp",
		"HTTPS://MCP.Example.COM:8443/MCP/Path":  "https://mcp.example.com:8443/MCP/Path",
		"https://mcp.example.com/mcp/#fragment":  "https://mcp.example.com/mcp/",
		"https://mcp.example.com":                "https://mcp.example.com",
		"https://mcp.example.com/mcp?tenant=One": "https://mcp.example.com/mcp?tenant=One",
	}
	for raw, want := range cases {
		if got, err := oauth.CanonicalResource(raw); err != nil || got != want {
			t.Errorf("%s: got %q, %v; want %q", raw, got, err, want)
		}
	}
	if _, err := oauth.CanonicalResource("/mcp"); oauth.ClassOf(err) != oauth.ClassInvalidEntry {
		t.Fatalf("a relative URL was accepted: %v", err)
	}
}

func TestClientMetadataSelfCheck(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		clientID func(*world) string
		document func(*world, string) oauthsim.ClientMetadata
		class    string
	}{
		{"matching document", nil, nil, ""},
		{"another client_id", nil, func(w *world, _ string) oauthsim.ClientMetadata {
			return oauthsim.ClientMetadata{ClientID: w.as.ClientMetadataURL(), RedirectURIs: []string{oauthsim.RedirectURL}}
		}, oauth.ClassCIMDMismatch},
		{"client_id with a trailing slash", nil, func(_ *world, clientID string) oauthsim.ClientMetadata {
			return oauthsim.ClientMetadata{ClientID: clientID + "/", RedirectURIs: []string{oauthsim.RedirectURL}}
		}, oauth.ClassCIMDMismatch},
		{"redirect missing", nil, func(_ *world, clientID string) oauthsim.ClientMetadata {
			return oauthsim.ClientMetadata{ClientID: clientID, RedirectURIs: []string{"http://127.0.0.1:1/other"}}
		}, oauth.ClassCIMDMismatch},
		{"no document", func(w *world) string {
			return "https://client.example.org:" + w.asPort + "/missing.json"
		}, nil, oauth.ClassCIMDMismatch},
		{"private address", func(w *world) string {
			return "https://home.example.org:" + w.asPort + oauthsim.ClientMetadataPath
		}, nil, oauth.ClassSSRFRefused},
		{"loopback", func(w *world) string { return w.as.ClientMetadataURL() }, nil, oauth.ClassSSRFRefused},
		{"plain HTTP", func(w *world) string {
			return "http://client.example.org:" + w.asPort + oauthsim.ClientMetadataPath
		}, nil, oauth.ClassSSRFRefused},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t, "")
			clientID := "https://client.example.org:" + w.asPort + oauthsim.ClientMetadataPath
			if c.clientID != nil {
				clientID = c.clientID(w)
			}
			document := oauthsim.ClientMetadata{ClientID: clientID, RedirectURIs: []string{oauthsim.RedirectURL}}
			if c.document != nil {
				document = c.document(w, clientID)
			}
			w.as.SetClientMetadata(document)
			base := w.base
			base.PrivateOrigins = []string{"https://home.example.org:" + w.asPort}
			err := oauth.CheckClientMetadata(t.Context(), base, clientID, oauthsim.RedirectURL)
			if c.class == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if oauth.ClassOf(err) != c.class || strings.Contains(err.Error(), "://") {
				t.Fatalf("got %v, want class %s", err, c.class)
			}
			if c.class == oauth.ClassSSRFRefused && len(w.as.Requests()) != 0 {
				t.Fatalf("a refused document was fetched: %+v", w.as.Requests())
			}
		})
	}
}
