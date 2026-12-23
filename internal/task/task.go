package task

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/vladar107/home-ai-assistant/internal/locale"
	"github.com/vladar107/home-ai-assistant/internal/modelcatalog"
	"github.com/vladar107/home-ai-assistant/internal/turn"
)

const (
	StatusQueued    = "queued"
	StatusRunning   = "running"
	StatusDone      = "done"
	StatusFailed    = "failed"
	StatusCancelled = "cancelled"
)

var ErrTooManyTasks = errors.New("too many open background tasks")

type Task struct {
	ID               string
	PrincipalID      string
	ChatID           int64
	ThreadID         int64
	RequestMessageID int64
	Title            string
	Brief            string
	SessionID        string
	Status           string
	Partial          bool
	ErrorKind        string
	Result           string
	StatusMessageID  int64
	Attempts         int
	Progress         Progress
	Deadline         time.Time
	CreatedAt        time.Time
	StartedAt        time.Time
	FinishedAt       time.Time
	DeliveredAt      time.Time
	DeliveredChunks  int
	// Empty on a task from before they were stored, until its first run settles them.
	Model         string
	Effort        string
	ModelFallback string
}

func (t Task) Open() bool { return t.Status == StatusQueued || t.Status == StatusRunning }

type Progress struct {
	// Web searches are included, but they run inside the runtime, so the broker's budget does not
	// cover them.
	ToolCalls    int
	WebSearches  int
	ModelCalls   int
	PromptTokens int64
	OutputTokens int64
}

type Outcome struct {
	Status    string
	Partial   bool
	Result    string
	ErrorKind string
	Progress  Progress
}

type Repository interface {
	// The count is of the principal's tasks that were already open.
	CreateTask(ctx context.Context, task Task, maximumOpen int) (int, error)
	// Returns the chat ID, then the Telegram message ID.
	TaskOrigin(ctx context.Context, principalID, requestID string) (int64, int64, bool, error)
	SetTaskStatusMessage(ctx context.Context, taskID string, messageID int64) error
	// The order is a finished task still to deliver, then a running one to resume, then the oldest
	// queued one.
	NextTask(ctx context.Context, principalID string) (Task, bool, error)
	StartTask(ctx context.Context, taskID string, deadline, now time.Time) (Task, bool, error)
	SaveTaskProgress(ctx context.Context, taskID string, progress Progress, now time.Time) error
	// A task cancelled meanwhile is left as it is.
	FinishTask(ctx context.Context, taskID string, outcome Outcome, now time.Time) (bool, error)
	CancelTask(ctx context.Context, principalID, taskID string, now time.Time) (Task, bool, error)
	MarkTaskDelivered(ctx context.Context, taskID string, now time.Time) error
	SaveTaskDeliveryProgress(ctx context.Context, taskID string, chunks int, now time.Time) error
	RecoverTasks(ctx context.Context, maximumAttempts int, failure string, now time.Time) ([]string, error)
	ListTasks(ctx context.Context, principalID string, since time.Time) ([]Task, error)
	LoadTask(ctx context.Context, principalID, taskID string) (Task, bool, error)
	TakeTaskNotices(ctx context.Context, principalID string, since time.Time) ([]Task, error)
	PruneTasks(ctx context.Context, before time.Time) error
	SetTaskModel(ctx context.Context, taskID, model, effort, fallback string) error
}

const (
	FallbackCatalog = modelcatalog.FallbackCatalog
	FallbackUsage   = modelcatalog.FallbackUsage
)

type Chats interface {
	ResolveActiveChat(ctx context.Context, principalID string) (int64, bool, error)
}

type Messenger interface {
	SendStatus(ctx context.Context, chatID, replyTo int64, text, taskID string) (int64, error)
	EditStatus(ctx context.Context, chatID, messageID int64, text, taskID string, open bool) error
}

type Telemetry interface {
	StartTask(ctx context.Context, principal string) (context.Context, func(outcome string, modelCalls, toolCalls int, promptTokens, outputTokens int64))
}

