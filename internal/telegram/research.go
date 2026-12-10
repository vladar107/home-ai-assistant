package telegram

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"time"

	"github.com/vladar107/home-ai-assistant/internal/conversation"
	"github.com/vladar107/home-ai-assistant/internal/locale"
	"github.com/vladar107/home-ai-assistant/internal/schedule"
)

const (
	researchSectionPrefix = "research"
	researchOnAction      = "on"
	researchOffAction     = "off"
	researchCheckAction   = "check"
)

var (
	ResearchTooManyNote  = locale.T("You already have the maximum number of scheduled jobs. Remove one in /jobs, then turn Research on.", "У тебя уже максимальное число заданий по расписанию. Удали одно в /jobs, а затем включи исследование.")
	ResearchBusyNote     = locale.T("A check is already running; if it finds something worth telling you, it arrives as a message.", "Проверка уже идёт; если она найдёт что-то, о чём стоит сказать, придёт сообщение.")
	ResearchCheckingNote = locale.T("Looking now; anything worth telling you arrives here as a message, and if I find nothing I say there is nothing to report.", "Смотрю сейчас; всё, о чём стоит сказать, придёт сюда сообщением, а если ничего не найду, напишу, что сообщить нечего.")
	ResearchCapNote      = locale.T("I already sent today's message, or this week's three, so nothing runs now; the next check runs once the limit allows.", "Сегодняшнее сообщение или три сообщения за эту неделю уже отправлены, поэтому сейчас ничего не запускается; следующая проверка будет, когда лимит это позволит.")

	researchName      = locale.T("Research", "Исследование")
	researchCheckBtn  = locale.T("Check now", "Проверить сейчас")
	researchOffButton = locale.T("Turn off Research", "Выключить исследование")
	researchOnButton  = locale.T("Turn on Research", "Включить исследование")
	ResearchOnLine    = locale.T("Research: on. Once a day around 10:00 I look through what my tools can read, such as your mail, your calendar, and the web for what your brief names, for something you would want to know that no other job has told you. At most one message a day and three a week; otherwise I stay quiet. With no brief I bring up only money or a right you can still claim, such as a refund. Tell me in chat what interests you and I keep it as the brief. A 👎 on one of my messages keeps that topic away. I keep private notes between runs; turning this off forgets them and your reactions to my messages. Press Check now to look at once. Uses your model subscription.", "Исследование: включено. Раз в день около 10:00 я просматриваю то, что могут прочитать мои инструменты, например твою почту, календарь и интернет по темам из твоих пожеланий, в поисках того, что тебе стоило бы знать и о чём не сообщило ни одно другое задание. Не больше одного сообщения в день и трёх в неделю; в остальное время тишина. Без пожеланий я сообщаю только о деньгах или правах, которые ты ещё можешь получить, например о возврате. Напиши мне в чате, что тебе интересно, и я сохраню это как пожелания. 👎 на моём сообщении убирает эту тему. Между запусками я веду личные заметки; если выключить исследование, они забываются вместе с твоими реакциями на мои сообщения. Нажми «Проверить сейчас», чтобы посмотреть сразу. Использует твою подписку на модель.")
	ResearchOffLine   = locale.T("Research: off. Turn it on and once a day I look through your mail, your calendar, and the web for something you would want to know that no other job has told you, at most one message a day and three a week, and quiet otherwise. You can tell me in chat what interests you. Needs a connected model subscription, which it uses.", "Исследование: выключено. Включи, и раз в день я буду просматривать твою почту, календарь и интернет в поисках того, что тебе стоило бы знать и о чём не сообщило ни одно другое задание, не больше одного сообщения в день и трёх в неделю, а в остальное время тишина. Можешь написать мне в чате, что тебе интересно. Нужна подключённая подписка на модель, которую эта функция использует.")
)

