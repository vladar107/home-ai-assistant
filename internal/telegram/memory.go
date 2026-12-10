package telegram

import (
	"context"
	"errors"
	"log/slog"
	"strconv"
	"strings"

	"github.com/vladar107/home-ai-assistant/internal/locale"
	"github.com/vladar107/home-ai-assistant/internal/memory"
	"github.com/vladar107/home-ai-assistant/internal/schedule"
)

const (
	memorySectionPrefix = "memory"
	memoryOnAction      = "on"
	memoryOffAction     = "off"
	learnOnAction       = "learn_on"
	learnOffAction      = "learn_off"
	proceduresOnAction  = "procedures_on"
	proceduresOffAction = "procedures_off"
	reviewOnAction      = "review_on"
	reviewOffAction     = "review_off"
	reviewNowAction     = "review_now"
	dailyOnAction       = "daily_on"
	dailyOffAction      = "daily_off"

	memoryCallbackPrefix  = "mem"
	memoryDeleteAction    = "del"
	procedureDeleteAction = "pdel"
	memoryPageAction      = "page"
	memoryAskAction       = "ask"
	memoryClearAction     = "clear"
	memoryBackAction      = "back"

	memoriesPerPage = 8
	deletesPerRow   = 4
)

var (
	MemoryTitle             = locale.T("Memory", "Память")
	MemoryReviewBusyNote    = locale.T("A review is already running; anything worth learning arrives as cards.", "Обзор уже идёт; всё, чему стоит научиться, придёт карточками.")
	MemoryReviewTooManyNote = locale.T("You already have the maximum number of scheduled jobs. Remove one in /jobs, then turn the weekly review on.", "У тебя уже максимальное число заданий по расписанию. Удали одно в /jobs, а затем включи еженедельный обзор.")

	MemoryDailyTooManyNote = locale.T("You already have the maximum number of scheduled jobs. Remove one in /jobs, then turn the daily notes on.", "У тебя уже максимальное число заданий по расписанию. Удали одно в /jobs, а затем включи дневные заметки.")

	memoryPageTitle         = locale.T("Memory (page %d of %d)", "Память (страница %d из %d)")
	memoryLearnedMarker     = locale.T(" (learned)", " (из опыта)")
	memoryInstructions      = locale.T("Instructions", "Инструкции")
	memoryFacts             = locale.T("Facts", "Факты")
	memoryProcedures        = locale.T("Procedures", "Процедуры")
	memoryTurnOffButton     = locale.T("Turn off memory", "Выключить память")
	memoryTurnOnButton      = locale.T("Turn on memory", "Включить память")
	memoryLearnButton       = locale.T("Learn from 👎", "Учиться на 👎")
	memoryStopLearnButton   = locale.T("Stop learning from 👎", "Не учиться на 👎")
	memoryProceduresOn      = locale.T("Learn procedures", "Запоминать процедуры")
	memoryProceduresOff     = locale.T("Stop learning procedures", "Не запоминать процедуры")
	memoryReviewNowButton   = locale.T("Review now", "Обзор сейчас")
	memoryReviewOffButton   = locale.T("Turn off weekly review", "Выключить еженедельный обзор")
	memoryReviewOnButton    = locale.T("Turn on weekly review", "Включить еженедельный обзор")
	memoryDailyOffButton    = locale.T("Turn off daily notes", "Выключить дневные заметки")
	memoryDailyOnButton     = locale.T("Turn on daily notes", "Включить дневные заметки")
	memoryDeleteButton      = locale.T("Delete %s", "Удалить %s")
	memoryPreviousButton    = locale.T("‹ Previous", "‹ Назад")
	memoryNextButton        = locale.T("Next ›", "Далее ›")
	memoryForgetAllButton   = locale.T("Forget everything", "Забыть всё")
	memoryForgetAllYes      = locale.T("Yes, forget everything", "Да, забыть всё")
	memoryForgetAllQuestion = locale.N("Forget all %[1]d items? I will not know any of it in later conversations, and this cannot be undone.",
		"Forget all %[1]d items? I will not know any of it in later conversations, and this cannot be undone.",
		"Забыть всё (%[1]d запись)? Ничего из этого я не буду знать в следующих разговорах, и отменить это нельзя.",
		"Забыть всё (%[1]d записи)? Ничего из этого я не буду знать в следующих разговорах, и отменить это нельзя.",
		"Забыть всё (%[1]d записей)? Ничего из этого я не буду знать в следующих разговорах, и отменить это нельзя.")

	memoryForgetNotesQuestion = locale.T("Forget your daily notes? I will not know any of them in later conversations, and this cannot be undone.",
		"Забыть дневные заметки? Ничего из них я не буду знать в следующих разговорах, и отменить это нельзя.")
	MemoryOnlyNotesReply = locale.T("I keep only daily notes of our conversations; I read the last week's in every conversation.", "Я храню только дневные заметки о наших разговорах; заметки за последнюю неделю я читаю в каждом разговоре.")

	NoMemoryReply      = locale.T("I have nothing remembered about you. Tell me in conversation, for example: remember that I prefer short answers.", "Я ничего о тебе не помню. Скажи мне в разговоре, например: запомни, что я предпочитаю короткие ответы.")
	MemoryGoneReply    = locale.T("That entry no longer exists.", "Этой записи больше нет.")
	MemoryOffNote      = locale.T("Memory is off: nothing here is used until you turn it on in /settings.", "Память выключена: ничего отсюда не используется, пока ты не включишь её в /settings.")
	MemoryClearedNote  = locale.T("Forgot everything.", "Всё забыто.")
	MemoryOnLine       = locale.T("Memory: on (the default). I keep the preferences and facts you ask me to remember, or that I learn in conversation, and use them in every conversation, scheduled run, and background task. See and delete them with /memory.", "Память: включена (по умолчанию). Я храню предпочтения и факты, которые ты просишь запомнить или которые я узнаю в разговоре, и использую их в каждом разговоре, запуске по расписанию и фоновой задаче. Посмотреть и удалить их можно через /memory.")
	MemoryOffLine      = locale.T("Memory: off. I do not use or add to what I remembered; the saved entries are kept until you delete them in /memory.", "Память: выключена. Я не использую и не пополняю то, что запомнено; сохранённые записи остаются, пока ты не удалишь их в /memory.")
	MemoryLearnOnLine  = locale.T("Learn from 👎: on (the default). When you mark a reply 👎 and the mistake would recur, I may propose an instruction to avoid it; it is kept only if you confirm.", "Учиться на 👎: включено (по умолчанию). Когда ты ставишь ответу 👎 и ошибка могла бы повториться, я могу предложить инструкцию, чтобы её избежать; она сохраняется, только если ты подтвердишь.")
	MemoryLearnOffLine = locale.T("Learn from 👎: off. A 👎 only makes me look at that reply again.", "Учиться на 👎: выключено. 👎 лишь заставляет меня ещё раз посмотреть на этот ответ.")
	MemoryPrivacyLine  = locale.T("Memory, including the procedures you kept, is kept until you delete it in /memory and goes to your model with every request while it is on; a procedure's steps go only when I read it. "+
		"For the weekly review I count each day how often each tool's calls succeeded or failed, never what they were asked or answered, and delete the counts after 30 days. "+
		"Daily notes are kept for a year, go to your model with every request while memory is on, and are deleted with Forget everything.", "Память, включая сохранённые тобой процедуры, хранится, пока ты не удалишь её в /memory, и, пока она включена, уходит твоей модели с каждым запросом; шаги процедуры уходят, только когда я её читаю. Для еженедельного обзора я каждый день считаю, как часто вызовы каждого инструмента завершались успехом или ошибкой, но не то, о чём их спрашивали и что они отвечали, и удаляю счётчики через 30 дней. Дневные заметки хранятся год, уходят твоей модели с каждым запросом, пока память включена, и удаляются кнопкой «Забыть всё».")
	MemoryProceduresOnLine  = locale.T("Learn procedures: on (the default). After a request that took several steps, I may offer to keep how it was done as a procedure, which I read before similar requests; it is kept only if you confirm.", "Запоминать процедуры: включено (по умолчанию). После запроса, который потребовал нескольких шагов, я могу предложить сохранить, как он был выполнен, в виде процедуры, которую я прочитаю перед похожими запросами; она сохраняется, только если ты подтвердишь.")
	MemoryProceduresOffLine = locale.T("Learn procedures: off. I offer no new procedures; the ones you kept are still used until you delete them in /memory.", "Запоминать процедуры: выключено. Новых процедур я не предлагаю; сохранённые тобой продолжают использоваться, пока ты не удалишь их в /memory.")
	MemoryReviewOnLine      = locale.T("Weekly review: on. Every Sunday at 18:00 I look back at the week: the replies you marked 👎, the tools that failed, and your instructions and procedures. I offer at most three changes and two tasks for your task board, if you connected one, as cards; nothing changes unless you confirm. Press Review now to look at once. Uses your model subscription.", "Еженедельный обзор: включён. Каждое воскресенье в 18:00 я оглядываюсь на неделю: ответы с твоим 👎, инструменты, давшие сбой, твои инструкции и процедуры. Я предлагаю карточками не больше трёх изменений и двух задач для твоей доски задач, если она подключена; без твоего подтверждения ничего не меняется. Нажми «Обзор сейчас», чтобы посмотреть сразу. Использует твою подписку на модель.")
	MemoryReviewOffLine     = locale.T("Weekly review: off (the default). Turn it on and every Sunday evening I look back at the week and offer what is worth learning, at most three changes and two tasks for your task board if you connected one, as cards; nothing changes unless you confirm. Uses your model subscription.", "Еженедельный обзор: выключен (по умолчанию). Включи, и каждый воскресный вечер я буду оглядываться на неделю и предлагать карточками то, чему стоит научиться, не больше трёх изменений и двух задач для твоей доски задач, если она подключена; без твоего подтверждения ничего не меняется. Использует твою подписку на модель.")
	MemoryDailyOnLine       = locale.T("Daily notes: on. Every night at 03:00 I write a short note of what we discussed, decided, and promised the day before, from what you wrote and from my replies that came before I read any mail or web page. I read the last week's notes in every conversation, and older ones when you ask. Uses your model subscription.", "Дневные заметки: включены. Каждую ночь в 03:00 я пишу короткую заметку о том, что мы обсуждали, решили и пообещали накануне, по твоим сообщениям и моим ответам, данным до чтения какой-либо почты или веб-страницы. Заметки за последнюю неделю я читаю в каждом разговоре, а более старые, когда ты просишь. Использует твою подписку на модель.")
	MemoryDailyOffLine      = locale.T("Daily notes: off (the default). Turn them on and every night I write a short note of the day's conversations, so I remember what we discussed even after a conversation ends. Notes already written are kept until you press Forget everything in /memory, and are deleted after a year. Uses your model subscription.", "Дневные заметки: выключены (по умолчанию). Включи, и каждую ночь я буду писать короткую заметку о разговорах дня, чтобы помнить, что мы обсуждали, даже когда разговор закончился. Уже написанные заметки хранятся, пока ты не нажмёшь «Забыть всё» в /memory, и удаляются через год. Использует твою подписку на модель.")
	MemoryReviewingNote     = locale.T("Reviewing the past week now; anything worth learning arrives as cards.", "Подвожу итоги недели; всё, чему стоит научиться, придёт карточками.")
)

