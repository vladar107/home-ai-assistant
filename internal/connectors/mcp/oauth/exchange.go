package oauth

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Tokens are what a token response granted. They are never printed or logged.
type Tokens struct {
	AccessToken string
	// RefreshToken is empty when none was issued.
	RefreshToken string
	// ExpiresIn is the access token's lifetime from the response, zero when it named none.
	ExpiresIn time.Duration
	// Scopes are the granted scopes: the response's scope, or the requested ones when it has
	// none.
	Scopes []string
}

func (t Tokens) String() string       { return "OAuth tokens" }
func (t Tokens) GoString() string     { return t.String() }
func (t Tokens) LogValue() slog.Value { return slog.StringValue(t.String()) }

// Exchange trades the code from a verified paste for tokens at the token endpoint, with the PKCE
// verifier and the resource. A grant beyond the pending authorization's maximum is revoked and
// refused.
func Exchange(ctx context.Context, guard *Guard, pending *Pending, code string) (Tokens, error) {
	form := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"redirect_uri":  {pending.RedirectURL},
		"code_verifier": {pending.verifier},
		"resource":      {pending.Discovery.Resource},
	}
	response, err := postAuthenticated(ctx, guard, pending.Discovery.TokenEndpoint, pending.Client, form)
	if err != nil {
		return Tokens{}, err
	}
	tokens, err := readTokenResponse(response, pending.Scopes)
	if err != nil {
		return Tokens{}, err
	}
	if err := enforceMaximum(ctx, guard, pending.Client, pending.Discovery.RevocationEndpoint, tokens, pending.Maximum); err != nil {
		return Tokens{}, err
	}
	return tokens, nil
}

// readTokenResponse reads a token endpoint's answer to a code exchange or a refresh. A response
// without scope granted requested. OAuth errors are reduced to their class, never to the server's
// text.
func readTokenResponse(response *http.Response, requested []string) (Tokens, error) {
	if unavailableStatus(response.StatusCode) {
		discard(response)
		return Tokens{}, ErrUnavailable
	}
	body, err := readBody(response)
	if errors.Is(err, ErrTooLarge) {
		return Tokens{}, ErrTokenMalformed
	}
	if err != nil {
		return Tokens{}, err
	}
	if response.StatusCode != http.StatusOK {
		return Tokens{}, tokenError(response.StatusCode, body)
	}
	var answer struct {
		AccessToken  string          `json:"access_token"`
		TokenType    string          `json:"token_type"`
		ExpiresIn    json.RawMessage `json:"expires_in"`
		RefreshToken string          `json:"refresh_token"`
		Scope        *string         `json:"scope"`
	}
	if err := json.Unmarshal(body, &answer); err != nil || answer.AccessToken == "" || !strings.EqualFold(answer.TokenType, "Bearer") {
		return Tokens{}, ErrTokenMalformed
	}
	lifetime, err := parseExpiresIn(answer.ExpiresIn)
	if err != nil {
		return Tokens{}, err
	}
	tokens := Tokens{AccessToken: answer.AccessToken, RefreshToken: answer.RefreshToken, ExpiresIn: lifetime, Scopes: slices.Clone(requested)}
	if answer.Scope != nil {
		tokens.Scopes = UnionScopes(nil, strings.Fields(*answer.Scope))
	}
	return tokens, nil
}

// maximumLifetime caps an access token's lifetime, so a huge expires_in cannot overflow.
const maximumLifetime = 365 * 24 * time.Hour

// parseExpiresIn reads expires_in as a JSON number or a numeric string with an integer value. An
// absent, null, zero or negative one is no lifetime; a longer one than maximumLifetime is capped.
func parseExpiresIn(raw json.RawMessage) (time.Duration, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return 0, nil
	}
	var number json.Number
	if err := json.Unmarshal(raw, &number); err != nil {
		var text string
		if json.Unmarshal(raw, &text) != nil {
			return 0, ErrTokenMalformed
		}
		number = json.Number(strings.TrimSpace(text))
	}
	seconds, err := strconv.ParseFloat(string(number), 64)
	if err != nil || math.IsNaN(seconds) || math.IsInf(seconds, 0) || seconds != math.Trunc(seconds) {
		return 0, ErrTokenMalformed
	}
	switch {
	case seconds <= 0:
		return 0, nil
	case seconds >= maximumLifetime.Seconds():
		return maximumLifetime, nil
	default:
		return time.Duration(seconds) * time.Second, nil
	}
}

// tokenError classifies an OAuth error response (RFC 6749 section 5.2) by its error code alone.
func tokenError(status int, body []byte) error {
	var answer struct {
		Error string `json:"error"`
	}
	_ = json.Unmarshal(body, &answer)
	switch {
	case answer.Error == "invalid_grant":
		return ErrInvalidGrant
	case answer.Error == "invalid_client", answer.Error == "" && status == http.StatusUnauthorized:
		return ErrInvalidClient
	case status >= 400 && status < 500:
		return ErrTokenRefused
	default:
		return ErrTokenMalformed
	}
}

// enforceMaximum refuses tokens granted beyond maximum and OfflineAccess, after revoking them at
// revocationEndpoint, when there is one, as best effort: the refresh token and then the access
// token, each that was issued. The first failed revocation is the ScopeError's Revocation.
func enforceMaximum(ctx context.Context, guard *Guard, client ClientAuth, revocationEndpoint string, tokens Tokens, maximum []string) error {
	excess := beyondMaximum(tokens.Scopes, maximum)
	if len(excess) == 0 {
		return nil
	}
	refused := &ScopeError{Excess: excess}
	if revocationEndpoint != "" {
		refused.Revocation = RevokeTokens(ctx, guard, revocationEndpoint, client, tokens)
	}
	return refused
}