// ResearchController is the Research service as the Research switch sees it.
type ResearchController interface {
	// Forget removes the principal's private notes and the finds with their reactions.
	Forget(ctx context.Context, principalID string) error
	// CapReached reports whether a run at at must stay quiet under the cap on finds.
	CapReached(ctx context.Context, principalID string, at time.Time) (bool, error)
}

// NewResearchSection is the page that turns the principal's daily Research run on and off. now is
// the scheduler's clock, which Check now reads the cap at.
func NewResearchSection(schedules ScheduleController, research ResearchController, now func() time.Time, logger *slog.Logger, telemetry Telemetry) Section {
	if now == nil {
		now = time.Now
	}
	return researchSection{schedules: schedules, research: research, now: now, logger: logger, telemetry: telemetryOrNoop(telemetry)}
}

type researchSection struct {
	schedules ScheduleController
	research  ResearchController
	now       func() time.Time
	logger    *slog.Logger
	telemetry Telemetry
}

func (r researchSection) prefix() string { return researchSectionPrefix }

func (r researchSection) helpTopic() string { return "research" }

func (r researchSection) enabled(ctx context.Context, principalID string) (bool, error) {
	jobs, err := r.schedules.Jobs(ctx, principalID)
	if err != nil {
		return false, err
	}
	id := schedule.ResearchJobID(principalID)
	for _, job := range jobs {
		if job.ID == id {
			return job.Enabled, nil
		}
	}
	return false, nil
}

func (r researchSection) summary(ctx context.Context, principalID string) (settingsSummary, error) {
	enabled, err := r.enabled(ctx, principalID)
	if err != nil {
		return settingsSummary{}, err
	}
	return settingsSummary{name: researchName.Format(ctx), state: stateOf(ctx, enabled)}, nil
}

func (r researchSection) render(ctx context.Context, principalID string) (settingsView, error) {
	enabled, err := r.enabled(ctx, principalID)
	if err != nil {
		return settingsView{}, err
	}
	if enabled {
		return settingsView{
			lines: []string{ResearchOnLine.Format(ctx)},
			buttons: []InlineButton{
				{Text: researchCheckBtn.Format(ctx), CallbackData: researchSectionPrefix + ":" + researchCheckAction},
				{Text: researchOffButton.Format(ctx), CallbackData: researchSectionPrefix + ":" + researchOffAction},
			},
		}, nil
	}
	return settingsView{
		lines:   []string{ResearchOffLine.Format(ctx)},
		buttons: []InlineButton{{Text: researchOnButton.Format(ctx), CallbackData: researchSectionPrefix + ":" + researchOnAction}},
	}, nil
}

func (r researchSection) act(ctx context.Context, principalID string, _ int64, action string) (settingsOutcome, error) {
	id := schedule.ResearchJobID(principalID)
	logger := r.telemetry.ContextLogger(ctx, r.logger)
	switch action {
	case researchOnAction:
		jobs, err := r.schedules.Jobs(ctx, principalID)
		if err != nil {
			return settingsOutcome{}, err
		}
		for _, job := range jobs {
			if job.ID != id {
				continue
			}
			if !job.Enabled {
				if _, err := r.schedules.SetEnabled(ctx, principalID, id, true); err != nil {
					return settingsOutcome{}, err
				}
				logger.InfoContext(ctx, "research.changed", "principal_id", principalID, "enabled", true)
			}
			return settingsOutcome{}, nil
		}
		prepared, err := r.schedules.Prepare(principalID, schedule.ResearchName, schedule.ResearchType,
			schedule.Timing{Cron: schedule.ResearchCron, Zone: r.schedules.DefaultZone()}, []byte(`{}`))
		if err != nil {
			return settingsOutcome{}, err
		}
		created, err := r.schedules.Create(ctx, id, prepared)
		if err != nil {
			if errors.Is(err, schedule.ErrTooManyJobs) {
				return settingsOutcome{note: ResearchTooManyNote.Format(ctx)}, nil
			}
			return settingsOutcome{}, err
		}
		if created {
			logger.InfoContext(ctx, "research.changed", "principal_id", principalID, "enabled", true)
		}
		return settingsOutcome{}, nil
	case researchCheckAction:
		enabled, err := r.enabled(ctx, principalID)
		if err != nil || !enabled {
			return settingsOutcome{}, err
		}
		return r.check(ctx, principalID)
	case researchOffAction:
		changed, err := r.schedules.SetEnabled(ctx, principalID, id, false)
		if err != nil {
			return settingsOutcome{}, err
		}
		// Turning it on again starts with no notes and no remembered finds, as the page says.
		if err := r.research.Forget(ctx, principalID); err != nil {
			return settingsOutcome{}, err
		}
		if changed {
			logger.InfoContext(ctx, "research.changed", "principal_id", principalID, "enabled", false)
		}
		return settingsOutcome{}, nil
	default:
		return settingsOutcome{}, errUnknownSettingsAction
	}
}