// MemoryController is implemented by the memory service; nil leaves /memory out. Its /settings
// switch and /privacy line are NewMemorySection's.
type MemoryController interface {
	Entries(context.Context, string) ([]memory.Entry, error)
	Remove(context.Context, string, string) (bool, error)
	Clear(context.Context, string) (int, error)
	// HasDailyNotes reports whether the principal holds a daily note, which Clear deletes too.
	HasDailyNotes(context.Context, string) (bool, error)
	Enabled(context.Context, string) (bool, error)
	SetEnabled(context.Context, string, bool) error
	// LearnsFromFeedback is false while memory is off.
	LearnsFromFeedback(context.Context, string) (bool, error)
	SetLearnFromFeedback(context.Context, string, bool) error
	Procedures(context.Context, string) ([]memory.Procedure, error)
	RemoveProcedure(context.Context, string, string) (bool, error)
	// LearnsProcedures is false while memory is off.
	LearnsProcedures(context.Context, string) (bool, error)
	SetLearnProcedures(context.Context, string, bool) error
}

// NewMemorySection is the page that turns the principal's memory, learning from 👎, learning
// procedures, and the weekly review on and off.
func NewMemorySection(memory MemoryController, schedules ScheduleController, logger *slog.Logger, telemetry Telemetry) Section {
	return memorySection{memory: memory, schedules: schedules, logger: logger, telemetry: telemetryOrNoop(telemetry)}
}

