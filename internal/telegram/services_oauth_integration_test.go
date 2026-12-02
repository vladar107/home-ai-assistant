package telegram

import (
	"context"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vladar107/home-ai-assistant/internal/config"
	"github.com/vladar107/home-ai-assistant/internal/connectors/mcp"
	"github.com/vladar107/home-ai-assistant/internal/integration"
	"github.com/vladar107/home-ai-assistant/internal/locale/localetest"
	"github.com/vladar107/home-ai-assistant/internal/netguard"
	"github.com/vladar107/home-ai-assistant/internal/testutil/mcpsim"
	"github.com/vladar107/home-ai-assistant/internal/testutil/oauthsim"
)

// signInNames is what the injected resolver answers: public-looking names the guard approves,
// whose connections the dialer then routes to the loopback simulators on the requested port.
var signInNames = map[string]netip.Addr{
	"mcp.example.com":  netip.MustParseAddr("93.184.215.14"),
	"auth.example.org": netip.MustParseAddr("93.184.215.15"),
}

type signInResolver struct{}

func (signInResolver) LookupNetIP(_ context.Context, _, host string) ([]netip.Addr, error) {
	address, found := signInNames[strings.ToLower(host)]
	if !found {
		return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
	}
	return []netip.Addr{address}, nil
}

func dialSimulator(ctx context.Context, network, address string) (net.Conn, error) {
	_, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	var dialer net.Dialer
	return dialer.DialContext(ctx, network, net.JoinHostPort("127.0.0.1", port))
}

func rehostURL(t *testing.T, raw, host string) string {
	t.Helper()
	parsed, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	parsed.Host = net.JoinHostPort(host, parsed.Port())
	return parsed.String()
}

const signInTitle = "Board"

// signInWorld is an oauth catalog entry, Board, whose MCP server and authorization server are
// simulators reached by public-looking names, and the MCP connector that connects it by paste. The
// harness's Services page is built on that connector.
type signInWorld struct {
	t       *testing.T
	as      *oauthsim.Simulator
	sim     *mcpsim.Simulator
	issuer  string
	clock   *testClock
	service *mcp.Service
	// addresses are the addresses the browser ended on, whose codes and states must stay hidden.
	addresses []string
}

// newSignInWorld builds the simulators and returns the harness options that put Board, and the
// servers given, on alice's Services page.
func newSignInWorld(t *testing.T, options harnessOptions, servers ...config.MCPServer) (*signInWorld, harnessOptions) {
	t.Helper()
	w := &signInWorld{t: t, as: oauthsim.New(t, oauthsim.WithTLS()), sim: mcpsim.NewTLS(t), clock: &testClock{now: time.Now()}}
	w.issuer = rehostURL(t, w.as.Issuer(), "auth.example.org")
	w.as.EditMetadata(func(m *oauthsim.Metadata) {
		for _, field := range []*string{&m.Issuer, &m.AuthorizationEndpoint, &m.TokenEndpoint, &m.RevocationEndpoint, &m.RegistrationEndpoint} {
			if *field != "" {
				*field = rehostURL(t, *field, "auth.example.org")
			}
		}
	})
	serverURL := rehostURL(t, w.sim.URL(), "mcp.example.com")
	w.sim.EnableOAuth(mcpsim.OAuth{
		Server: w.as, Resource: serverURL, AuthorizationServers: []string{w.issuer},
		ScopesSupported: []string{"read"}, ResourceMetadataURL: rehostURL(t, w.sim.PRMURL(), "mcp.example.com"),
	})
	if servers == nil {
		servers = []config.MCPServer{{
			Name: "board", Title: signInTitle, Description: "A board.", URL: serverURL, Auth: config.MCPAuthOAuth,
			OAuth: &config.MCPOAuth{Issuer: w.issuer, Scopes: []string{"read"}, Client: config.MCPOAuthClientDynamic},
			Tools: []config.MCPTool{{Name: "search"}},
		}}
	}
	options.deps = func(h *conversationHarness, deps *Dependencies) {
		credentials, err := integration.NewCredentials(filepath.Join(t.TempDir(), "integrations"))
		if err != nil {
			t.Fatal(err)
		}
		w.service, err = mcp.NewService(mcp.Config{
			Servers: servers, Credentials: credentials, Repository: h.store, Switches: h.switches,
			Logger: signInLogger(h), Now: w.clock.Now, Grants: h.store, Clients: h.store, ClientName: "Test assistant",
			OAuthRedirectURL: oauthsim.RedirectURL,
			Network:          netguard.Options{Resolver: signInResolver{}, Dial: dialSimulator, ExtraRoots: oauthsim.CertificateAuthorityPEM()},
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := w.service.Start(h.ctx); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = w.service.Shutdown(context.Background()) })
		allowed := func(principalID string) bool { return principalID == "alice" || principalID == "bob" }
		deps.Sections = append(deps.Sections, NewServicesSection(w.service, allowed, nil, signInLogger(h), nil))
	}
	return w, options
}

