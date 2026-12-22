package connection

import (
	"context"
	"time"

	"github.com/vladar107/home-ai-assistant/internal/locale"
)

var (
	ConnectFailedText        = locale.T("The connection could not be completed. Use /settings to try again.", "Не удалось завершить подключение. Попробуй ещё раз через /settings.")
	ConnectedReply           = locale.T("Your model subscription is connected.", "Твоя подписка на модель подключена.")
	ConnectDeniedReply       = locale.T("The connection was denied. Use /settings to try again.", "В подключении отказано. Попробуй ещё раз через /settings.")
	ConnectExpiredReply      = locale.T("The connection code expired. Use /settings to get a new one.", "Срок действия кода подключения истёк. Получи новый через /settings.")
	AccountAlreadyBoundReply = locale.T("That ChatGPT account is already connected to another user of this bot.", "Этот аккаунт ChatGPT уже подключён у другого пользователя этого бота.")
)

type Ceremony struct {
	UserCode        string
	VerificationURL string
	ExpiresAt       time.Time
}

type Status struct {
	Connected bool
	Provider  string
	AccountID string
	ExpiresAt time.Time
}

type Connection struct {
	PrincipalID string
	Provider    string
	AccountID   string
	ConnectedAt time.Time
}

// Credentials never pass through it.
type Repository interface {
	// Reports false when the account is already bound to another principal.
	BindModelConnection(ctx context.Context, principalID, provider, accountID string) (bool, error)
	LoadModelConnection(ctx context.Context, principalID string) (Connection, bool, error)
	DeleteModelConnection(ctx context.Context, principalID string) (bool, error)
}

type Deliverer interface {
	SendMessage(context.Context, int64, string) error
}