type memorySection struct {
	memory    MemoryController
	schedules ScheduleController
	logger    *slog.Logger
	telemetry Telemetry
}

func (m memorySection) prefix() string { return memorySectionPrefix }

func (m memorySection) helpTopic() string { return "memory" }

func (m memorySection) privacy(ctx context.Context, _ string) ([]string, error) {
	return []string{MemoryPrivacyLine.Format(ctx)}, nil
}

func (m memorySection) summary(ctx context.Context, principalID string) (settingsSummary, error) {
	enabled, err := m.memory.Enabled(ctx, principalID)
	if err != nil {
		return settingsSummary{}, err
	}
	return settingsSummary{name: MemoryTitle.Format(ctx), state: stateOf(ctx, enabled)}, nil
}

func (m memorySection) render(ctx context.Context, principalID string) (settingsView, error) {
	enabled, err := m.memory.Enabled(ctx, principalID)
	if err != nil {
		return settingsView{}, err
	}
	if enabled {
		learn, err := m.memory.LearnsFromFeedback(ctx, principalID)
		if err != nil {
			return settingsView{}, err
		}
		view := settingsView{
			lines:   []string{MemoryOnLine.Format(ctx), MemoryLearnOffLine.Format(ctx)},
			buttons: []InlineButton{{Text: memoryTurnOffButton.Format(ctx), CallbackData: memorySectionPrefix + ":" + memoryOffAction}, {Text: memoryLearnButton.Format(ctx), CallbackData: memorySectionPrefix + ":" + learnOnAction}},
		}
		if learn {
			view.lines[1] = MemoryLearnOnLine.Format(ctx)
			view.buttons[1] = InlineButton{Text: memoryStopLearnButton.Format(ctx), CallbackData: memorySectionPrefix + ":" + learnOffAction}
		}
		procedures, err := m.memory.LearnsProcedures(ctx, principalID)
		if err != nil {
			return settingsView{}, err
		}
		if procedures {
			view.lines = append(view.lines, MemoryProceduresOnLine.Format(ctx))
			view.rows = [][]InlineButton{{{Text: memoryProceduresOff.Format(ctx), CallbackData: memorySectionPrefix + ":" + proceduresOffAction}}}
		} else {
			view.lines = append(view.lines, MemoryProceduresOffLine.Format(ctx))
			view.rows = [][]InlineButton{{{Text: memoryProceduresOn.Format(ctx), CallbackData: memorySectionPrefix + ":" + proceduresOnAction}}}
		}
		review, err := m.reviewing(ctx, principalID)
		if err != nil {
			return settingsView{}, err
		}
		if review {
			view.lines = append(view.lines, MemoryReviewOnLine.Format(ctx))
			view.rows = append(view.rows, []InlineButton{
				{Text: memoryReviewNowButton.Format(ctx), CallbackData: memorySectionPrefix + ":" + reviewNowAction},
				{Text: memoryReviewOffButton.Format(ctx), CallbackData: memorySectionPrefix + ":" + reviewOffAction},
			})
		} else {
			view.lines = append(view.lines, MemoryReviewOffLine.Format(ctx))
			view.rows = append(view.rows, []InlineButton{{Text: memoryReviewOnButton.Format(ctx), CallbackData: memorySectionPrefix + ":" + reviewOnAction}})
		}
		daily, err := m.dailyNoting(ctx, principalID)
		if err != nil {
			return settingsView{}, err
		}
		if daily {
			view.lines = append(view.lines, MemoryDailyOnLine.Format(ctx))
			view.rows = append(view.rows, []InlineButton{{Text: memoryDailyOffButton.Format(ctx), CallbackData: memorySectionPrefix + ":" + dailyOffAction}})
		} else {
			view.lines = append(view.lines, MemoryDailyOffLine.Format(ctx))
			view.rows = append(view.rows, []InlineButton{{Text: memoryDailyOnButton.Format(ctx), CallbackData: memorySectionPrefix + ":" + dailyOnAction}})
		}
		return view, nil
	}
	return settingsView{
		lines:   []string{MemoryOffLine.Format(ctx)},
		buttons: []InlineButton{{Text: memoryTurnOnButton.Format(ctx), CallbackData: memorySectionPrefix + ":" + memoryOnAction}},
	}, nil
}

