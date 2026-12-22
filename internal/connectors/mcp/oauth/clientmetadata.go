package oauth

import (
	"context"
	"errors"
	"slices"

	"github.com/vladar107/home-ai-assistant/internal/netguard"
)

// The guard reaches public addresses only, so any private origins in base are dropped.
func CheckClientMetadata(ctx context.Context, base netguard.Options, clientID, redirectURL string) error {
	guard, err := newPublicGuard(base)
	if err != nil {
		return err
	}
	defer guard.CloseIdleConnections()
	if _, err := guard.Allowed(ctx, clientID); err != nil {
		return err
	}
	var document struct {
		ClientID     string   `json:"client_id"`
		RedirectURIs []string `json:"redirect_uris"`
	}
	found, err := fetchJSON(ctx, guard, clientID, &document)
	if errors.Is(err, ErrMalformed) || (err == nil && !found) {
		return ErrCIMDMismatch
	}
	if err != nil {
		return err
	}
	if document.ClientID != clientID || !slices.Contains(document.RedirectURIs, redirectURL) {
		return ErrCIMDMismatch
	}
	return nil
}
