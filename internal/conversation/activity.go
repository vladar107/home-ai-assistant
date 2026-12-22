package conversation

import (
	"context"
	"hash/fnv"
	"math"
	"sync"
	"time"

	"github.com/vladar107/home-ai-assistant/internal/locale"
	agentruntime "github.com/vladar107/home-ai-assistant/internal/runtime"
	"github.com/vladar107/home-ai-assistant/internal/tools"
	"github.com/vladar107/home-ai-assistant/internal/turn"
)

const (
	defaultTypingInterval = 4 * time.Second
	defaultDraftDelay     = 8 * time.Second
	defaultDraftInterval  = 20 * time.Second
)

var thinkingLabel = locale.T("Thinking…", "Думаю…")

var activityLabels = map[string]locale.Text{
	tools.ActivityWeb:      locale.T("Searching the web…", "Ищу в интернете…"),
	tools.ActivityWeather:  locale.T("Checking the weather…", "Смотрю погоду…"),
	tools.ActivityMail:     locale.T("Reading your mail…", "Читаю твою почту…"),
	tools.ActivityCalendar: locale.T("Checking your calendar…", "Смотрю твой календарь…"),
	tools.ActivityFiles:    locale.T("Looking through your files…", "Просматриваю твои файлы…"),
	tools.ActivityHome:     locale.T("Checking your home…", "Проверяю твой дом…"),
	tools.ActivityTransit:  locale.T("Checking transit…", "Проверяю транспорт…"),
	tools.ActivityNotion:   locale.T("Looking in Notion…", "Смотрю в Notion…"),
	tools.ActivityGrafana:  locale.T("Checking the dashboards…", "Проверяю дашборды…"),
	tools.ActivityPlaces:   locale.T("Looking up places nearby…", "Ищу места поблизости…"),
	tools.ActivityImage:    locale.T("Drawing…", "Рисую…"),
	tools.ActivityServices: locale.T("Checking a connected service…", "Проверяю подключённый сервис…"),
}

// Best effort: a failed call skips that tick. stop returns only once the goroutine has, so nothing
// it sends lands after the caller moves on.
type turnActivity struct {
	service     *Service
	principalID string
	chatID      int64
	// Zero for a keeper that only types, such as one waiting for the turn slot.
	draftID int64
	started time.Time

	cancel   context.CancelFunc
	done     chan struct{}
	stopOnce sync.Once

	mu      sync.Mutex
	current string
}

func (s *Service) startActivity(ctx context.Context, principalID string, chatID, draftID int64) *turnActivity {
	activityCtx, cancel := context.WithCancel(ctx)
	a := &turnActivity{
		service:     s,
		principalID: principalID,
		chatID:      chatID,
		draftID:     draftID,
		started:     s.config.Now(),
		cancel:      cancel,
		done:        make(chan struct{}),
	}
	go a.run(activityCtx)
	return a
}

// Must never block, because the runtime's event loop calls it. A change reaches the draft on the
// next typing tick, so drafts never go out faster than typing does.
func (a *turnActivity) show(key string) {
	if a == nil {
		return
	}
	a.mu.Lock()
	a.current = key
	a.mu.Unlock()
}

func (a *turnActivity) stop() {
	if a == nil {
		return
	}
	a.stopOnce.Do(func() {
		a.cancel()
		<-a.done
	})
}

func (a *turnActivity) run(ctx context.Context) {
	defer close(a.done)
	config := a.service.config
	typing := time.NewTicker(config.TypingInterval)
	defer typing.Stop()
	a.sendTyping(ctx)

	var draftDue, refreshDue <-chan time.Time
	if a.draftID != 0 {
		delay := time.NewTimer(config.DraftDelay)
		defer delay.Stop()
		draftDue = delay.C
	}
	var refresh *time.Ticker
	defer func() {
		if refresh != nil {
			refresh.Stop()
		}
	}()
	shown := ""
	for {
		select {
		case <-ctx.Done():
			return
		case <-typing.C:
			a.sendTyping(ctx)
			if refresh != nil && a.label(ctx) != shown {
				shown = a.sendDraft(ctx)
				refresh.Reset(config.DraftInterval)
			}
		case <-draftDue:
			draftDue = nil
			shown = a.sendDraft(ctx)
			refresh = time.NewTicker(config.DraftInterval)
			refreshDue = refresh.C
		case <-refreshDue:
			shown = a.sendDraft(ctx)
		}
	}
}

func (a *turnActivity) label(ctx context.Context) string {
	a.mu.Lock()
	defer a.mu.Unlock()
	if label, known := activityLabels[a.current]; known {
		return label.Format(ctx)
	}
	return thinkingLabel.Format(ctx)
}

func (a *turnActivity) sendTyping(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}
	a.report(ctx, "typing", a.service.deliverer.SendTyping(ctx, a.chatID))
}

func (a *turnActivity) sendDraft(ctx context.Context) string {
	label := a.label(ctx)
	if ctx.Err() != nil {
		return label
	}
	text := label + " · " + elapsedText(ctx, a.service.config.Now().Sub(a.started))
	a.report(ctx, "draft", a.service.deliverer.SendMessageDraft(ctx, a.chatID, a.draftID, text, true))
	return label
}

// Never log the draft's text. A call cut short by stop is not a failure.
func (a *turnActivity) report(ctx context.Context, method string, err error) {
	if err == nil || ctx.Err() != nil {
		return
	}
	a.service.telemetry.RecordTurnIndicatorFailure(ctx, a.principalID, method)
	a.service.telemetry.ContextLogger(ctx, a.service.logger).WarnContext(ctx, "conversation.indicator.failed", "principal_id", a.principalID, "method", method, "error", err)
}

func elapsedText(ctx context.Context, elapsed time.Duration) string {
	if elapsed < time.Minute {
		return elapsedSeconds.Format(ctx, int(max(elapsed, 0)/time.Second))
	}
	return elapsedMinutes.Format(ctx, int(elapsed/time.Minute))
}

var (
	elapsedSeconds = locale.T("%ds", "%d с")
	elapsedMinutes = locale.T("%dm", "%d мин")
)

// Derived from the request, so a stop press can be matched to the turn without remembering past
// drafts.
func draftID(requestID string) int64 {
	hash := fnv.New64a()
	_, _ = hash.Write([]byte(requestID))
	if id := int64(hash.Sum64() & math.MaxInt64); id != 0 {
		return id
	}
	return 1
}

func activityKey(tool string, activities map[string]string) string {
	if tool == turn.WebSearchTool {
		return tools.ActivityWeb
	}
	return activities[tool]
}

type activitySink struct {
	activity   *turnActivity
	activities map[string]string
}

func (a activitySink) Emit(_ context.Context, event agentruntime.Event) error {
	if event.LoadsTools() {
		return nil
	}
	switch event.Type {
	case "tool_call":
		a.activity.show(activityKey(event.Text, a.activities))
	case "tool_result":
		a.activity.show("")
	}
	return nil
}