var (
	queuedStatus       = locale.T("Queued: %s\nIt starts when your current background task is done.", "В очереди: %s\nЗапустится, когда закончится твоя текущая фоновая задача.")
	runningStatus      = locale.T("Working on: %s\n%s so far, %s.", "Работаю над: %s\nПрошло %s, %s.")
	doneStatus         = locale.T("%s: %s\nTook %s, %s. The report is below.", "%s: %s\nЗаняло %s, %s. Отчёт ниже.")
	doneLabel          = locale.T("Done", "Готово")
	partialLabel       = locale.T("Stopped at its limit", "Достигнут лимит")
	failedStatus       = locale.T("Failed: %s", "Не удалось: %s")
	cancelledStatus    = locale.T("Cancelled: %s", "Отменено: %s")
	startingStatus     = locale.T("Starting: %s", "Запускаю: %s")
	queuedSummary      = locale.T("queued", "в очереди")
	runningSummary     = locale.T("running for %s, %s", "выполняется уже %s, %s")
	partialSummary     = locale.T("partial report, finished %s ago", "частичный отчёт, завершено %s назад")
	doneSummary        = locale.T("done, finished %s ago", "готово, завершено %s назад")
	failedSummary      = locale.T("failed %s ago", "ошибка %s назад")
	cancelledSummary   = locale.T("cancelled %s ago", "отменено %s назад")
	underAMinute       = locale.T("under a minute", "меньше минуты")
	minutesDuration    = locale.T("%d min", "%d мин")
	hoursDuration      = locale.T("%d h", "%d ч")
	hoursMinutesLength = locale.T("%d h %d min", "%d ч %d мин")
	lookupCount        = locale.N("%d lookup", "%d lookups", "%d запрос", "%d запроса", "%d запросов")
	reportHeading      = locale.T("**Background task: %s**", "**Фоновая задача: %s**")
	partialNote        = locale.T("Partial report: the task reached its limit before it finished.", "Частичный отчёт: задача достигла лимита, не закончив работу.")
)

func StatusText(ctx context.Context, task Task, now time.Time) string {
	switch task.Status {
	case StatusQueued:
		return queuedStatus.Format(ctx, task.Title)
	case StatusRunning:
		return runningStatus.Format(ctx, task.Title, ElapsedFor(ctx, task.StartedAt, now), lookups(ctx, task.Progress.ToolCalls))
	case StatusDone:
		label := doneLabel.Format(ctx)
		if task.Partial {
			label = partialLabel.Format(ctx)
		}
		return doneStatus.Format(ctx, label, task.Title, ElapsedFor(ctx, task.StartedAt, task.FinishedAt), lookups(ctx, task.Progress.ToolCalls))
	case StatusFailed:
		return failedStatus.Format(ctx, task.Title)
	default:
		return cancelledStatus.Format(ctx, task.Title)
	}
}

func StartingText(ctx context.Context, title string) string { return startingStatus.Format(ctx, title) }

func Summary(task Task, now time.Time) string { return SummaryFor(context.Background(), task, now) }

func SummaryFor(ctx context.Context, task Task, now time.Time) string {
	switch task.Status {
	case StatusQueued:
		return queuedSummary.Format(ctx)
	case StatusRunning:
		return runningSummary.Format(ctx, ElapsedFor(ctx, task.StartedAt, now), lookups(ctx, task.Progress.ToolCalls))
	case StatusDone:
		if task.Partial {
			return partialSummary.Format(ctx, ElapsedFor(ctx, task.FinishedAt, now))
		}
		return doneSummary.Format(ctx, ElapsedFor(ctx, task.FinishedAt, now))
	case StatusFailed:
		return failedSummary.Format(ctx, ElapsedFor(ctx, task.FinishedAt, now))
	default:
		return cancelledSummary.Format(ctx, ElapsedFor(ctx, task.FinishedAt, now))
	}
}

func ElapsedFor(ctx context.Context, from, to time.Time) string {
	if from.IsZero() {
		return DurationFor(ctx, 0)
	}
	return DurationFor(ctx, to.Sub(from))
}

// English, for what the model reads; DurationFor follows the context's language.
func Duration(duration time.Duration) string { return DurationFor(context.Background(), duration) }

func DurationFor(ctx context.Context, duration time.Duration) string {
	minutes := int(duration / time.Minute)
	switch {
	case minutes < 1:
		return underAMinute.Format(ctx)
	case minutes < 60:
		return minutesDuration.Format(ctx, minutes)
	case minutes%60 == 0:
		return hoursDuration.Format(ctx, minutes/60)
	default:
		return hoursMinutesLength.Format(ctx, minutes/60, minutes%60)
	}
}

func lookups(ctx context.Context, count int) string { return lookupCount.Format(ctx, count) }

// The results of failed tasks are stored in English for the model and shown in the context's
// language.
func ReportText(ctx context.Context, task Task) string {
	heading := reportHeading.Format(ctx, task.Title)
	if task.Partial {
		heading += "\n" + partialNote.Format(ctx)
	}
	result := strings.TrimSpace(task.Result)
	switch task.Result {
	case LimitReply.In(locale.English):
		result = LimitReply.Format(ctx)
	case InterruptedTwiceText.In(locale.English):
		result = InterruptedTwiceText.Format(ctx)
	default:
		for _, reply := range []locale.Text{turn.TimeoutReply, turn.StalledReply, turn.UnavailableReply, turn.QuotaReply, turn.ReconnectReply, turn.NotConnectedReply} {
			if task.Result == reply.In(locale.English) {
				result = reply.Format(ctx)
			}
		}
	}
	return heading + "\n\n" + result
}
