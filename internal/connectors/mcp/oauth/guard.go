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
	MaximumResponseBytes = 64 << 10

	requestTimeout = 10 * time.Second
	retryService   = "mcp_oauth"
)

// The only way this package reaches the network for one catalog entry.
type Guard struct {
	client  *http.Client
	options netguard.Options
}

// Only with PrivateNetwork may the origins of the catalog URL and the issuer resolve to a home
// address. base carries what a test injects; production passes the zero value.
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

// These origins may resolve to a home address; a grant records them at Connect.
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

// A grant that may no longer match its entry is revoked on the terms recorded at Connect, whatever
// the entry says now.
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

func (g *Guard) CloseIdleConnections() { g.client.CloseIdleConnections() }

// Nothing is sent to the address.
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

// These requests carry the entry's token. Only with PrivateNetwork may the origin of the catalog
// URL resolve to a home address.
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

func parseHTTPS(raw string) (*url.URL, error) {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme != "https" || parsed.Hostname() == "" || parsed.User != nil ||
		parsed.Fragment != "" || parsed.Opaque != "" {
		return nil, ErrAddressRefused
	}
	return parsed, nil
}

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
