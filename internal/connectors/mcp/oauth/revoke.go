package oauth

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
)

// The values are RFC 7009's.
const (
	HintRefreshToken = "refresh_token"
	HintAccessToken  = "access_token"
)

// Only a 200 is success. A stale grant needs a guard built with its recorded allowance.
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

// Both are tried whatever the first gives.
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
