package oauth

import (
	"context"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/vladar107/home-ai-assistant/internal/config"
)

// AuthMethod is how a client authenticates at the token and revocation endpoints.
type AuthMethod string

const (
	AuthNone              AuthMethod = "none"
	AuthClientSecretBasic AuthMethod = "client_secret_basic"
	AuthClientSecretPost  AuthMethod = "client_secret_post"
)

// ClientAuth is the client every request after the consent screen authenticates as, with one
// method for the token, refresh and revocation requests. Its secret never leaves the requests:
// it is not printed, logged, or put in an error.
type ClientAuth struct {
	id     string
	secret string
	method AuthMethod
}

// PublicClient is a client without a secret, such as a client metadata document's URL or a
// dynamically registered client.
func PublicClient(id string) ClientAuth {
	return ClientAuth{id: id, method: AuthNone}
}

// RegisteredClient is the operator's pre-registered client of an entry. Without a secret file it
// is public. With one it uses client_secret_basic, or client_secret_post when that is the only one
// of the two the authorization server lists in token_endpoint_auth_methods_supported.
func RegisteredClient(settings config.MCPOAuth, advertised []string) (ClientAuth, error) {
	if settings.ClientID == "" {
		return ClientAuth{}, ErrInvalidEntry
	}
	if settings.ClientSecretFile == "" {
		return PublicClient(settings.ClientID), nil
	}
	secret, err := readSecretFile(settings.ClientSecretFile)
	if err != nil {
		return ClientAuth{}, err
	}
	method := AuthClientSecretBasic
	if slices.Contains(advertised, string(AuthClientSecretPost)) && !slices.Contains(advertised, string(AuthClientSecretBasic)) {
		method = AuthClientSecretPost
	}
	return ClientAuth{id: settings.ClientID, secret: secret, method: method}, nil
}

// recordedClient rebuilds the client a grant was issued to from its recorded ID and
// authentication method, for refresh and revocation without discovery. A method that needs a
// secret reads the entry's secret file, and is refused when the entry has none.
func recordedClient(settings config.MCPOAuth, clientID string, method AuthMethod) (ClientAuth, error) {
	if clientID == "" {
		return ClientAuth{}, ErrInvalidEntry
	}
	switch method {
	case AuthNone:
		return PublicClient(clientID), nil
	case AuthClientSecretBasic, AuthClientSecretPost:
		if settings.ClientSecretFile == "" {
			return ClientAuth{}, ErrInvalidEntry
		}
		secret, err := readSecretFile(settings.ClientSecretFile)
		if err != nil {
			return ClientAuth{}, err
		}
		return ClientAuth{id: clientID, secret: secret, method: method}, nil
	default:
		return ClientAuth{}, ErrInvalidEntry
	}
}

func (c ClientAuth) ID() string         { return c.id }
func (c ClientAuth) Method() AuthMethod { return c.method }

func (c ClientAuth) String() string       { return "OAuth client " + c.id + " (" + string(c.method) + ")" }
func (c ClientAuth) GoString() string     { return c.String() }
func (c ClientAuth) LogValue() slog.Value { return slog.StringValue(c.String()) }

// postAuthenticated sends form to endpoint through the guard, authenticated as the client. The
// request is never retried once it may have reached the server, because a code or a refresh token
// may be used only once.
func postAuthenticated(ctx context.Context, guard *Guard, endpoint string, client ClientAuth, form url.Values) (*http.Response, error) {
	switch client.method {
	case AuthClientSecretPost:
		form.Set("client_id", client.id)
		form.Set("client_secret", client.secret)
	case AuthClientSecretBasic:
	default:
		form.Set("client_id", client.id)
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, ErrAddressRefused
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.Header.Set("Accept", "application/json")
	if client.method == AuthClientSecretBasic {
		// RFC 6749 section 2.3.1 form-encodes both parts before Basic encoding them.
		request.SetBasicAuth(url.QueryEscape(client.id), url.QueryEscape(client.secret))
	}
	response, err := guard.client.Do(request)
	if err != nil {
		return nil, requestError(err)
	}
	return response, nil
}

func readSecretFile(file string) (string, error) {
	secret, err := config.ReadMCPOAuthSecretFile(file)
	if err != nil {
		return "", ErrInvalidEntry
	}
	return secret, nil
}
