package wiring

import (
	"context"
	"log/slog"

	"github.com/vladar107/home-ai-assistant/internal/placeholder"
	agentruntime "github.com/vladar107/home-ai-assistant/internal/runtime"
	"github.com/vladar107/home-ai-assistant/internal/store/sqlite"
)

// With hide false it still resolves tokens and hides the user's own email and phone.
func PlaceholderRuntime(store *sqlite.Store, inner agentruntime.AgentRuntime, hide bool, logger *slog.Logger) *placeholder.Runtime {
	return placeholder.NewRuntime(inner, placeholderVault{store: store}, store, hide, logger)
}

type placeholderText struct {
	vault placeholderVault
}

func (t placeholderText) ResolveText(ctx context.Context, principalID, text string) (string, error) {
	mapper := placeholder.New(t.vault, principalID)
	if placeholder.HoldsFixedToken(text) {
		details, err := t.vault.store.PersonalDetails(ctx, principalID)
		if err != nil {
			return "", err
		}
		mapper = mapper.WithDetails(details)
	}
	return mapper.ResolveText(ctx, text)
}

type placeholderVault struct {
	store *sqlite.Store
}

func (v placeholderVault) Token(ctx context.Context, principalID string, kind placeholder.Kind, value string) (string, error) {
	return v.store.PlaceholderToken(ctx, principalID, string(kind), value)
}

func (v placeholderVault) Value(ctx context.Context, principalID string, kind placeholder.Kind, suffix string) (string, bool, error) {
	return v.store.PlaceholderValue(ctx, principalID, string(kind), suffix)
}