func (m memorySection) act(ctx context.Context, principalID string, _ int64, action string) (settingsOutcome, error) {
	switch action {
	case memoryOnAction, memoryOffAction:
		enabled := action == memoryOnAction
		if err := m.memory.SetEnabled(ctx, principalID, enabled); err != nil {
			return settingsOutcome{}, err
		}
		m.telemetry.ContextLogger(ctx, m.logger).InfoContext(ctx, "memory.changed", "principal_id", principalID, "enabled", enabled)
		return settingsOutcome{}, nil
	case learnOnAction, learnOffAction:
		learn := action == learnOnAction
		if err := m.memory.SetLearnFromFeedback(ctx, principalID, learn); err != nil {
			return settingsOutcome{}, err
		}
		m.telemetry.ContextLogger(ctx, m.logger).InfoContext(ctx, "memory.learning.changed", "principal_id", principalID, "learn", learn)
		return settingsOutcome{}, nil
	case proceduresOnAction, proceduresOffAction:
		learn := action == proceduresOnAction
		if err := m.memory.SetLearnProcedures(ctx, principalID, learn); err != nil {
			return settingsOutcome{}, err
		}
		m.telemetry.ContextLogger(ctx, m.logger).InfoContext(ctx, "memory.procedures.changed", "principal_id", principalID, "learn", learn)
		return settingsOutcome{}, nil
	case reviewOnAction, reviewOffAction, reviewNowAction:
		// The review needs memory on, so its buttons do nothing while memory is off.
		enabled, err := m.memory.Enabled(ctx, principalID)
		if err != nil || !enabled {
			return settingsOutcome{}, err
		}
		return m.actOnReview(ctx, principalID, action)
	case dailyOnAction, dailyOffAction:
		enabled, err := m.memory.Enabled(ctx, principalID)
		if err != nil || !enabled {
			return settingsOutcome{}, err
		}
		return m.actOnDaily(ctx, principalID, action)
	default:
		return settingsOutcome{}, errUnknownSettingsAction
	}
}

