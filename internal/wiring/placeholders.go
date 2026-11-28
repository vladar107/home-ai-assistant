package wiring

import (
	"context"
	"log/slog"

	"github.com/vladar107/home-ai-assistant/internal/placeholder"
	agentruntime "github.com/vladar107/home-ai-assistant/internal/runtime"
	"github.com/vladar107/home-ai-assistant/internal/store/sqlite"
)

// PlaceholderRuntime wraps the model runtime in the placeholder layer over the store's vault.
// With hide false it still resolves tokens but hides nothing, as HOME_AGENT_PLACEHOLDERS=false
// asks.
func PlaceholderRuntime(store *sqlite.Store, inner agentruntime.AgentRuntime, hide bool, logger *slog.Logger) *placeholder.Runtime {
	return placeholder.NewRuntime(inner, placeholderVault{store: store}, hide, logger)
}

// placeholderText resolves the tokens in Pi session text for the conversation history.
type placeholderText struct {
	vault placeholderVault
}

func (t placeholderText) ResolveText(ctx context.Context, principalID, text string) (string, error) {
	return placeholder.New(t.vault, principalID).ResolveText(ctx, text)
}

// placeholderVault hands the store's placeholder vault to the placeholder layer.
type placeholderVault struct {
	store *sqlite.Store
}

func (v placeholderVault) Token(ctx context.Context, principalID string, kind placeholder.Kind, value string) (string, error) {
	return v.store.PlaceholderToken(ctx, principalID, string(kind), value)
}

func (v placeholderVault) Value(ctx context.Context, principalID string, kind placeholder.Kind, suffix string) (string, bool, error) {
	return v.store.PlaceholderValue(ctx, principalID, string(kind), suffix)
}
