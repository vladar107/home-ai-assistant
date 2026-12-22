// Tokens never pass through the repository; they live only in the credential files.
package integration

import (
	"context"
	"time"
)

const (
	TokenKindInternal = "internal"
	TokenKindPersonal = "personal"
)

type Connection struct {
	PrincipalID   string
	Integration   string
	TokenKind     string
	WorkspaceID   string
	WorkspaceName string
	BotName       string
	WritesEnabled bool
	ConnectedAt   time.Time
}

type Repository interface {
	// A fresh connection must switch writes off again.
	SaveIntegrationConnection(context.Context, Connection) error
	LoadIntegrationConnection(ctx context.Context, principalID, integration string) (Connection, bool, error)
	DeleteIntegrationConnection(ctx context.Context, principalID, integration string) (bool, error)
	SetIntegrationWrites(ctx context.Context, principalID, integration string, enabled bool) (bool, error)
}
