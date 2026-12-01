// Package netguard is the outbound guard for addresses that a model, a user or a remote server
// named. It resolves every host itself and dials only public addresses, so no request or redirect
// can be steered into the home network; an origin the operator named may also reach the home's
// own private ranges.
package netguard

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/vladar107/home-ai-assistant/internal/httpretry"
)

var (
	ErrPrivateAddress   = errors.New("the address is on a private network")
	ErrUnsupportedURL   = errors.New("the address is not a plain http or https address on an allowed port")
	ErrUnresolvable     = errors.New("the address could not be resolved")
	ErrRedirect         = errors.New("the address redirected")
	ErrTooManyRedirects = errors.New("the address redirected too many times")
)

// Resolver looks up the addresses of a host name; *net.Resolver satisfies it.
type Resolver interface {
	LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error)
}

// DialFunc opens a connection to an address the guard has already approved.
type DialFunc func(ctx context.Context, network, address string) (net.Conn, error)

// Options configure a guarded transport or client. Every field is optional.
type Options struct {
	// Service names the client in retry logs and metrics; NewClient only.
	Service string
	// Resolver and Dial replace name resolution and the final connection; nil means the system
	// resolver and a plain dialer. The guard vets every resolved address before Dial sees it, so
	// a test can route approved addresses to a local server without widening the guard.
	Resolver Resolver
	Dial     DialFunc
	// Ports are the only ports a request may name or dial; empty allows any.
	Ports []string
	// CheckURL vets every requested URL, each redirect hop included, after the guard's own checks.
	CheckURL func(*url.URL) error
	// MaxRedirects is how many redirects NewClient follows. Zero follows none: every 3xx response,
	// even one a client would not follow such as a 304, fails with ErrRedirect, from NewTransport's
	// round tripper as well. A transport for a client that handles its own redirects needs more.
	MaxRedirects int
	// Timeout bounds each request and its response headers; zero leaves them unbounded.
	Timeout time.Duration
	// PrivateOrigins are origins such as https://mcp.example.com:8443 that may also resolve to an
	// RFC 1918 or unique local address. Loopback, link-local and every other range stay refused.
	PrivateOrigins []string
	// ExtraRoots holds PEM certificates trusted beside the system roots, by this transport alone.
	ExtraRoots []byte
}

// NewClient returns a client for any method whose every connection goes through the guard, with
// httpretry's retries and the redirect policy of opts.
func NewClient(opts Options) (*http.Client, error) {
	transport, err := NewTransport(opts)
	if err != nil {
		return nil, err
	}
	maximum := opts.MaxRedirects
	return &http.Client{
		Transport: httpretry.New(transport, httpretry.Options{Service: opts.Service}),
		Timeout:   opts.Timeout,
		CheckRedirect: func(_ *http.Request, via []*http.Request) error {
			if maximum <= 0 {
				return ErrRedirect
			}
			if len(via) > maximum {
				return ErrTooManyRedirects
			}
			return nil
		},
	}, nil
}

// NewTransport returns the guarded round tripper alone, without retries, for a client that adds
// its own; with MaxRedirects zero it fails every 3xx response with ErrRedirect.
func NewTransport(opts Options) (http.RoundTripper, error) {
	g, err := newGuard(opts)
	if err != nil {
		return nil, err
	}
	base := &http.Transport{
		Proxy:                 nil,
		DialContext:           g.dialContext,
		ForceAttemptHTTP2:     true,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: opts.Timeout,
		MaxIdleConns:          10,
		IdleConnTimeout:       30 * time.Second,
	}
	if len(opts.ExtraRoots) > 0 {
		roots, err := x509.SystemCertPool()
		if err != nil {
			return nil, errors.New("netguard: the system roots could not be loaded")
		}
		if !roots.AppendCertsFromPEM(opts.ExtraRoots) {
			return nil, errors.New("netguard: the extra roots hold no certificate")
		}
		base.TLSClientConfig = &tls.Config{RootCAs: roots}
	}
	g.base = base
	if opts.MaxRedirects <= 0 {
		return noRedirects{g}, nil
	}
	return g, nil
}

// Check vets target as a transport built with opts would vet a request to it, resolving its host
// without connecting, so a caller can refuse an address before anything is sent to it. The answer
// holds only for now: the transport vets every connection again when it is made.
func Check(ctx context.Context, opts Options, target *url.URL) error {
	g, err := newGuard(opts)
	if err != nil {
		return err
	}
	if err := g.checkURL(target); err != nil {
		return err
	}
	origin, err := originOf(target)
	if err != nil {
		return err
	}
	port := target.Port()
	if port == "" {
		port = map[string]string{"http": "80", "https": "443"}[strings.ToLower(target.Scheme)]
	}
	if !g.portAllowed(port) {
		return ErrUnsupportedURL
	}
	_, err = g.resolve(ctx, target.Hostname(), slices.Contains(g.privateOrigins, origin))
	return err
}

