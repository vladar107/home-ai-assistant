package web

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"

	"github.com/vladar107/home-ai-assistant/internal/netguard"
)

const (
	userAgent       = "HomeAgent/1.0 (+private household assistant)"
	requestTimeout  = 15 * time.Second
	maximumRedirect = 5
)

var (
	errPrivateAddress   = netguard.ErrPrivateAddress
	errUnsupportedURL   = netguard.ErrUnsupportedURL
	errTooManyRedirects = netguard.ErrTooManyRedirects
	errUnresolvable     = netguard.ErrUnresolvable
	errTooLarge         = errors.New("the response exceeds the download limit")
	errURLTooLong       = errors.New("the address is too long")
)

type Resolver = netguard.Resolver

// Receives only addresses the guard has already approved.
type DialFunc = netguard.DialFunc

// The only way this package may reach the network: every connection, including every redirect hop,
// goes only to a public address.
type guard struct {
	client *http.Client
}

func newGuard(resolver Resolver, dial DialFunc) (*guard, error) {
	client, err := netguard.NewClient(netguard.Options{
		Service:      "web",
		Resolver:     resolver,
		Dial:         dial,
		Ports:        []string{"80", "443"},
		CheckURL:     checkURL,
		MaxRedirects: maximumRedirect,
		Timeout:      requestTimeout,
	})
	if err != nil {
		return nil, err
	}
	return &guard{client: client}, nil
}

// Refuses what the dialer cannot see. An overlong address would otherwise become the base of every
// link on the page.
func checkURL(target *url.URL) error {
	if target == nil || (target.Scheme != "http" && target.Scheme != "https") || target.User != nil || target.Hostname() == "" {
		return errUnsupportedURL
	}
	if len(target.String()) > maximumURLBytes {
		return errURLTooLong
	}
	switch target.Port() {
	case "", "80", "443":
		return nil
	}
	return errUnsupportedURL
}

type response struct {
	finalURL    *url.URL
	status      int
	contentType string
	body        io.ReadCloser
}

// The caller closes the body.
func (g *guard) get(ctx context.Context, target *url.URL, accept string) (response, error) {
	if err := checkURL(target); err != nil {
		return response{}, err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, target.String(), nil)
	if err != nil {
		return response{}, errUnsupportedURL
	}
	request.Header.Set("User-Agent", userAgent)
	request.Header.Set("Accept", accept)
	resp, err := g.client.Do(request)
	if err != nil {
		return response{}, err
	}
	return response{finalURL: resp.Request.URL, status: resp.StatusCode, contentType: resp.Header.Get("Content-Type"), body: resp.Body}, nil
}

func readLimited(body io.Reader, limit int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, errTooLarge
	}
	return data, nil
}

// The raw error can carry resolver and socket details, so the model never sees it.
func failureText(err error) string {
	switch {
	case errors.Is(err, errPrivateAddress):
		return "That address is on a private network, so it cannot be fetched."
	case errors.Is(err, errUnsupportedURL):
		return "Only http and https addresses on the standard ports, without a user name or password, can be fetched."
	case errors.Is(err, errTooManyRedirects):
		return fmt.Sprintf("That address redirected more than %d times, so it was not followed.", maximumRedirect)
	case errors.Is(err, errURLTooLong):
		return fmt.Sprintf("That address, or one it redirected to, is longer than %d characters, so it was not followed.", maximumURLBytes)
	case errors.Is(err, errUnresolvable):
		return "That address's host name could not be found."
	case errors.Is(err, context.DeadlineExceeded), isTimeout(err):
		return "The site did not respond in time."
	default:
		return "The site could not be reached."
	}
}

func isTimeout(err error) bool {
	var timeout interface{ Timeout() bool }
	return errors.As(err, &timeout) && timeout.Timeout()
}
