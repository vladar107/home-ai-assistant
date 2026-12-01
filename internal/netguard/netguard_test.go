package netguard_test

import (
	"context"
	"crypto/tls"
	"encoding/pem"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/vladar107/home-ai-assistant/internal/netguard"
)

// names maps the host names the tests use to what a resolver would answer for them. The guard
// vets these answers; the dial hook then routes every approved connection to a local test server.
var names = map[string][]netip.Addr{
	"example.com":            {netip.MustParseAddr("93.184.215.14")},
	"public.example.com":     {netip.MustParseAddr("93.184.215.14")},
	"service.example.com":    {netip.MustParseAddr("10.0.0.7")},
	"other.example.com":      {netip.MustParseAddr("10.0.0.7")},
	"ula.example.com":        {netip.MustParseAddr("fd00::7")},
	"loopback.example.com":   {netip.MustParseAddr("127.0.0.1")},
	"linklocal.example.com":  {netip.MustParseAddr("169.254.169.254")},
	"linklocal6.example.com": {netip.MustParseAddr("fe80::1")},
	"mapped.example.com":     {netip.MustParseAddr("::ffff:127.0.0.1")},
	"nat64.example.com":      {netip.MustParseAddr("64:ff9b::a00:7")},
	"mixed.example.com":      {netip.MustParseAddr("93.184.215.14"), netip.MustParseAddr("10.0.0.7")},
}

type resolver struct{}

func (resolver) LookupNetIP(_ context.Context, _, host string) ([]netip.Addr, error) {
	addresses, found := names[strings.ToLower(host)]
	if !found {
		return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
	}
	return addresses, nil
}

type fixture struct {
	t      *testing.T
	server *httptest.Server

	mu     sync.Mutex
	dialed []string
}

// newFixture serves every request with its method and body, and redirects /redirect, /loop and
// /to-home. /status/NNN answers that status with a Location, and /bare a 302 without one.
func newFixture(t *testing.T, tlsServer bool) *fixture {
	t.Helper()
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if code, err := strconv.Atoi(strings.TrimPrefix(r.URL.Path, "/status/")); err == nil {
			w.Header().Set("Location", "/landing")
			w.WriteHeader(code)
			return
		}
		switch r.URL.Path {
		case "/bare":
			w.WriteHeader(http.StatusFound)
			return
		case "/redirect":
			http.Redirect(w, r, "/landing", http.StatusTemporaryRedirect)
			return
		case "/loop":
			http.Redirect(w, r, "/loop", http.StatusFound)
			return
		case "/to-home":
			http.Redirect(w, r, "http://10.0.0.7/", http.StatusFound)
			return
		}
		body, _ := io.ReadAll(r.Body)
		_, _ = io.WriteString(w, r.Method+" "+r.URL.Path+" "+string(body))
	})
	f := &fixture{t: t}
	f.server = httptest.NewUnstartedServer(handler)
	f.server.Config.ErrorLog = log.New(io.Discard, "", 0)
	if tlsServer {
		f.server.StartTLS()
	} else {
		f.server.Start()
	}
	t.Cleanup(f.server.Close)
	return f
}

func (f *fixture) options() netguard.Options {
	return netguard.Options{
		Service:  "test",
		Resolver: resolver{},
		Dial: func(ctx context.Context, _, address string) (net.Conn, error) {
			f.mu.Lock()
			f.dialed = append(f.dialed, address)
			f.mu.Unlock()
			var dialer net.Dialer
			return dialer.DialContext(ctx, "tcp", f.server.Listener.Addr().String())
		},
	}
}

func (f *fixture) client(opts netguard.Options) *http.Client {
	f.t.Helper()
	client, err := netguard.NewClient(opts)
	if err != nil {
		f.t.Fatal(err)
	}
	f.t.Cleanup(client.CloseIdleConnections)
	return client
}

func (f *fixture) dialedHosts() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var hosts []string
	for _, address := range f.dialed {
		host, _, _ := net.SplitHostPort(address)
		hosts = append(hosts, host)
	}
	return hosts
}

// send makes one request and returns its body, or the error.
func send(t *testing.T, client *http.Client, method, target string) (string, error) {
	t.Helper()
	var body io.Reader
	if method == http.MethodPost {
		body = strings.NewReader("grant_type=example")
	}
	request, err := http.NewRequestWithContext(t.Context(), method, target, body)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := client.Do(request)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(data), nil
}

func wantRefused(t *testing.T, client *http.Client, method, target string, want error) {
	t.Helper()
	if body, err := send(t, client, method, target); !errors.Is(err, want) {
		t.Fatalf("%s %s = %q, %v; want %v", method, target, body, err, want)
	}
}

func wantServed(t *testing.T, client *http.Client, method, target, want string) {
	t.Helper()
	body, err := send(t, client, method, target)
	if err != nil {
		t.Fatalf("%s %s: %v", method, target, err)
	}
	if !strings.HasPrefix(body, want) {
		t.Fatalf("%s %s = %q, want %q", method, target, body, want)
	}
}