// check queues one run of the principal's Research job, named by the press so a retried update
// queues no second one, unless the cap on finds already holds, when a run could only stay quiet. A
// run already queued or running is left to finish.
func (r researchSection) check(ctx context.Context, principalID string) (settingsOutcome, error) {
	capped, err := r.research.CapReached(ctx, principalID, r.now())
	if err != nil {
		return settingsOutcome{}, err
	}
	if capped {
		return settingsOutcome{note: ResearchCapNote.Format(ctx)}, nil
	}
	id := schedule.ResearchJobID(principalID)
	busy, err := r.schedules.Busy(ctx, principalID, id)
	if err != nil {
		return settingsOutcome{}, err
	}
	if busy {
		return settingsOutcome{note: ResearchBusyNote.Format(ctx)}, nil
	}
	queued, err := r.schedules.RunNow(ctx, principalID, id, pressTriggerFrom(ctx))
	if err != nil || !queued {
		return settingsOutcome{}, err
	}
	r.telemetry.ContextLogger(ctx, r.logger).InfoContext(ctx, "research.check.queued", "principal_id", principalID)
	return settingsOutcome{note: ResearchCheckingNote.Format(ctx)}, nil
}

// ResearchFeedback keeps the user's reactions to the Research run's messages.
type ResearchFeedback interface {
	// React records the reaction on the find sent as the message and returns the class kept, ""
	// when the reaction was removed, and false when the message is not a Research find.
	React(ctx context.Context, principalID string, messageID int64, emojis []string) (string, bool, error)
}

// ResearchReports finds the job report a message was sent as.
type ResearchReports interface {
	JobReportByMessage(ctx context.Context, principalID string, messageID int64) (schedule.Report, bool, error)
}

// ResearchFinds is the Research service as reactions see it.
type ResearchFinds interface {
	React(ctx context.Context, principalID, findID, class, emoji string) (bool, error)
}

// ResearchReactions records a reaction to a message of the Research job on the find it sent,
// whose ID is the run's and so its report's.
type ResearchReactions struct {
	Reports  ResearchReports
	Research ResearchFinds
}

var _ ResearchFeedback = ResearchReactions{}

func (r ResearchReactions) React(ctx context.Context, principalID string, messageID int64, emojis []string) (string, bool, error) {
	report, found, err := r.Reports.JobReportByMessage(ctx, principalID, messageID)
	if err != nil || !found || report.JobType != schedule.ResearchType {
		return "", false, err
	}
	class, emoji := conversation.FeedbackClass(emojis), ""
	// A find keeps only a positive or negative reaction; any other tells the run nothing, so it
	// stands as none.
	if class == conversation.FeedbackOther {
		class = ""
	}
	if class != "" {
		index := slices.IndexFunc(emojis, func(e string) bool { return conversation.FeedbackClass([]string{e}) == class })
		emoji = emojis[index]
	}
	recorded, err := r.Research.React(ctx, principalID, report.ID, class, emoji)
	if err != nil || !recorded {
		return "", false, err
	}
	return class, true, nil
}