// dailyNoting reports whether the principal's daily notes job exists and is enabled.
func (m memorySection) dailyNoting(ctx context.Context, principalID string) (bool, error) {
	jobs, err := m.schedules.Jobs(ctx, principalID)
	if err != nil {
		return false, err
	}
	id := schedule.DailyNotesJobID(principalID)
	for _, job := range jobs {
		if job.ID == id {
			return job.Enabled, nil
		}
	}
	return false, nil
}

// actOnDaily creates the principal's daily notes job, or deletes it and keeps the notes already
// written. Turning it on runs nothing at once. A job paused in /jobs is created again rather than
// resumed, because the run covers nothing said before the job's creation and the user did not agree
// to notes of the days it was paused.
func (m memorySection) actOnDaily(ctx context.Context, principalID, action string) (settingsOutcome, error) {
	id := schedule.DailyNotesJobID(principalID)
	logger := m.telemetry.ContextLogger(ctx, m.logger)
	if action == dailyOffAction {
		deleted, err := m.schedules.Delete(ctx, principalID, id)
		if err != nil {
			return settingsOutcome{}, err
		}
		if deleted {
			logger.InfoContext(ctx, "memory.daily.changed", "principal_id", principalID, "enabled", false)
		}
		return settingsOutcome{}, nil
	}
	jobs, err := m.schedules.Jobs(ctx, principalID)
	if err != nil {
		return settingsOutcome{}, err
	}
	for _, job := range jobs {
		if job.ID != id {
			continue
		}
		if job.Enabled {
			return settingsOutcome{}, nil
		}
		if _, err := m.schedules.Delete(ctx, principalID, id); err != nil {
			return settingsOutcome{}, err
		}
	}
	prepared, err := m.schedules.Prepare(principalID, schedule.DailyNotesName, schedule.DailyNotesType,
		schedule.Timing{Cron: schedule.DailyNotesCron, Zone: m.schedules.DefaultZone()}, memory.DailyNotesConfigJSON())
	if err != nil {
		return settingsOutcome{}, err
	}
	created, err := m.schedules.Create(ctx, id, prepared)
	if err != nil {
		if errors.Is(err, schedule.ErrTooManyJobs) {
			return settingsOutcome{note: MemoryDailyTooManyNote.Format(ctx)}, nil
		}
		return settingsOutcome{}, err
	}
	if created {
		logger.InfoContext(ctx, "memory.daily.changed", "principal_id", principalID, "enabled", true)
	}
	return settingsOutcome{}, nil
}

