package oauth

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
)

// The token_type_hint values of RFC 7009.
const (
	HintRefreshToken = "refresh_token"
	HintAccessToken  = "access_token"
)

// Revoke asks the revocation endpoint to revoke a token (RFC 7009), authenticated as the client,
// through the guard given: for a stale grant, one built with the grant's recorded allowance. Only
// a 200 is success; a failure comes back as a class for the log.
func Revoke(ctx context.Context, guard *Guard, endpoint string, client ClientAuth, token, hint string) error {
	form := url.Values{"token": {token}}
	if hint != "" {
		form.Set("token_type_hint", hint)
	}
	response, err := postAuthenticated(ctx, guard, endpoint, client, form)
	if err != nil {
		return err
	}
	switch {
	case response.StatusCode == http.StatusOK:
		discard(response)
		return nil
	case unavailableStatus(response.StatusCode):
		discard(response)
		return ErrUnavailable
	}
	body, err := readBody(response)
	if errors.Is(err, ErrTooLarge) {
		return ErrRevocation
	}
	if err != nil {
		return err
	}
	var answer struct {
		Error string `json:"error"`
	}
	_ = json.Unmarshal(body, &answer)
	if answer.Error == "invalid_client" || (answer.Error == "" && response.StatusCode == http.StatusUnauthorized) {
		return ErrInvalidClient
	}
	return ErrRevocation
}

// RevokeTokens revokes the refresh token and then the access token, each one that is set, and
// tries both whatever the first gives. It returns the first failure.
func RevokeTokens(ctx context.Context, guard *Guard, endpoint string, client ClientAuth, tokens Tokens) error {
	var first error
	for _, revocation := range []struct{ token, hint string }{
		{tokens.RefreshToken, HintRefreshToken},
		{tokens.AccessToken, HintAccessToken},
	} {
		if revocation.token == "" {
			continue
		}
		if err := Revoke(ctx, guard, endpoint, client, revocation.token, revocation.hint); err != nil && first == nil {
			first = err
		}
	}
	return first
}
