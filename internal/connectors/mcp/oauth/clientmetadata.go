package oauth

import (
	"context"
	"errors"
	"slices"

	"github.com/vladar107/home-ai-assistant/internal/netguard"
)

// CheckClientMetadata is the self-check of the application's published client metadata document:
// fetched from clientID through a guard that reaches public addresses only, its client_id must
// equal clientID exactly and its redirect_uris must contain redirectURL. base is as for NewGuard,
// and any private origins in it are dropped.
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
