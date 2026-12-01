package oauth_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/vladar107/home-ai-assistant/internal/connectors/mcp/oauth"
	"github.com/vladar107/home-ai-assistant/internal/testutil/mcpsim"
	"github.com/vladar107/home-ai-assistant/internal/testutil/oauthsim"
)

// markedBytes are the randomness a test injects into Begin, so it knows the verifier and the
// state drawn from it and can search errors for them.
var markedBytes = bytes.Repeat([]byte(oauthsim.Marker), 4)

func markedRandom() io.Reader { return bytes.NewReader(markedBytes) }

var (
	markedVerifier = base64.RawURLEncoding.EncodeToString(markedBytes[:32])
	markedState    = base64.RawURLEncoding.EncodeToString(markedBytes[32:64])
)

// assertClean fails when an error's text carries an address, anything the simulator issued or
// said, the marked verifier or state, or one of secrets.
func assertClean(t *testing.T, err error, secrets ...string) {
	t.Helper()
	if err == nil {
		return
	}
	text := err.Error()
	for _, secret := range append([]string{"://", oauthsim.Marker, oauthsim.ErrorDescription, markedVerifier, markedState}, secrets...) {
		if secret != "" && strings.Contains(text, secret) {
			t.Errorf("error %q carries %q", text, secret)
		}
	}
}

// flow is a discovered world with the guard and client a Connect would use.
type flow struct {
	*world
	found  oauth.Discovery
	guard  *oauth.Guard
	client oauth.ClientAuth
}

// newFlow discovers a world after setup has configured it; setup may be nil.
func newFlow(t *testing.T, setup func(*world)) *flow {
	t.Helper()
	w := newWorld(t, "")
	if setup != nil {
		setup(w)
	}
	found, err := w.discover()
	if err != nil {
		t.Fatal(err)
	}
	guard, err := oauth.NewGuard(w.serverURL, w.settings, w.base)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(guard.CloseIdleConnections)
	return &flow{world: w, found: found, guard: guard, client: oauth.PublicClient(oauthsim.ClientID)}
}

// begin starts an authorization for the scopes RequestScopes picks, drawing from random.
func (f *flow) begin(random io.Reader) *oauth.Pending {
	f.t.Helper()
	scopes, err := oauth.RequestScopes(f.found, f.settings.Scopes)
	if err != nil {
		f.t.Fatal(err)
	}
	pending, err := oauth.Begin(oauth.AuthorizationRequest{
		Discovery:   f.found,
		Client:      f.client,
		RedirectURL: oauthsim.RedirectURL,
		Scopes:      scopes,
		Maximum:     f.settings.Scopes,
		Random:      random,
	})
	if err != nil {
		f.t.Fatal(err)
	}
	return pending
}

// browse plays the user's browser on the consent link and returns the address it ends on. The
// simulator knows itself only by its loopback address, so the link is opened there, and an iss
// naming that address is put back under the world's name for the issuer.
func (f *flow) browse(pending *oauth.Pending) string {
	f.t.Helper()
	link, err := url.Parse(pending.URL)
	if err != nil {
		f.t.Fatal(err)
	}
	link.Host = net.JoinHostPort("127.0.0.1", link.Port())
	location, err := f.as.Visit(link.String())
	if err != nil {
		f.t.Fatal(err)
	}
	landed, err := url.Parse(location)
	if err != nil {
		f.t.Fatal(err)
	}
	if query := landed.Query(); query.Get("iss") == f.as.Issuer() {
		query.Set("iss", f.issuer)
		landed.RawQuery = query.Encode()
	}
	return landed.String()
}

// complete parses and verifies a pasted address and exchanges its code.
func (f *flow) complete(pending *oauth.Pending, address string) (oauth.Tokens, error) {
	f.t.Helper()
	paste, err := oauth.ParsePaste(address, oauthsim.RedirectURL)
	if err != nil {
		f.t.Fatal(err)
	}
	code, err := pending.Verify(paste)
	if err != nil {
		return oauth.Tokens{}, err
	}
	return oauth.Exchange(f.t.Context(), f.guard, pending, code)
}