// reviewing reports whether the principal's weekly review job exists and is enabled.
func (m memorySection) reviewing(ctx context.Context, principalID string) (bool, error) {
	jobs, err := m.schedules.Jobs(ctx, principalID)
	if err != nil {
		return false, err
	}
	id := schedule.ReviewJobID(principalID)
	for _, job := range jobs {
		if job.ID == id {
			return job.Enabled, nil
		}
	}
	return false, nil
}

// actOnReview creates or resumes the principal's weekly review job, deletes it, or queues one run of
// it. Turning it on runs nothing at once; Review now does.
func (m memorySection) actOnReview(ctx context.Context, principalID, action string) (settingsOutcome, error) {
	id := schedule.ReviewJobID(principalID)
	logger := m.telemetry.ContextLogger(ctx, m.logger)
	switch action {
	case reviewOnAction:
		jobs, err := m.schedules.Jobs(ctx, principalID)
		if err != nil {
			return settingsOutcome{}, err
		}
		for _, job := range jobs {
			if job.ID != id {
				continue
			}
			if !job.Enabled {
				if _, err := m.schedules.SetEnabled(ctx, principalID, id, true); err != nil {
					return settingsOutcome{}, err
				}
				logger.InfoContext(ctx, "memory.review.changed", "principal_id", principalID, "enabled", true)
			}
			return settingsOutcome{}, nil
		}
		prepared, err := m.schedules.Prepare(principalID, schedule.ReviewName, schedule.ReviewType,
			schedule.Timing{Cron: schedule.ReviewCron, Zone: m.schedules.DefaultZone()}, memory.ReviewConfigJSON())
		if err != nil {
			return settingsOutcome{}, err
		}
		created, err := m.schedules.Create(ctx, id, prepared)
		if err != nil {
			if errors.Is(err, schedule.ErrTooManyJobs) {
				return settingsOutcome{note: MemoryReviewTooManyNote.Format(ctx)}, nil
			}
			return settingsOutcome{}, err
		}
		if created {
			logger.InfoContext(ctx, "memory.review.changed", "principal_id", principalID, "enabled", true)
		}
		return settingsOutcome{}, nil
	case reviewOffAction:
		deleted, err := m.schedules.Delete(ctx, principalID, id)
		if err != nil {
			return settingsOutcome{}, err
		}
		if deleted {
			logger.InfoContext(ctx, "memory.review.changed", "principal_id", principalID, "enabled", false)
		}
		return settingsOutcome{}, nil
	default:
		reviewing, err := m.reviewing(ctx, principalID)
		if err != nil || !reviewing {
			return settingsOutcome{}, err
		}
		// A review already queued or running is left to finish, so two never share the subscription.
		busy, err := m.schedules.Busy(ctx, principalID, id)
		if err != nil {
			return settingsOutcome{}, err
		}
		if busy {
			return settingsOutcome{note: MemoryReviewBusyNote.Format(ctx)}, nil
		}
		queued, err := m.schedules.RunNow(ctx, principalID, id, pressTriggerFrom(ctx))
		if err != nil || !queued {
			return settingsOutcome{}, err
		}
		logger.InfoContext(ctx, "memory.review.queued", "principal_id", principalID)
		return settingsOutcome{note: MemoryReviewingNote.Format(ctx)}, nil
	}
}

// memoryItem is one numbered line of /memory: an entry, or a procedure by its title. remove is the
// callback action that deletes it.
type memoryItem struct {
	id      string
	heading string
	text    string
	learned bool
	remove  string
}