func TestRefusesEveryNonPublicAddress(t *testing.T) {
	t.Parallel()
	f := newFixture(t, false)
	client := f.client(f.options())

	for _, method := range []string{http.MethodGet, http.MethodPost} {
		for _, target := range []string{
			"http://127.0.0.1/",
			"http://10.0.0.7/",
			"http://172.16.0.1/",
			"http://192.168.1.1/",
			"http://[fd00::7]/",
			"http://169.254.169.254/",
			"http://[fe80::1]/",
			"http://[::1]/",
			"http://[::ffff:127.0.0.1]/",
			"http://[::ffff:10.0.0.7]/",
			"http://[64:ff9b::a00:7]/",
			"http://[2002:a00:7::]/",
			"http://100.64.0.1/",
			"http://0.0.0.0/",
			"http://service.example.com/",
			"http://loopback.example.com/",
			"http://linklocal.example.com/",
			"http://linklocal6.example.com/",
			"http://mapped.example.com/",
			"http://nat64.example.com/",
			"http://mixed.example.com/",
		} {
			wantRefused(t, client, method, target, netguard.ErrPrivateAddress)
		}
		wantRefused(t, client, method, "ftp://public.example.com/", netguard.ErrUnsupportedURL)
		wantRefused(t, client, method, "http://user:secret@public.example.com/", netguard.ErrUnsupportedURL)
		wantRefused(t, client, method, "http://unknown.example.com/", netguard.ErrUnresolvable)
	}
	wantServed(t, client, http.MethodGet, "http://public.example.com/page", "GET /page ")
	wantServed(t, client, http.MethodPost, "http://public.example.com/token", "POST /token grant_type=example")

	for _, host := range f.dialedHosts() {
		if host != "93.184.215.14" {
			t.Fatalf("the guard dialed %s", host)
		}
	}
}

func TestAllowedOriginsReachOnlyHomeRanges(t *testing.T) {
	t.Parallel()
	f := newFixture(t, false)
	opts := f.options()
	opts.PrivateOrigins = []string{
		"http://service.example.com",
		"http://ula.example.com/",
		"http://10.0.0.8:80",
		"http://loopback.example.com",
		"http://linklocal.example.com",
		"http://linklocal6.example.com",
		"http://mapped.example.com",
		"http://nat64.example.com",
	}
	client := f.client(opts)

	for _, method := range []string{http.MethodGet, http.MethodPost} {
		wantServed(t, client, method, "http://service.example.com/mcp", method+" /mcp")
		wantServed(t, client, method, "http://SERVICE.example.com:80/mcp", method+" /mcp")
		wantServed(t, client, method, "http://ula.example.com/mcp", method+" /mcp")
		wantServed(t, client, method, "http://10.0.0.8/mcp", method+" /mcp")
		wantServed(t, client, method, "http://public.example.com/mcp", method+" /mcp")
		for _, target := range []string{
			"http://other.example.com/",
			"http://service.example.com:8080/",
			"https://service.example.com/",
			"http://10.0.0.7/",
			"http://loopback.example.com/",
			"http://linklocal.example.com/",
			"http://linklocal6.example.com/",
			"http://mapped.example.com/",
			"http://nat64.example.com/",
		} {
			wantRefused(t, client, method, target, netguard.ErrPrivateAddress)
		}
	}

	other := f.client(f.options())
	wantRefused(t, other, http.MethodGet, "http://service.example.com/", netguard.ErrPrivateAddress)

	for _, host := range f.dialedHosts() {
		switch host {
		case "10.0.0.7", "10.0.0.8", "fd00::7", "93.184.215.14":
		default:
			t.Fatalf("the guard dialed %s", host)
		}
	}
}

func TestRedirects(t *testing.T) {
	t.Parallel()
	f := newFixture(t, false)
	none := f.client(f.options())
	wantRefused(t, none, http.MethodGet, "http://public.example.com/redirect", netguard.ErrRedirect)
	wantRefused(t, none, http.MethodPost, "http://public.example.com/redirect", netguard.ErrRedirect)

	opts := f.options()
	opts.MaxRedirects = 3
	bounded := f.client(opts)
	wantServed(t, bounded, http.MethodGet, "http://public.example.com/redirect", "GET /landing")
	wantRefused(t, bounded, http.MethodGet, "http://public.example.com/loop", netguard.ErrTooManyRedirects)
	wantRefused(t, bounded, http.MethodGet, "http://public.example.com/to-home", netguard.ErrPrivateAddress)
}

// onceReader is a request body http.Client cannot rewind, since the request has no GetBody.
type onceReader struct{ io.Reader }

