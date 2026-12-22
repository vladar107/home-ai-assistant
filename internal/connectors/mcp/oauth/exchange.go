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

// Never printed or logged.
type Tokens struct {
	AccessToken string
	// Empty when none was issued.
	RefreshToken string
	// Zero when the response named none.
	ExpiresIn time.Duration
	// The requested scopes when the response has none.
	Scopes []string
}

func (t Tokens) String() string       { return "OAuth tokens" }
func (t Tokens) GoString() string     { return t.String() }
func (t Tokens) LogValue() slog.Value { return slog.StringValue(t.String()) }

// A grant beyond the pending authorization's maximum is revoked and refused.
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

// A response without scope granted requested. OAuth errors are reduced to their class, never to the
// server's text.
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

// A huge expires_in must not overflow.
const maximumLifetime = 365 * 24 * time.Hour

// expires_in may be a JSON number or a numeric string; an absent, null, zero or negative one is no
// lifetime.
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

// Classified by the error code of RFC 6749 section 5.2 alone.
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

// Revocation is best effort: its first failure goes into the ScopeError, and the tokens are refused
// either way.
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