func challengeOf(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func TestAuthorizationAndCodeExchange(t *testing.T) {
	t.Parallel()
	f := newFlow(t, nil)
	pending := f.begin(markedRandom())

	link, err := url.Parse(pending.URL)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := link.Scheme+"://"+link.Host+link.Path, f.issuer+oauthsim.AuthorizePath; got != want {
		t.Fatalf("link endpoint = %q, want %q", got, want)
	}
	wantQuery := url.Values{
		"response_type":         {"code"},
		"client_id":             {oauthsim.ClientID},
		"redirect_uri":          {oauthsim.RedirectURL},
		"code_challenge":        {challengeOf(markedVerifier)},
		"code_challenge_method": {"S256"},
		"state":                 {markedState},
		"resource":              {f.serverURL},
		"scope":                 {"read"},
	}
	if got := link.Query(); !reflect.DeepEqual(got, wantQuery) {
		t.Fatalf("link query = %v, want %v", got, wantQuery)
	}

	paste, err := oauth.ParsePaste(f.browse(pending), oauthsim.RedirectURL)
	if err != nil {
		t.Fatal(err)
	}
	code, err := pending.Verify(paste)
	if err != nil {
		t.Fatal(err)
	}
	tokens, err := oauth.Exchange(t.Context(), f.guard, pending, code)
	if err != nil {
		t.Fatal(err)
	}

	requests := f.as.TokenRequests()
	if len(requests) != 1 {
		t.Fatalf("token requests = %d, want 1", len(requests))
	}
	request := requests[0]
	for name, want := range map[string]string{
		"grant_type":    "authorization_code",
		"code":          code,
		"redirect_uri":  oauthsim.RedirectURL,
		"code_verifier": markedVerifier,
		"resource":      f.serverURL,
		"client_id":     oauthsim.ClientID,
	} {
		if got := request.Form.Get(name); got != want {
			t.Errorf("token request %s = %q, want %q", name, got, want)
		}
	}
	if request.AuthMethod != "none" || request.Status != 200 {
		t.Errorf("token request authenticated %q and was answered %d", request.AuthMethod, request.Status)
	}
	info, live := f.as.Introspect(tokens.AccessToken)
	if !live || info.Resource != f.serverURL {
		t.Fatalf("access token live %v for %q", live, info.Resource)
	}
	if tokens.RefreshToken == "" || tokens.ExpiresIn.Hours() != 1 || !reflect.DeepEqual(tokens.Scopes, []string{"read"}) {
		t.Fatalf("tokens: refresh %v, lifetime %v, scopes %v", tokens.RefreshToken != "", tokens.ExpiresIn, tokens.Scopes)
	}

	copied := *pending
	printed := fmt.Sprintf("%v %+v %#v %v %+v %#v %v %+v %#v %v %#v", tokens, tokens, tokens, pending, pending, pending,
		copied, copied, copied, paste, f.client)
	for _, secret := range []string{oauthsim.Marker, markedVerifier, markedState, "://"} {
		if strings.Contains(printed, secret) {
			t.Errorf("printed values carry %q: %s", secret, printed)
		}
	}
}

func TestPastesThatCompleteNothing(t *testing.T) {
	t.Parallel()
	notAdvertised := func(w *world) {
		w.as.EditMetadata(func(m *oauthsim.Metadata) { m.AuthorizationResponseIssParameterSupported = false })
	}
	cases := []struct {
		name     string
		setup    func(*world)
		iss      oauthsim.IssMode
		denied   bool
		tamper   func(url.Values)
		want     error
		consumes bool
	}{
		{name: "iss of another server", iss: oauthsim.IssWrong, want: oauth.ErrIssMismatch, consumes: true},
		{name: "no iss where advertised", iss: oauthsim.IssAbsent, want: oauth.ErrIssMismatch, consumes: true},
		{name: "iss of another server where not advertised", setup: notAdvertised, iss: oauthsim.IssWrong, want: oauth.ErrIssMismatch, consumes: true},
		{name: "empty iss where not advertised", setup: notAdvertised, tamper: func(q url.Values) { q.Set("iss", "") }, want: oauth.ErrIssMismatch, consumes: true},
		{name: "issuer differing by a trailing slash", tamper: func(q url.Values) { q.Set("iss", q.Get("iss")+"/") }, want: oauth.ErrIssMismatch, consumes: true},
		{name: "unknown state", tamper: func(q url.Values) { q.Set("state", markedVerifier) }, want: oauth.ErrStateUnmatched},
		{name: "no state", tamper: func(q url.Values) { q.Del("state") }, want: oauth.ErrStateUnmatched},
		{name: "denied consent", denied: true, want: oauth.ErrDenied, consumes: true},
		{name: "denied consent from another server", denied: true, iss: oauthsim.IssWrong, want: oauth.ErrIssMismatch, consumes: true},
		{name: "another error", tamper: func(q url.Values) { q.Del("code"); q.Set("error", "server_error") }, want: oauth.ErrAuthorizationFailed, consumes: true},
		{name: "no code", tamper: func(q url.Values) { q.Del("code") }, want: oauth.ErrAuthorizationFailed, consumes: true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := newFlow(t, c.setup)
			f.as.SetIss(c.iss)
			f.as.SetDenied(c.denied)
			pending := f.begin(markedRandom())
			address := f.browse(pending)
			if c.tamper != nil {
				landed, err := url.Parse(address)
				if err != nil {
					t.Fatal(err)
				}
				query := landed.Query()
				c.tamper(query)
				landed.RawQuery = query.Encode()
				address = landed.String()
			}
			_, err := f.complete(pending, address)
			if !errors.Is(err, c.want) {
				t.Fatalf("err = %v, want %v", err, c.want)
			}
			assertClean(t, err)
			if got := oauth.ConsumesPending(err); got != c.consumes {
				t.Errorf("ConsumesPending = %v, want %v", got, c.consumes)
			}
			if requests := f.as.TokenRequests(); len(requests) != 0 {
				t.Errorf("token requests = %d, want none", len(requests))
			}
		})
	}
}