// In no-redirect mode, a 3xx response that http.Client would hand back unfollowed fails too.
func TestNoRedirectModeRefusesEvery3xx(t *testing.T) {
	t.Parallel()
	f := newFixture(t, false)
	none := f.client(f.options())
	for _, target := range []string{"/status/300", "/status/301", "/status/303", "/status/304", "/status/307", "/status/308", "/status/399", "/bare"} {
		wantRefused(t, none, http.MethodGet, "http://public.example.com"+target, netguard.ErrRedirect)
	}
	for _, code := range []string{"307", "308"} {
		request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://public.example.com/status/"+code, onceReader{strings.NewReader("grant_type=example")})
		if err != nil {
			t.Fatal(err)
		}
		if request.GetBody != nil {
			t.Fatal("the body can be rewound")
		}
		if resp, err := none.Do(request); !errors.Is(err, netguard.ErrRedirect) {
			if resp != nil {
				resp.Body.Close()
			}
			t.Fatalf("POST to a %s = %v, want %v", code, err, netguard.ErrRedirect)
		}
	}
	wantServed(t, none, http.MethodGet, "http://public.example.com/status/200", "")

	opts := f.options()
	opts.MaxRedirects = 3
	bounded := f.client(opts)
	if body, err := send(t, bounded, http.MethodGet, "http://public.example.com/status/304"); err != nil || body != "" {
		t.Fatalf("a 304 with redirects allowed = %q, %v", body, err)
	}
}

// A transport alone refuses redirects in no-redirect mode and hands them to its client otherwise.
func TestTransportRedirectModes(t *testing.T) {
	t.Parallel()
	f := newFixture(t, false)
	roundTrip := func(opts netguard.Options) (*http.Response, error) {
		transport, err := netguard.NewTransport(opts)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(transport.(interface{ CloseIdleConnections() }).CloseIdleConnections)
		request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://public.example.com/redirect", nil)
		if err != nil {
			t.Fatal(err)
		}
		return transport.RoundTrip(request)
	}
	if resp, err := roundTrip(f.options()); !errors.Is(err, netguard.ErrRedirect) || resp != nil {
		t.Fatalf("no-redirect transport = %v, %v", resp, err)
	}
	opts := f.options()
	opts.MaxRedirects = 1
	resp, err := roundTrip(opts)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusTemporaryRedirect || resp.Header.Get("Location") != "/landing" {
		t.Fatalf("redirecting transport = %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
}

func TestExtraRootsTrustOnlyTheirOwnClient(t *testing.T) {
	t.Parallel()
	f := newFixture(t, true)
	opts := f.options()
	opts.ExtraRoots = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: f.server.Certificate().Raw})
	trusting := f.client(opts)
	plain := f.client(f.options())

	wantServed(t, trusting, http.MethodPost, "https://example.com/token", "POST /token grant_type=example")
	_, err := send(t, plain, http.MethodGet, "https://example.com/")
	var verification *tls.CertificateVerificationError
	if !errors.As(err, &verification) {
		t.Fatalf("a client without the extra roots trusted the server: %v", err)
	}
	wantServed(t, trusting, http.MethodGet, "https://example.com/again", "GET /again")
}

func TestRefusesInvalidOptions(t *testing.T) {
	t.Parallel()
	for _, opts := range []netguard.Options{
		{PrivateOrigins: []string{"https://service.example.com/mcp"}},
		{PrivateOrigins: []string{"https://service.example.com/?q=1"}},
		{PrivateOrigins: []string{"https://user@service.example.com"}},
		{PrivateOrigins: []string{"ftp://service.example.com"}},
		{PrivateOrigins: []string{"service.example.com"}},
		{ExtraRoots: []byte("not a certificate")},
	} {
		if _, err := netguard.NewClient(opts); err == nil {
			t.Fatalf("options %+v were accepted", opts)
		}
	}
}

func TestCheckVetsWithoutConnecting(t *testing.T) {
	t.Parallel()
	f := newFixture(t, false)
	opts := f.options()
	opts.Ports = []string{"443", "8443"}
	opts.PrivateOrigins = []string{"https://service.example.com"}
	cases := []struct {
		target string
		want   error
	}{
		{"https://public.example.com/token", nil},
		{"https://service.example.com/token", nil},
		{"https://SERVICE.example.com:443/token", nil},
		{"https://other.example.com/token", netguard.ErrPrivateAddress},
		{"https://service.example.com:8443/token", netguard.ErrPrivateAddress},
		{"https://loopback.example.com/token", netguard.ErrPrivateAddress},
		{"https://127.0.0.1:8443/token", netguard.ErrPrivateAddress},
		{"https://unknown.example.com/token", netguard.ErrUnresolvable},
		{"http://public.example.com/token", netguard.ErrUnsupportedURL},
		{"https://public.example.com:9443/token", netguard.ErrUnsupportedURL},
		{"https://user@public.example.com/token", netguard.ErrUnsupportedURL},
		{"javascript:alert(1)", netguard.ErrUnsupportedURL},
	}
	for _, c := range cases {
		target, err := url.Parse(c.target)
		if err != nil {
			t.Fatal(err)
		}
		if err := netguard.Check(t.Context(), opts, target); !errors.Is(err, c.want) {
			t.Errorf("%s: got %v, want %v", c.target, err, c.want)
		}
	}
	if hosts := f.dialedHosts(); len(hosts) != 0 {
		t.Fatalf("Check dialed %v", hosts)
	}
}
