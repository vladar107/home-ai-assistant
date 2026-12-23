package turn

import (
	"context"
	"log/slog"
	"time"

	"github.com/vladar107/home-ai-assistant/internal/locale"
	agentruntime "github.com/vladar107/home-ai-assistant/internal/runtime"
	"github.com/vladar107/home-ai-assistant/internal/tools"
)

// Startup creates each kind's series at zero from TurnErrorKinds, so a new kind belongs there too.
const (
	ErrorKindTimeout       = "timeout"
	ErrorKindRuntime       = "runtime"
	ErrorKindToolProvider  = "tool_provider"
	ErrorKindAttachments   = "attachments"
	ErrorKindNotConnected  = "not_connected"
	ErrorKindProviderQuota = string(agentruntime.FailureQuota)
	ErrorKindProviderAuth  = string(agentruntime.FailureAuth)
)

func TurnErrorKinds() []string {
	return []string{
		ErrorKindTimeout,
		ErrorKindRuntime,
		ErrorKindToolProvider,
		ErrorKindAttachments,
		ErrorKindNotConnected,
		ErrorKindProviderQuota,
		ErrorKindProviderAuth,
	}
}

var (
	TimeoutReply      = locale.T("That response took too long. Please try again with a smaller request.", "Ответ занял слишком много времени. Попробуй ещё раз с более коротким запросом.")
	StalledReply      = locale.T("The model did not respond. Please try again later.", "Модель не ответила. Попробуй ещё раз позже.")
	UnavailableReply  = locale.T("I could not complete that response. /status and /privacy are still available.", "Не удалось завершить ответ. Команды /status и /privacy по-прежнему доступны.")
	QuotaReply        = locale.T("Your model subscription has reached its usage limit. Please try again later.", "Твоя подписка на модель достигла лимита использования. Попробуй позже.")
	ReconnectReply    = locale.T("Your model subscription is not connected or has expired. Reconnect it and try again.", "Твоя подписка на модель не подключена или истекла. Подключи её заново и попробуй ещё раз.")
	NotConnectedReply = locale.T("Your model subscription is not connected. Use /settings to connect it.", "Твоя подписка на модель не подключена. Подключи её через /settings.")
)

// Thread zero is the chat's main view, the only lane while the bot has tabs off.
type Lane struct {
	PrincipalID string
	ThreadID    int64
}

type ConnectionGate interface {
	Ready(context.Context, string) (bool, error)
}

type ToolProvider interface {
	ToolsFor(context.Context, string) (agentruntime.ToolSet, error)
	// For a turn nobody is watching.
	ReadOnlyToolsFor(context.Context, string) (agentruntime.ToolSet, error)
}

type Telemetry interface {
	ContextLogger(context.Context, *slog.Logger) *slog.Logger
}

type Section interface {
	PromptSection(ctx context.Context, principalID string) string
}

type WebSearch interface {
	WebSearchEnabled(ctx context.Context, principalID string) (bool, error)
}

type Locations interface {
	TurnLine(ctx context.Context, principalID string) (string, error)
}

type Trips interface {
	TurnLine(ctx context.Context, principalID string) (string, error)
}

type Collections interface {
	TurnLine(ctx context.Context, principalID string) (string, error)
}

type Memory interface {
	Render(ctx context.Context, principalID string) (string, error)
	TakeNotes(principalID, turn string) []string
}

// A run with nobody to confirm a search, such as a scheduled job, is not interactive.
type SearchChecks interface {
	Check(ctx context.Context, principalID, query string, interactive bool) agentruntime.SearchDecision
}

type Config struct {
	// Bounds unattended runs only; a chat turn's own deadline is the coordinator's.
	TurnTimeout time.Duration
	// Zero uses TurnTimeout.
	ScheduledTurnTimeout time.Duration
	// Nil leaves the current time out of every turn.
	Location     *time.Location
	Now          func() time.Time
	DisplayNames map[string]string
	// Only tests that compare the message the user sent set it.
	NoConversationLanguage bool
	Memory                 Memory
	Sections               []Section
	// Agent watch checks and confined runs get none.
	ScheduledSections []Section
	WebSearch         WebSearch
	// Nil refuses every search.
	SearchChecks SearchChecks
	Exposure     tools.TurnExposureRecorder
	Locations    Locations
	Trips        Trips
	Collections  Collections
	Traces       TraceStore
}