func TestNoIssWhereNotAdvertisedCompletes(t *testing.T) {
	t.Parallel()
	f := newFlow(t, func(w *world) {
		w.as.EditMetadata(func(m *oauthsim.Metadata) { m.AuthorizationResponseIssParameterSupported = false })
	})
	pending := f.begin(nil)
	address := f.browse(pending)
	if strings.Contains(address, "iss=") {
		t.Fatalf("the redirect carries iss: %s", address)
	}
	if _, err := f.complete(pending, address); err != nil {
		t.Fatal(err)
	}
}

func TestAnotherStateLeavesThePendingAuthorizationUsable(t *testing.T) {
	t.Parallel()
	f := newFlow(t, nil)
	pending := f.begin(markedRandom())
	other := f.begin(nil)

	_, err := f.complete(pending, f.browse(other))
	if !errors.Is(err, oauth.ErrStateUnmatched) || oauth.ConsumesPending(err) {
		t.Fatalf("err = %v, want a state mismatch that keeps the pending authorization", err)
	}
	assertClean(t, err)
	if requests := f.as.TokenRequests(); len(requests) != 0 {
		t.Fatalf("token requests = %d, want none", len(requests))
	}

	if _, err := f.complete(pending, f.browse(pending)); err != nil {
		t.Fatal(err)
	}
	if requests := f.as.TokenRequests(); len(requests) != 1 || requests[0].Form.Get("code_verifier") != markedVerifier {
		t.Fatalf("token requests = %+v, want one with the pending verifier", requests)
	}
}

func TestChallengeScopeBeyondTheMaximumIsRefused(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "")
	w.config.Scopes = []string{"read", "write"}
	found, err := w.discover()
	if err != nil {
		t.Fatal(err)
	}
	_, err = oauth.RequestScopes(found, w.settings.Scopes)
	if !errors.Is(err, oauth.ErrScopeExceeded) || oauth.ClassOf(err) != oauth.ClassScopeExceeded {
		t.Fatalf("err = %v (%s), want scope_exceeded", err, oauth.ClassOf(err))
	}
	if err.Error() != "this service asks for more access than the household allows" {
		t.Fatalf("err = %q", err)
	}
	var excess *oauth.ScopeError
	if !errors.As(err, &excess) || !reflect.DeepEqual(excess.Excess, []string{"write"}) {
		t.Fatalf("excess = %+v, want write", excess)
	}
}

func TestRequestWithoutChallengeIsCappedAndAsksForOfflineAccess(t *testing.T) {
	t.Parallel()
	f := newFlow(t, func(w *world) {
		w.config.Challenge = mcpsim.ChallengeNoScope
		w.config.ScopesSupported = []string{"read", "write", "admin"}
		w.settings.Scopes = []string{"read", "write"}
		w.as.EditMetadata(func(m *oauthsim.Metadata) {
			m.ScopesSupported = []string{"read", "write", "admin", oauth.OfflineAccess}
		})
	})
	pending := f.begin(nil)
	if !reflect.DeepEqual(pending.Scopes, []string{"read", "write", oauth.OfflineAccess}) {
		t.Fatalf("requested %v", pending.Scopes)
	}
	link, err := url.Parse(pending.URL)
	if err != nil {
		t.Fatal(err)
	}
	if got := link.Query().Get("scope"); got != "read write offline_access" {
		t.Fatalf("scope = %q", got)
	}
	tokens, err := f.complete(pending, f.browse(pending))
	if err != nil {
		t.Fatalf("a grant with offline_access beyond the maximum was refused: %v", err)
	}
	if !reflect.DeepEqual(tokens.Scopes, []string{"read", "write", oauth.OfflineAccess}) {
		t.Fatalf("granted %v", tokens.Scopes)
	}
}

func TestNoScopeParameterWhenNothingIsRequested(t *testing.T) {
	t.Parallel()
	f := newFlow(t, func(w *world) {
		w.config.Challenge = mcpsim.ChallengeNone
		w.config.ScopesSupported = nil
		w.settings.Scopes = []string{}
	})
	pending := f.begin(nil)
	link, err := url.Parse(pending.URL)
	if err != nil {
		t.Fatal(err)
	}
	if link.Query().Has("scope") {
		t.Fatalf("the link carries a scope: %v", link.Query())
	}
	tokens, err := f.complete(pending, f.browse(pending))
	if err != nil {
		t.Fatal(err)
	}
	if len(tokens.Scopes) != 0 {
		t.Fatalf("granted %v", tokens.Scopes)
	}
}

