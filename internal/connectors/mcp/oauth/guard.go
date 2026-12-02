package oauth

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"slices"
	"time"

	"github.com/vladar107/home-ai-assistant/internal/config"
	"github.com/vladar107/home-ai-assistant/internal/integration"
	"github.com/vladar107/home-ai-assistant/internal/netguard"
)

const (
	// MaximumResponseBytes caps every answer read during sign-in and token handling.
	MaximumResponseBytes = 64 << 10

	requestTimeout = 10 * time.Second
	retryService   = "mcp_oauth"
)

// Guard is the only way this package reaches the network for one catalog entry: https only, no
// redirects, a ten-second deadline, and the outbound guard with the entry's private allowance and
// extra roots.
type Guard struct {
	client  *http.Client
	options netguard.Options
}

// NewGuard builds the guard of a catalog entry. base carries what a test injects, the resolver,
// the dialer, extra roots and a request timeout shorter than ten seconds; production passes the
// zero value. Only with PrivateNetwork may the origins of the catalog URL and the issuer resolve
// to a home address, and the entry's CAFile roots are trusted by this guard alone.
func NewGuard(serverURL string, settings config.MCPOAuth, base netguard.Options) (*Guard, error) {
	origins, err := PrivateOrigins(serverURL, settings)
	if err != nil {
		return nil, err
	}
	options := base
	options.PrivateOrigins = origins
	options.ExtraRoots = slices.Clone(base.ExtraRoots)
	if err := addRoots(&options, settings.CAFile); err != nil {
		return nil, err
	}
	return newGuard(options)
}

// PrivateOrigins are the origins an entry's guard lets resolve to a home address: those of the
// catalog URL and the issuer with PrivateNetwork, none without. A grant records them at Connect.
func PrivateOrigins(serverURL string, settings config.MCPOAuth) ([]string, error) {
	if !settings.PrivateNetwork {
		return nil, nil
	}
	var origins []string
	for _, raw := range []string{serverURL, settings.Issuer} {
		parsed, err := parseHTTPS(raw)
		if err != nil {
			return nil, ErrInvalidEntry
		}
		origins = append(origins, parsed.Scheme+"://"+parsed.Host)
	}
	return origins, nil
}

// GrantGuard builds the guard for revoking a grant that may no longer match its entry, a stale,
// orphan or replaced one, on the terms recorded at Connect: its private-network allowance, allowed
// origins and CA file, whatever the entry says now. base is as for NewGuard.
func GrantGuard(grant integration.MCPGrant, base netguard.Options) (*Guard, error) {
	options := base
	options.PrivateOrigins = nil
	options.ExtraRoots = slices.Clone(base.ExtraRoots)
	if grant.PrivateNetwork {
		options.PrivateOrigins = slices.Clone(grant.AllowedOrigins)
	}
	if err := addRoots(&options, grant.CAFile); err != nil {
		return nil, err
	}
	return newGuard(options)
}

// addRoots appends the PEM roots in caFile, when there is one, to the options' extra roots.
func addRoots(options *netguard.Options, caFile string) error {
	if caFile == "" {
		return nil
	}
	roots, err := os.ReadFile(caFile)
	if err != nil {
		return ErrInvalidEntry
	}
	if len(options.ExtraRoots) > 0 {
		options.ExtraRoots = append(options.ExtraRoots, '\n')
	}
	options.ExtraRoots = append(options.ExtraRoots, roots...)
	return nil
}

// newPublicGuard builds a guard that reaches public addresses only. base is as for NewGuard.
func newPublicGuard(base netguard.Options) (*Guard, error) {
	options := base
	options.PrivateOrigins = nil
	return newGuard(options)
}

func newGuard(options netguard.Options) (*Guard, error) {
	options.Service = retryService
	options.CheckURL = requireHTTPS
	options.MaxRedirects = 0
	if options.Timeout <= 0 || options.Timeout > requestTimeout {
		options.Timeout = requestTimeout
	}
	client, err := netguard.NewClient(options)
	if err != nil {
		return nil, ErrInvalidEntry
	}
	return &Guard{client: client, options: options}, nil
}

// CloseIdleConnections closes the guard's idle connections.
func (g *Guard) CloseIdleConnections() { g.client.CloseIdleConnections() }

// Allowed parses an address a server named and accepts it only when it is https and the guard
// would let a request reach it now; nothing is sent to it.
func (g *Guard) Allowed(ctx context.Context, raw string) (*url.URL, error) {
	parsed, err := parseHTTPS(raw)
	if err != nil {
		return nil, ErrAddressRefused
	}
	if err := netguard.Check(ctx, g.options, parsed); err != nil {
		switch {
		case errors.Is(err, context.Canceled), errors.Is(ctx.Err(), context.Canceled):
			return nil, ErrCancelled
		case ctx.Err() != nil, errors.Is(err, context.DeadlineExceeded), errors.Is(err, netguard.ErrUnresolvable):
			return nil, ErrUnavailable
		}
		return nil, ErrAddressRefused
	}
	return parsed, nil
}

func requireHTTPS(target *url.URL) error {
	if target.Scheme != "https" {
		return netguard.ErrUnsupportedURL
	}
	return nil
}

// ServerOptions are the guard options of an entry's MCP requests, which carry its token: https
// only, following no redirects, with the entry's CAFile roots. Only with PrivateNetwork may the
// origin of the catalog URL resolve to a home address. base is as for NewGuard.
func ServerOptions(serverURL string, settings config.MCPOAuth, base netguard.Options) (netguard.Options, error) {
	endpoint, err := parseHTTPS(serverURL)
	if err != nil {
		return netguard.Options{}, ErrInvalidEntry
	}
	options := base
	options.MaxRedirects = 0
	options.CheckURL = requireHTTPS
	options.PrivateOrigins = nil
	options.ExtraRoots = slices.Clone(base.ExtraRoots)
	if settings.PrivateNetwork {
		options.PrivateOrigins = []string{endpoint.Scheme + "://" + endpoint.Host}
	}
	if err := addRoots(&options, settings.CAFile); err != nil {
		return netguard.Options{}, err
	}
	return options, nil
}

// parseHTTPS accepts an absolute https URL with a host and no user info or fragment.
func parseHTTPS(raw string) (*url.URL, error) {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme != "https" || parsed.Hostname() == "" || parsed.User != nil ||
		parsed.Fragment != "" || parsed.Opaque != "" {
		return nil, ErrAddressRefused
	}
	return parsed, nil
}

// readBody reads an answer's body up to MaximumResponseBytes and closes it.
func readBody(response *http.Response) ([]byte, error) {
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, MaximumResponseBytes+1))
	if err != nil {
		return nil, requestError(err)
	}
	if len(body) > MaximumResponseBytes {
		return nil, ErrTooLarge
	}
	return body, nil
}

func discard(response *http.Response) {
	_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, MaximumResponseBytes))
	_ = response.Body.Close()
}