// memoryItems are the principal's entries, instructions first, and then their procedures.
func memoryItems(ctx context.Context, principalID string, controller MemoryController) ([]memoryItem, error) {
	entries, err := controller.Entries(ctx, principalID)
	if err != nil {
		return nil, err
	}
	procedures, err := controller.Procedures(ctx, principalID)
	if err != nil {
		return nil, err
	}
	headings := map[string]string{memory.KindInstruction: memoryInstructions.Format(ctx), memory.KindFact: memoryFacts.Format(ctx)}
	items := make([]memoryItem, 0, len(entries)+len(procedures))
	for _, entry := range entries {
		items = append(items, memoryItem{id: entry.ID, heading: headings[entry.Kind], text: entry.Text, learned: entry.Source == memory.SourceLearned, remove: memoryDeleteAction})
	}
	for _, procedure := range procedures {
		items = append(items, memoryItem{id: procedure.ID, heading: memoryProcedures.Format(ctx), text: procedure.Title, learned: procedure.Source == memory.SourceLearned, remove: procedureDeleteAction})
	}
	return items, nil
}

// renderMemory lists one page of the principal's entries, instructions first, and then their
// procedures, with Delete buttons numbered like the list. A page past the end shows the last one.
func renderMemory(ctx context.Context, principalID string, controller MemoryController, page int) (string, InlineKeyboard, error) {
	entries, err := memoryItems(ctx, principalID, controller)
	if err != nil {
		return "", nil, err
	}
	enabled, err := controller.Enabled(ctx, principalID)
	if err != nil {
		return "", nil, err
	}
	if len(entries) == 0 {
		notes, err := controller.HasDailyNotes(ctx, principalID)
		if err != nil {
			return "", nil, err
		}
		text := NoMemoryReply.Format(ctx)
		var keyboard InlineKeyboard
		if notes {
			text = MemoryOnlyNotesReply.Format(ctx)
			keyboard = InlineKeyboard{{{Text: memoryForgetAllButton.Format(ctx), CallbackData: memoryCallback(memoryAskAction, "", 1)}}}
		}
		if !enabled {
			text += "\n\n" + MemoryOffNote.Format(ctx)
		}
		return text, keyboard, nil
	}
	pages := (len(entries) + memoriesPerPage - 1) / memoriesPerPage
	page = min(max(page, 1), pages)
	title := MemoryTitle.Format(ctx)
	if pages > 1 {
		title = memoryPageTitle.Format(ctx, page, pages)
	}
	lines := []string{title}
	if !enabled {
		lines = append(lines, MemoryOffNote.Format(ctx))
	}
	var keyboard InlineKeyboard
	var deletes []InlineButton
	first := (page - 1) * memoriesPerPage
	heading := ""
	for index, entry := range entries[first:min(first+memoriesPerPage, len(entries))] {
		if entry.heading != heading {
			heading = entry.heading
			lines = append(lines, "", heading)
		}
		number := strconv.Itoa(first + index + 1)
		line := number + ". " + entry.text
		if entry.learned {
			line += memoryLearnedMarker.Format(ctx)
		}
		lines = append(lines, line)
		deletes = append(deletes, InlineButton{Text: memoryDeleteButton.Format(ctx, number), CallbackData: memoryCallback(entry.remove, entry.id, page)})
		if len(deletes) == deletesPerRow {
			keyboard, deletes = append(keyboard, deletes), nil
		}
	}
	if len(deletes) > 0 {
		keyboard = append(keyboard, deletes)
	}
	var navigation []InlineButton
	if page > 1 {
		navigation = append(navigation, InlineButton{Text: memoryPreviousButton.Format(ctx), CallbackData: memoryCallback(memoryPageAction, "", page-1)})
	}
	if page < pages {
		navigation = append(navigation, InlineButton{Text: memoryNextButton.Format(ctx), CallbackData: memoryCallback(memoryPageAction, "", page+1)})
	}
	if len(navigation) > 0 {
		keyboard = append(keyboard, navigation)
	}
	keyboard = append(keyboard, []InlineButton{{Text: memoryForgetAllButton.Format(ctx), CallbackData: memoryCallback(memoryAskAction, "", page)}})
	return strings.Join(lines, "\n"), keyboard, nil
}