func TestRequestScopes(t *testing.T) {
	t.Parallel()
	maximum := []string{"read", "write"}
	cases := []struct {
		name  string
		found oauth.Discovery
		max   []string
		want  []string
		err   error
	}{
		{name: "challenge within the maximum", found: oauth.Discovery{ChallengeScopes: []string{"write"}, ResourceScopes: []string{"read"}}, max: maximum, want: []string{"write"}},
		{name: "challenge beyond the maximum", found: oauth.Discovery{ChallengeScopes: []string{"read", "admin"}}, max: maximum, err: oauth.ErrScopeExceeded},
		{name: "challenge naming offline_access", found: oauth.Discovery{ChallengeScopes: []string{"read", oauth.OfflineAccess}}, max: maximum, want: []string{"read", oauth.OfflineAccess}},
		{name: "resource scopes narrowed", found: oauth.Discovery{ResourceScopes: []string{"admin", "write"}}, max: maximum, want: []string{"write"}},
		{name: "resource scopes outside the maximum", found: oauth.Discovery{ResourceScopes: []string{"admin"}}, max: maximum, want: nil},
		{name: "neither names scopes", max: maximum, want: []string{"read", "write"}},
		{name: "empty maximum", max: []string{}, want: nil},
		{name: "offline_access listed", found: oauth.Discovery{ServerScopes: []string{"read", oauth.OfflineAccess}}, max: maximum, want: []string{"read", "write", oauth.OfflineAccess}},
		{name: "offline_access not listed", found: oauth.Discovery{ServerScopes: []string{"read"}}, max: []string{"read"}, want: []string{"read"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			got, err := oauth.RequestScopes(c.found, c.max)
			if !errors.Is(err, c.err) || (c.err == nil && err != nil) {
				t.Fatalf("err = %v, want %v", err, c.err)
			}
			if !reflect.DeepEqual(got, c.want) {
				t.Fatalf("scopes = %#v, want %#v", got, c.want)
			}
		})
	}
}

func TestStepUpScopes(t *testing.T) {
	t.Parallel()
	maximum := []string{"read", "write", "share"}
	got, err := oauth.StepUpScopes([]string{"read", oauth.OfflineAccess}, []string{"write", "read"}, maximum)
	if err != nil || !reflect.DeepEqual(got, []string{"read", oauth.OfflineAccess, "write"}) {
		t.Fatalf("StepUpScopes = %v, %v", got, err)
	}
	if _, err := oauth.StepUpScopes([]string{"read"}, []string{"admin"}, maximum); !errors.Is(err, oauth.ErrScopeExceeded) {
		t.Fatalf("a challenge beyond the maximum gave %v", err)
	}
}

func TestParsePaste(t *testing.T) {
	t.Parallel()
	address := oauthsim.RedirectURL + "?code=abc&state=xyz"
	cases := []struct {
		name string
		text string
		want error
	}{
		{"the redirect", address, nil},
		{"surrounded by whitespace", "\n  " + address + " \t\n", nil},
		{"scheme in another case", strings.Replace(address, "http://", "HTTP://", 1), nil},
		{"another port", strings.Replace(address, ":53682", ":53683", 1), oauth.ErrNotRedirect},
		{"another path", strings.Replace(address, "/callback", "/callback/more", 1), oauth.ErrNotRedirect},
		{"another host", strings.Replace(address, "127.0.0.1", "localhost", 1), oauth.ErrNotRedirect},
		{"https", strings.Replace(address, "http://", "https://", 1), oauth.ErrNotRedirect},
		{"plain text", "thanks, done", oauth.ErrNotRedirect},
		{"not an address", "http://[::1", oauth.ErrMalformedPaste},
		{"a malformed query", oauthsim.RedirectURL + "?code=a;b", oauth.ErrMalformedPaste},
		{"code twice", address + "&code=abd", oauth.ErrMalformedPaste},
		{"state twice", address + "&state=xyz", oauth.ErrMalformedPaste},
		{"iss twice", address + "&iss=https%3A%2F%2Fauth.example.org&iss=https%3A%2F%2Fauth.example.org", oauth.ErrMalformedPaste},
		{"error twice", address + "&error=access_denied&error=server_error", oauth.ErrMalformedPaste},
		{"another parameter twice", address + "&extra=1&extra=2", nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			_, err := oauth.ParsePaste(c.text, oauthsim.RedirectURL)
			if !errors.Is(err, c.want) || (c.want == nil && err != nil) {
				t.Fatalf("err = %v, want %v", err, c.want)
			}
			assertClean(t, err, "abc", "xyz")
		})
	}
}
