package oauth

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"io"
	"log/slog"
	"net/url"
	"slices"
	"strings"

	"github.com/vladar107/home-ai-assistant/internal/config"
)

const randomBytes = 32

// AuthorizationRequest is what Begin needs to send the user to the consent screen.
type AuthorizationRequest struct {
	Discovery   Discovery
	Client      ClientAuth
	RedirectURL string
	// Scopes are the scopes to ask for, from RequestScopes or StepUpScopes; Maximum is the entry's
	// cap, which the token response is held to.
	Scopes  []string
	Maximum []string
	// Random is the source of the PKCE verifier and state; nil means crypto/rand.
	Random io.Reader
}

// Pending is an authorization the user has not finished: what the paste is checked against and
// the code exchanged with. It holds no token. Its verifier and state are never printed or logged.
type Pending struct {
	// URL is the consent link to send the user.
	URL         string
	Discovery   Discovery
	Client      ClientAuth
	RedirectURL string
	Scopes      []string
	Maximum     []string

	verifier string
	state    string
}

func (p Pending) String() string       { return "pending OAuth authorization" }
func (p Pending) GoString() string     { return p.String() }
func (p Pending) LogValue() slog.Value { return slog.StringValue(p.String()) }

// Begin builds a pending authorization: a fresh PKCE verifier and state, and the consent link to
// the authorization endpoint with the S256 challenge, the state, the resource and the scopes.
func Begin(request AuthorizationRequest) (*Pending, error) {
	endpoint, err := parseHTTPS(request.Discovery.AuthorizationEndpoint)
	if err != nil {
		return nil, ErrAddressRefused
	}
	random := request.Random
	if random == nil {
		random = rand.Reader
	}
	verifier, err := randomValue(random)
	if err != nil {
		return nil, err
	}
	state, err := randomValue(random)
	if err != nil {
		return nil, err
	}
	query := endpoint.Query()
	query.Set("response_type", "code")
	query.Set("client_id", request.Client.id)
	query.Set("redirect_uri", request.RedirectURL)
	query.Set("code_challenge", challengeOf(verifier))
	query.Set("code_challenge_method", methodS256)
	query.Set("state", state)
	query.Set("resource", request.Discovery.Resource)
	query.Del("scope")
	if len(request.Scopes) > 0 {
		query.Set("scope", strings.Join(request.Scopes, " "))
	}
	endpoint.RawQuery = query.Encode()
	return &Pending{
		URL:         endpoint.String(),
		Discovery:   request.Discovery,
		Client:      request.Client,
		RedirectURL: request.RedirectURL,
		Scopes:      slices.Clone(request.Scopes),
		Maximum:     slices.Clone(request.Maximum),
		verifier:    verifier,
		state:       state,
	}, nil
}

func randomValue(random io.Reader) (string, error) {
	value := make([]byte, randomBytes)
	if _, err := io.ReadFull(random, value); err != nil {
		return "", ErrUnavailable
	}
	return base64.RawURLEncoding.EncodeToString(value), nil
}

func challengeOf(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// Paste is an authorization response the user pasted: the redirect address with its parameters.
// It is never printed or logged.
type Paste struct {
	code      string
	state     string
	iss       string
	hasIss    bool
	errorCode string
}

func (p Paste) String() string       { return "pasted OAuth authorization response" }
func (p Paste) GoString() string     { return p.String() }
func (p Paste) LogValue() slog.Value { return slog.StringValue(p.String()) }

// HasState reports whether the address carries a state, which a truncated copy may have lost.
func (p Paste) HasState() bool { return p.state != "" }

// ParsePaste reads text as the address the browser ended on. Trimmed text that does not parse as
// an address is ErrMalformedPaste, as is the redirect with a malformed query or with code, state,
// iss or error more than once. Anything else that is not the redirect, compared by scheme, host,
// port and path, is ErrNotRedirect.
func ParsePaste(text, redirectURL string) (Paste, error) {
	parsed, err := url.Parse(strings.TrimSpace(text))
	if err != nil {
		return Paste{}, ErrMalformedPaste
	}
	redirect, err := url.Parse(redirectURL)
	if err != nil || !SameRedirect(parsed, redirect) {
		return Paste{}, ErrNotRedirect
	}
	query, err := url.ParseQuery(parsed.RawQuery)
	if err != nil {
		return Paste{}, ErrMalformedPaste
	}
	for _, name := range []string{"code", "state", "iss", "error"} {
		if len(query[name]) > 1 {
			return Paste{}, ErrMalformedPaste
		}
	}
	return Paste{
		code:      query.Get("code"),
		state:     query.Get("state"),
		iss:       query.Get("iss"),
		hasIss:    query.Has("iss"),
		errorCode: query.Get("error"),
	}, nil
}

// SameRedirect reports whether two addresses have the same scheme, host, port and path, the
// host compared without case and a missing port taken as the scheme's default.
func SameRedirect(a, b *url.URL) bool {
	return a.Scheme == b.Scheme && strings.EqualFold(a.Hostname(), b.Hostname()) &&
		config.EffectivePort(a) == config.EffectivePort(b) && a.Path == b.Path
}

// Verify checks a paste against the pending authorization and returns its code. The state is
// compared first, in constant time; ErrStateUnmatched leaves the pending authorization usable,
// and every other result, success included, uses it up (see ConsumesPending). The iss is then
// checked by RFC 9207 before the code goes anywhere. A declined consent is ErrDenied and any other
// error response ErrAuthorizationFailed; neither carries what the server said.
func (p *Pending) Verify(paste Paste) (string, error) {
	if paste.state == "" || subtle.ConstantTimeCompare([]byte(paste.state), []byte(p.state)) != 1 {
		return "", ErrStateUnmatched
	}
	if (p.Discovery.IssParameterSupported || paste.hasIss) && paste.iss != p.Discovery.Issuer {
		return "", ErrIssMismatch
	}
	switch {
	case paste.errorCode == "access_denied":
		return "", ErrDenied
	case paste.errorCode != "", paste.code == "":
		return "", ErrAuthorizationFailed
	}
	return paste.code, nil
}

// ConsumesPending reports whether a result of Verify uses up the pending authorization: every
// result does except a state that does not match it.
func ConsumesPending(err error) bool {
	return !errors.Is(err, ErrStateUnmatched)
}