// signInLogger writes to the harness's captured logs at every level.
func signInLogger(h *conversationHarness) *slog.Logger {
	return slog.New(slog.NewTextHandler(h.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
}

// begin starts alice's sign-in to Board, as its Connect button does, and returns the consent link.
func (w *signInWorld) begin(h *conversationHarness) string {
	w.t.Helper()
	link, err := w.service.BeginAuthorization(h.ctx, "alice", "board")
	if err != nil {
		w.t.Fatalf("BeginAuthorization: %v", err)
	}
	return link
}

// browse plays alice's browser on the consent link and returns the address it ends on. The
// simulator knows itself by its loopback address, so the link is opened there, and an iss naming
// that address is put back under the pinned issuer's name.
func (w *signInWorld) browse(link string) string {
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
	w.addresses = append(w.addresses, landed.String())
	return landed.String()
}

// advance moves the connector's clock on.
func (w *signInWorld) advance(by time.Duration) {
	w.clock.mu.Lock()
	defer w.clock.mu.Unlock()
	w.clock.now = w.clock.now.Add(by)
}

func (w *signInWorld) connected(h *conversationHarness) bool {
	w.t.Helper()
	status, err := w.service.Status(h.ctx, "alice", "board")
	if err != nil {
		w.t.Fatal(err)
	}
	return status.Grant == mcp.GrantConnected && status.Enabled
}

// assertHidden checks the captured logs and every message sent to Telegram for the addresses,
// their codes and states, and the simulator's marker.
func (w *signInWorld) assertHidden(h *conversationHarness) {
	w.t.Helper()
	secrets := []string{oauthsim.Marker}
	for _, address := range w.addresses {
		parsed, err := url.Parse(address)
		if err != nil {
			w.t.Fatal(err)
		}
		query := parsed.Query()
		secrets = append(secrets, address, parsed.RawQuery)
		for _, name := range []string{"code", "state"} {
			if value := query.Get(name); value != "" {
				secrets = append(secrets, value)
			}
		}
	}
	captured := append([]string{h.logs.String()}, h.sentTexts()...)
	for _, secret := range secrets {
		for _, text := range captured {
			if strings.Contains(text, secret) {
				w.t.Fatalf("a sign-in secret reached a log line or a message: %q", text)
			}
		}
	}
}

var signedInBoard = ServicesSignedInReply(signInTitle, []string{"read"}, true)

// A pasted address completes the sign-in and is deleted, with the whitespace a copy brings along.
// When its reply fails to send, Telegram delivers the update again: it is deleted again, answered
// without a false failure, and never becomes a turn.
func TestServicesSignInPasteConnectsAndIsDeleted(t *testing.T) {
	t.Parallel()
	runtime := newControlledRuntime()
	w, options := newSignInWorld(t, harnessOptions{})
	h := newConversationHarnessWithOptions(t, runtime, options)
	h.provision("alice", "account-alice")
	h.start()

	h.requestSettings(1, 101)
	address := w.browse(w.begin(h))
	h.failNextSend()
	h.push(textUpdate(2, 101, "  "+address+"\n"))
	h.wantDeleted(101, 2)
	if failed := h.nextMessage(); failed.status != http.StatusInternalServerError || failed.text != signedInBoard {
		t.Fatalf("first reply = %+v", failed)
	}
	if !w.connected(h) {
		t.Fatal("the paste did not connect Board")
	}
	// Telegram hands the update over again once the bot asks from the same offset.
	h.waitOffset(2)
	h.push(textUpdate(2, 101, "  "+address+"\n"))
	h.wantDeleted(101, 2)
	h.wantMessage(101, localetest.English(ServicesNoSignInReply))
	h.assertNothingReachedTheModel(runtime, 3)
	if !w.connected(h) {
		t.Fatal("the redelivered paste changed the grant")
	}
	w.assertHidden(h)
}

// An address copied without its scheme, or with its path percent-encoded, completes the sign-in;
// one whose path changed case completes nothing and asks for a full copy, leaving the sign-in
// pending.
func TestServicesSignInPasteIsReadAsTheBrowserCopiesIt(t *testing.T) {
	t.Parallel()
	runtime := newControlledRuntime()
	w, options := newSignInWorld(t, harnessOptions{})
	h := newConversationHarnessWithOptions(t, runtime, options)
	h.provision("alice", "account-alice")
	h.start()

	h.push(textUpdate(1, 101, strings.TrimPrefix(w.browse(w.begin(h)), "http://")))
	h.wantDeleted(101, 1)
	h.wantMessage(101, signedInBoard)

	address := w.browse(w.begin(h))
	h.push(textUpdate(2, 101, strings.Replace(address, "/mcp/oauth/callback", "/MCP/OAUTH/CALLBACK", 1)))
	h.wantDeleted(101, 2)
	h.wantMessage(101, localetest.English(ServicesSignInMalformedReply))
	h.push(textUpdate(3, 101, strings.Replace(address, "/callback?", "/c%61llback?", 1)))
	h.wantDeleted(101, 3)
	h.wantMessage(101, signedInBoard)
	h.assertNothingReachedTheModel(runtime, 4)
	w.assertHidden(h)
}

// An address amid other text, or as a caption, completes nothing: it is deleted, kept from the
// model, and answered with "paste only the address", and the sign-in stays pending for the address
// sent alone.
func TestServicesSignInAddressAmidTextIsKeptFromTheModel(t *testing.T) {
	t.Parallel()
	runtime := newControlledRuntime()
	w, options := newSignInWorld(t, harnessOptions{})
	h := newConversationHarnessWithOptions(t, runtime, options)
	h.provision("alice", "account-alice")
	h.start()

	address := w.browse(w.begin(h))
	schemeless := strings.TrimPrefix(address, "http://")
	for index, text := range []string{
		"here it is: " + address,
		address + " thanks!",
		"look\n" + schemeless,
		"see HTTP://" + strings.ToUpper(schemeless),
	} {
		updateID := int64(index + 1)
		h.push(textUpdate(updateID, 101, text))
		h.wantDeleted(101, updateID)
		h.wantMessage(101, localetest.English(ServicesSignInGuardReply))
	}
	h.push(photoUpdate(5, 101, address, "photo-1", 2048))
	h.wantDeleted(101, 5)
	h.wantMessage(101, localetest.English(ServicesSignInGuardReply))
	h.assertNothingReachedTheModel(runtime, 6)
	if w.connected(h) {
		t.Fatal("an address amid text connected Board")
	}

	h.push(textUpdate(6, 101, address))
	h.wantDeleted(101, 6)
	h.wantMessage(101, signedInBoard)
	if !w.connected(h) {
		t.Fatal("the pending sign-in was used up")
	}
	w.assertHidden(h)
}

// With a Google sign-in and an MCP sign-in both pending, an MCP address amid text, which Google's
// interceptor would also take for its own, completes neither; the MCP paste completes only its
// own, and the Google paste after it still completes Google.
func TestServicesSignInPasteLeavesAGoogleSignInPending(t *testing.T) {
	t.Parallel()
	runtime := newControlledRuntime()
	google := googleSimulator(t)
	w, options := newSignInWorld(t, harnessOptions{google: google})
	h := newConversationHarnessWithOptions(t, runtime, options)
	h.provision("alice", "account-alice")
	h.start()

	googleLink := h.startGoogleSignIn(1, 2, 101)
	address := w.browse(w.begin(h))
	encoded := strings.Replace(address, "/callback?", "/c%61llback?", 1)
	if reply := h.pasteRedirect(3, 101, "see "+encoded); reply != localetest.English(ServicesSignInGuardReply) {
		t.Fatalf("encoded address amid text reply = %q", reply)
	}
	if reply := h.pasteRedirect(4, 101, address); reply != signedInBoard {
		t.Fatalf("MCP paste reply = %q", reply)
	}
	if reply := h.pasteRedirect(5, 101, google.Consent(googleLink, aliceMailbox, bothProducts)); reply != "alice@example.com is connected read-only: Mail on, Calendar on." {
		t.Fatalf("Google paste reply = %q", reply)
	}
	if !w.connected(h) || !h.googleCredential("alice", google.Subject(aliceMailbox)) {
		t.Fatal("a sign-in was not completed")
	}
	h.assertNothingReachedTheModel(runtime, 6)
	w.assertHidden(h)
}

// An address of the redirect's shape with no sign-in pending reaches no server and no model, and
// is deleted; so is the redirect's address without a state, which is answered as incomplete.
func TestServicesSignInAddressWithNothingPendingReachesNothing(t *testing.T) {
	t.Parallel()
	runtime := newControlledRuntime()
	w, options := newSignInWorld(t, harnessOptions{})
	h := newConversationHarnessWithOptions(t, runtime, options)
	h.provision("alice", "account-alice")
	h.provision("bob", "account-bob")
	h.start()

	forged := oauthsim.RedirectURL + "?code=" + oauthsim.Marker + "-code&state=" + oauthsim.Marker + "-state"
	w.addresses = append(w.addresses, forged)
	h.push(textUpdate(1, 101, forged))
	h.wantDeleted(101, 1)
	h.wantMessage(101, localetest.English(ServicesNoSignInReply))
	h.push(textUpdate(2, 202, forged))
	h.wantDeleted(202, 2)
	h.wantMessage(202, localetest.English(ServicesNoSignInReply))
	h.push(textUpdate(3, 101, oauthsim.RedirectURL))
	h.wantDeleted(101, 3)
	h.wantMessage(101, localetest.English(ServicesSignInMalformedReply))
	h.assertNothingReachedTheModel(runtime, 4)
	if requests := w.as.Requests(); len(requests) != 0 {
		t.Fatalf("the authorization server was reached %d times", len(requests))
	}
	if requests := w.sim.Requests(); len(requests) != 0 {
		t.Fatalf("the MCP server was reached %d times", len(requests))
	}
	w.assertHidden(h)
}

// Each outcome of a paste that connects nothing has its reply: an address of an older sign-in
// keeps the current one pending, a malformed or truncated address changes nothing, and a declined
// consent, an expired sign-in, a dropped registration and a refused code each end the sign-in.
func TestServicesSignInPasteOutcomes(t *testing.T) {
	t.Parallel()
	runtime := newControlledRuntime()
	w, options := newSignInWorld(t, harnessOptions{})
	h := newConversationHarnessWithOptions(t, runtime, options)
	h.provision("alice", "account-alice")
	h.start()

	older := w.browse(w.begin(h))
	current := w.browse(w.begin(h))
	h.push(textUpdate(1, 101, older))
	h.wantDeleted(101, 1)
	h.wantMessage(101, ServicesSignInUnmatchedReply(signInTitle))
	truncated, _, _ := strings.Cut(current, "state=")
	for index, text := range []string{current + "&state=again", truncated} {
		updateID := int64(index + 2)
		h.push(textUpdate(updateID, 101, text))
		h.wantDeleted(101, updateID)
		h.wantMessage(101, localetest.English(ServicesSignInMalformedReply))
	}
	h.push(textUpdate(4, 101, current))
	h.wantDeleted(101, 4)
	h.wantMessage(101, signedInBoard)

	w.as.SetDenied(true)
	h.push(textUpdate(5, 101, w.browse(w.begin(h))))
	h.wantDeleted(101, 5)
	h.wantMessage(101, ServicesSignInDeniedReply(signInTitle))
	if reply := ServicesSignInDeniedReply(signInTitle); reply != "Access to Board was not granted. Use /settings to try again." {
		t.Fatalf("denied reply = %q", reply)
	}
	w.as.SetDenied(false)

	late := w.browse(w.begin(h))
	w.advance(11 * time.Minute)
	h.push(textUpdate(6, 101, late))
	h.wantDeleted(101, 6)
	h.wantMessage(101, ServicesSignInExpiredReply(signInTitle))

	w.as.FailNextTokens(oauthsim.FaultInvalidClient)
	h.push(textUpdate(7, 101, w.browse(w.begin(h))))
	h.wantDeleted(101, 7)
	h.wantMessage(101, ServicesSignInRetryReply(signInTitle))

	w.as.FailNextTokens(oauthsim.FaultInvalidGrant)
	h.push(textUpdate(8, 101, w.browse(w.begin(h))))
	h.wantDeleted(101, 8)
	h.wantMessage(101, ServicesSignInFailedReply(signInTitle))
	h.assertNothingReachedTheModel(runtime, 9)
	w.assertHidden(h)
}

// Without an oauth entry nothing is a paste, so a message with the redirect's address passes on as
// any other.
func TestServicesWithoutOAuthEntriesLeaveRedirectAddressesAlone(t *testing.T) {
	t.Parallel()
	runtime := newControlledRuntime()
	_, options := newSignInWorld(t, harnessOptions{}, sharedServer("shop", newListingsServer(t)))
	h := newConversationHarnessWithOptions(t, runtime, options)
	h.provision("alice", "account-alice")
	h.start()

	h.push(textUpdate(1, 101, oauthsim.RedirectURL+"?code=x&state=y"))
	call := receive(t, h.ctx, runtime.calls)
	if call.request.Message != oauthsim.RedirectURL+"?code=x&state=y" {
		t.Fatalf("the model received %q", call.request.Message)
	}
	h.endTurn(call, 1, 101, "noted")
}