func newGuard(opts Options) (*guard, error) {
	g := &guard{resolver: opts.Resolver, dial: opts.Dial, ports: opts.Ports, check: opts.CheckURL}
	if g.resolver == nil {
		g.resolver = net.DefaultResolver
	}
	if g.dial == nil {
		dialer := &net.Dialer{Timeout: 10 * time.Second}
		g.dial = dialer.DialContext
	}
	for _, raw := range opts.PrivateOrigins {
		origin, err := parseOrigin(raw)
		if err != nil {
			return nil, err
		}
		g.privateOrigins = append(g.privateOrigins, origin)
	}
	return g, nil
}

// noRedirects fails every 3xx response, including those http.Client hands back unfollowed: a 300
// or 304, one without a Location, and a 307 or 308 whose body cannot be sent again.
type noRedirects struct {
	*guard
}

func (t noRedirects) RoundTrip(request *http.Request) (*http.Response, error) {
	response, err := t.guard.RoundTrip(request)
	if err != nil {
		return nil, err
	}
	if response.StatusCode >= 300 && response.StatusCode < 400 {
		_ = response.Body.Close()
		return nil, ErrRedirect
	}
	return response, nil
}

// guard refuses anything but http and https, and resolves every host itself so that each
// connection goes only to a public address, or to a home address for an allowed origin.
type guard struct {
	base           *http.Transport
	resolver       Resolver
	dial           DialFunc
	ports          []string
	check          func(*url.URL) error
	privateOrigins []string
}

type privateAllowedKey struct{}

func (g *guard) RoundTrip(request *http.Request) (*http.Response, error) {
	if err := g.checkURL(request.URL); err != nil {
		if request.Body != nil {
			_ = request.Body.Close()
		}
		return nil, err
	}
	// The transport pools connections by scheme, host and port, so a connection dialed under this
	// allowance only ever serves requests to the same origin.
	if origin, err := originOf(request.URL); err == nil && slices.Contains(g.privateOrigins, origin) {
		request = request.WithContext(context.WithValue(request.Context(), privateAllowedKey{}, true))
	}
	return g.base.RoundTrip(request)
}

func (g *guard) CloseIdleConnections() {
	g.base.CloseIdleConnections()
}

// checkURL refuses what the dialer cannot see: the scheme, credentials in the address, and a port
// outside the allowed ones.
func (g *guard) checkURL(target *url.URL) error {
	if target == nil || (target.Scheme != "http" && target.Scheme != "https") || target.User != nil || target.Hostname() == "" {
		return ErrUnsupportedURL
	}
	if port := target.Port(); port != "" && !g.portAllowed(port) {
		return ErrUnsupportedURL
	}
	if g.check != nil {
		return g.check(target)
	}
	return nil
}

func (g *guard) portAllowed(port string) bool {
	return len(g.ports) == 0 || slices.Contains(g.ports, port)
}

func (g *guard) dialContext(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil || !g.portAllowed(port) {
		return nil, ErrUnsupportedURL
	}
	privateAllowed, _ := ctx.Value(privateAllowedKey{}).(bool)
	addresses, err := g.resolve(ctx, host, privateAllowed)
	if err != nil {
		return nil, err
	}
	var last error
	for _, addr := range addresses {
		conn, err := g.dial(ctx, network, net.JoinHostPort(addr.String(), port))
		if err == nil {
			return conn, nil
		}
		last = err
	}
	return nil, last
}

// resolve returns the host's addresses only when every one of them is allowed, so a name that
// mixes public and private answers cannot be steered to the private one.
func (g *guard) resolve(ctx context.Context, host string, privateAllowed bool) ([]netip.Addr, error) {
	allowed := func(addr netip.Addr) bool {
		return publicAddress(addr) || (privateAllowed && homeAddress(addr))
	}
	if literal, err := netip.ParseAddr(strings.Trim(host, "[]")); err == nil {
		if !allowed(literal) {
			return nil, ErrPrivateAddress
		}
		return []netip.Addr{literal}, nil
	}
	addresses, err := g.resolver.LookupNetIP(ctx, "ip", host)
	if err != nil || len(addresses) == 0 {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, ErrUnresolvable
	}
	for _, addr := range addresses {
		if !allowed(addr) {
			return nil, ErrPrivateAddress
		}
	}
	return addresses, nil
}

// parseOrigin reads an operator-named origin: scheme, host and optional port, nothing else.
func parseOrigin(raw string) (string, error) {
	invalid := errors.New("netguard: a private origin is not a plain http or https origin")
	parsed, err := url.Parse(raw)
	if err != nil || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" ||
		(parsed.Path != "" && parsed.Path != "/") {
		return "", invalid
	}
	origin, err := originOf(parsed)
	if err != nil {
		return "", invalid
	}
	return origin, nil
}

// originOf names a URL's origin with its scheme and host in lower case and its port explicit.
func originOf(target *url.URL) (string, error) {
	scheme := strings.ToLower(target.Scheme)
	host := strings.ToLower(target.Hostname())
	port := target.Port()
	if port == "" {
		switch scheme {
		case "http":
			port = "80"
		case "https":
			port = "443"
		}
	}
	if (scheme != "http" && scheme != "https") || host == "" {
		return "", ErrUnsupportedURL
	}
	return scheme + "://" + net.JoinHostPort(host, port), nil
}