func renderMemoryConfirmation(ctx context.Context, principalID string, controller MemoryController, page int) (string, InlineKeyboard, error) {
	entries, err := memoryItems(ctx, principalID, controller)
	if err != nil {
		return "", nil, err
	}
	question := memoryForgetAllQuestion.Format(ctx, len(entries))
	if len(entries) == 0 {
		notes, err := controller.HasDailyNotes(ctx, principalID)
		if err != nil {
			return "", nil, err
		}
		if !notes {
			return renderMemory(ctx, principalID, controller, page)
		}
		question = memoryForgetNotesQuestion.Format(ctx)
	}
	return question,
		InlineKeyboard{{
			{Text: memoryForgetAllYes.Format(ctx), CallbackData: memoryCallback(memoryClearAction, "", page)},
			{Text: locale.Cancel.Format(ctx), CallbackData: memoryCallback(memoryBackAction, "", page)},
		}}, nil
}

type memoryPress struct {
	action string
	id     string
	page   int
}

// memoryCallback is mem:<action>:<page> for every action but a delete, which is
// mem:del:<entry id>:<page>, or mem:pdel:<procedure id>:<page> for a procedure.
func memoryCallback(action, id string, page int) string {
	if id == "" {
		return memoryCallbackPrefix + ":" + action + ":" + strconv.Itoa(page)
	}
	return memoryCallbackPrefix + ":" + action + ":" + id + ":" + strconv.Itoa(page)
}

// parseMemoryCallback accepts only the fixed vocabulary, so a stale or forged button does nothing
// beyond refreshing the list.
func parseMemoryCallback(data string) (memoryPress, bool) {
	if len(data) > maximumCallbackDataBytes {
		return memoryPress{}, false
	}
	parts := strings.Split(data, ":")
	if len(parts) < 3 || parts[0] != memoryCallbackPrefix {
		return memoryPress{}, false
	}
	press := memoryPress{action: parts[1]}
	switch press.action {
	case memoryDeleteAction, procedureDeleteAction:
		if len(parts) != 4 || parts[2] == "" {
			return memoryPress{}, false
		}
		press.id = parts[2]
	case memoryPageAction, memoryAskAction, memoryClearAction, memoryBackAction:
		if len(parts) != 3 {
			return memoryPress{}, false
		}
	default:
		return memoryPress{}, false
	}
	page, err := strconv.Atoi(parts[len(parts)-1])
	if err != nil {
		return memoryPress{}, false
	}
	press.page = page
	return press, true
}

// processMemoryPress acts on the principal's own entries and refreshes the /memory message from
// current state, so a button on an outdated list cannot touch anything but the principal's entry.
func (s *Service) processMemoryPress(ctx context.Context, callback *CallbackQuery, principalID string, press memoryPress) (processingResult, string, error) {
	result := processingResult{event: "telegram.callback.handled", principalID: principalID, command: "memory." + press.action}
	chatID, messageID := callback.Message.Chat.ID, callback.Message.MessageID
	var followUp string
	var err error
	switch press.action {
	case memoryDeleteAction:
		var removed bool
		if removed, err = s.memory.Remove(ctx, principalID, press.id); err == nil && !removed {
			followUp = MemoryGoneReply.Format(ctx)
		}
	case procedureDeleteAction:
		var removed bool
		if removed, err = s.memory.RemoveProcedure(ctx, principalID, press.id); err == nil && !removed {
			followUp = MemoryGoneReply.Format(ctx)
		}
	case memoryClearAction:
		if _, err = s.memory.Clear(ctx, principalID); err == nil {
			followUp = MemoryClearedNote.Format(ctx)
		}
	}
	if err != nil {
		return processingResult{}, "memory_action", err
	}

	render := renderMemory
	if press.action == memoryAskAction {
		render = renderMemoryConfirmation
	}
	text, keyboard, err := render(ctx, principalID, s.memory, press.page)
	if err != nil {
		return processingResult{}, "render_memory", err
	}
	err = s.client.EditKeyboard(ctx, chatID, messageID, text, keyboard)
	if err != nil && isPermanentAPIError(err) {
		err = s.client.SendKeyboard(ctx, chatID, 0, text, keyboard)
	}
	if err == nil && followUp != "" {
		err = s.client.SendReply(ctx, chatID, 0, followUp)
	}
	if err != nil {
		if isPermanentAPIError(err) {
			result.event, result.reason, result.err = "telegram.callback.undeliverable", "send_rejected", err
			return result, "", nil
		}
		return processingResult{}, "send_message", err
	}
	return result, "", nil
}
