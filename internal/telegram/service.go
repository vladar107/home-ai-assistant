package telegram

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/vladar107/home-ai-assistant/internal/approval"
	"github.com/vladar107/home-ai-assistant/internal/attachment"
	"github.com/vladar107/home-ai-assistant/internal/connection"
	"github.com/vladar107/home-ai-assistant/internal/connectors/nas"
	"github.com/vladar107/home-ai-assistant/internal/connectors/notion"
	"github.com/vladar107/home-ai-assistant/internal/conversation"
	"github.com/vladar107/home-ai-assistant/internal/identity"
	"github.com/vladar107/home-ai-assistant/internal/locale"
	"github.com/vladar107/home-ai-assistant/internal/prompt"
	"github.com/vladar107/home-ai-assistant/internal/thread"
	"github.com/vladar107/home-ai-assistant/internal/turn"
	oteltrace "go.opentelemetry.io/otel/trace"
)

const (
	initialRetryBackoff  = time.Second
	maximumRetryBackoff  = 30 * time.Second
	maximumUsernameRunes = 64
	maximumDisplayRunes  = 200
)

type botAPI interface {
	GetMe(context.Context) (Bot, error)
	GetUpdates(context.Context, int64) ([]Update, error)
	SendReply(context.Context, int64, int64, string) error
	SendPlainReply(context.Context, int64, int64, string) error
	GetFile(context.Context, string) (FileReference, error)
	DownloadFile(context.Context, string, int64) ([]byte, error)
	SendKeyboard(context.Context, int64, int64, string, InlineKeyboard) error
	EditKeyboard(context.Context, int64, int64, string, InlineKeyboard) error
	EditText(context.Context, int64, int64, approval.Shown) error
	EditProposal(context.Context, int64, int64, approval.Shown, approval.Buttons) error
	DeleteMessage(context.Context, int64, int64) error
	AnswerCallback(context.Context, string, string) error
	AnswerWidgetQuery(context.Context, string, string) error
	SetMyCommands(context.Context, CommandScope, []BotCommand) error
	DeleteMyCommands(context.Context, CommandScope) error
	CreateForumTopic(context.Context, int64, string) (int64, error)
	DeleteForumTopic(context.Context, int64, int64) error
	ForwardMessages(context.Context, int64, []int64) error
	SendInTab(context.Context, int64, string) error
	EditForumTopic(context.Context, int64, int64, string, string) error
	GetForumTopicIconStickers(context.Context) ([]TopicIcon, error)
	SendPlainInTab(context.Context, int64, string) (int64, error)
	PinChatMessage(context.Context, int64, int64) error
	editPlainCard(ctx context.Context, chatID, messageID int64, text string, keyboard InlineKeyboard) error
	topicsOn(context.Context) (bool, error)
	topicsEnabled() bool
}

type ConversationController interface {
	Enqueue(context.Context, conversation.EnqueueInput) error
	Cancel(context.Context, conversation.Lane) (bool, error)
	// CancelAll stops the turns of every tab of the principal.
	CancelAll(context.Context, string) (bool, error)
	// StopDraft cancels the lane's running turn when draftID is the one it shows and reports whether
	// it did.
	StopDraft(ctx context.Context, lane conversation.Lane, draftID int64) (bool, error)
	NewSession(context.Context, conversation.Lane) (bool, error)
	// CloseLane ends the conversation of a tab that was closed or is gone.
	CloseLane(ctx context.Context, lane conversation.Lane, reason string) (bool, error)
	// CloseTabs ends the conversation of every tab, for a bot whose tabs are off, and returns the
	// lanes and sessions it closed.
	CloseTabs(ctx context.Context) ([]conversation.ClosedLane, error)
	Sessions(context.Context, conversation.Lane) ([]conversation.SessionSummary, error)
	Resume(context.Context, conversation.Lane, string) (conversation.ResumeResult, error)
	// SessionMessages returns the Telegram messages of one of the principal's conversations, oldest
	// first.
	SessionMessages(ctx context.Context, principalID, sessionID string) ([]int64, error)
	// React records a reaction to one of the principal's replies and starts a reconsider turn for a
	// first 👎.
	React(context.Context, conversation.ReactionInput) (conversation.ReactionResult, error)
}

// TabNamer chooses a tab's name and one of icons from a conversation's first exchange, on the
// principal's own subscription.
type TabNamer interface {
	NameTab(ctx context.Context, principalID, message, reply string, icons []string) (turn.TabName, error)
}

// ConnectionController is implemented by the model connection service, for the model settings
// section.
type ConnectionController interface {
	Connect(context.Context, string, int64) (connection.Ceremony, error)
	Status(context.Context, string) (connection.Status, error)
	Disconnect(context.Context, string) (bool, error)
}

// SwitchController is one integration's per-principal switch, implemented by integration.Toggle,
// for its on/off page in /settings.
type SwitchController interface {
	Enabled(context.Context, string) (bool, error)
	SetEnabled(context.Context, string, bool) error
}

// NotionController is implemented by the Notion connector, for the Notion settings section.
type NotionController interface {
	Status(context.Context, string) (notion.Status, error)
	Connect(context.Context, string, string) (notion.Status, error)
	Disconnect(context.Context, string) (bool, error)
	SetWrites(context.Context, string, bool) (notion.Status, error)
	BeginIntake(string)
	ConsumeIntake(string) bool
	ChatConnectEnabled() bool
}

// NASController is implemented by the NAS connector, for the NAS settings section.
type NASController interface {
	Status(context.Context, string) (nas.Status, error)
	SetWrites(context.Context, string, bool) (nas.Status, error)
}

// ApprovalController resolves Confirm and Reject presses on proposal messages; nil ignores them.
type ApprovalController interface {
	// Press resolves a Confirm or Reject press; a press on another principal's proposal is not owned.
	Press(ctx context.Context, principalID, action, approvalID string) (approval.Pressed, error)
	// Preview starts previews of a bundle's items, posted under its proposal message; the trigger
	// names the press so a retried update starts nothing new.
	Preview(ctx context.Context, principalID, approvalID, trigger string, chatID, messageID int64) (approval.PreviewPressed, error)
	// Undo reverses a direct action; a press on another principal's action is not owned.
	Undo(ctx context.Context, principalID, recordID string) (approval.Undid, error)
	// ProposalPlace returns where a proposal is shown, and whether it is the principal's, for a
	// widget tap, which names no tab and whose message is not proof of where the proposal is.
	ProposalPlace(ctx context.Context, principalID, approvalID string) (approval.ProposalPlace, bool, error)
	// DeferContinuation keeps a continuation until the tab's in-flight turn is delivered.
	DeferContinuation(principalID string, threadID int64, continuation func(context.Context))
	// PressKept resolves a Confirm that names which changes are kept, by position.
	PressKept(ctx context.Context, principalID, approvalID string, keep []bool) (approval.Pressed, error)
	// KeepIsCurrent reports whether such a Confirm still matches the proposal, without acting.
	KeepIsCurrent(ctx context.Context, principalID, approvalID string, keep []bool) (bool, error)
	// ChangeSummary returns the whole summary of one change of the principal's proposal.
	ChangeSummary(ctx context.Context, principalID, approvalID string, number int) (string, bool, error)
}

type identityResolver interface {
	Observe(context.Context, identity.TelegramUser) error
	Authorize(context.Context, int64) (identity.Authorization, error)
}

type cursorStore interface {
	// LoadTelegramCursor returns the last update the bot committed, and whether it committed one.
	LoadTelegramCursor(context.Context, int64) (int64, bool, error)
	AdvanceTelegramCursor(context.Context, int64, int64) error
}

type Service struct {
	client       botAPI
	identities   identityResolver
	cursors      cursorStore
	conversation ConversationController
	attachments  *attachment.Service
	mediaQuiet   time.Duration
	approvals    ApprovalController
	schedules    ScheduleController
	locations    LocationController
	memory       MemoryController
	collections  CollectionController
	projects     ProjectController
	tasks        TaskController
	watches      WatchController
	trips        TripController
	parcels      *ParcelTaps
	looseEnds    LooseEndController
	research     ResearchFeedback
	routes       RouteController
	why          WhyController
	exports      ExportController
	transcriber  Transcriber
	model        *ModelCommand
	languages    locale.Preferences
	chats        activeChats
	tabs         *Tabs
	sections     []Section
	interceptors []messageInterceptor
	logger       *slog.Logger
	telemetry    Telemetry

	// conversations gives an update the language of its tab's conversation over languages.
	conversations locale.Conversations

	// freshTabs holds the tabs the user just opened, with when, until their first message.
	freshTabs sync.Map

	// longReads holds, by approval ID and change number, when the whole text of a change too long
	// for a widget's answer was sent as a reply.
	longReads sync.Map

	mu     sync.Mutex
	cancel context.CancelFunc
	done   <-chan struct{}
	ready  atomic.Bool
}

// Dependencies is everything the Telegram service uses. Client, Identities, Cursors, and Logger are
// required; a nil Telemetry records nothing, and any other nil field leaves its feature out.
type Dependencies struct {
	Client     botAPI
	Identities identityResolver
	Cursors    cursorStore
	Logger     *slog.Logger
	Telemetry  Telemetry

	// Tabs holds the tab registry, the feed and trip tabs, and tab naming; without it tabs are not
	// recorded or named and every refused tab is taken for gone.
	Tabs         *Tabs
	Conversation ConversationController
	// Attachments keeps photos and files; nil refuses them instead of downloading them.
	Attachments *attachment.Service
	// MediaQuiet is how long to wait after a photo or a file for the next one of the same turn; zero
	// uses the default.
	MediaQuiet  time.Duration
	Approvals   ApprovalController
	Schedules   ScheduleController
	Locations   LocationController
	Memory      MemoryController
	Collections CollectionController
	Projects    ProjectController
	Tasks       TaskController
	Watches     WatchController
	Trips       TripController
	Routes      RouteController
	// Parcels answers the Stop tracking taps of parcel cards; nil leaves them unanswered.
	Parcels *ParcelTaps
	// LooseEnds answers the buttons of loose end nudges; nil leaves them unanswered.
	LooseEnds LooseEndController
	// Research keeps reactions to the Research run's messages; nil leaves them ignored.
	Research ResearchFeedback
	// Why answers /why, and a short "how do you know?" in reply to one of the bot's messages.
	Why WhyController
	// Exports answers /export and /restore.
	Exports     ExportController
	Transcriber Transcriber
	// Model enables /model; it also needs Conversation.
	Model *ModelCommand

	// Languages keeps each user's interface language and adds the Language page to /settings;
	// without it everyone has English. Chats finds the chat whose menu a language change sets.
	Languages locale.Preferences
	Chats     activeChats
	// Conversations gives an update the language of its tab's conversation, when it holds one,
	// instead of the interface language.
	Conversations locale.Conversations

	// Sections are the /settings pages, in any order: settingsGroups places the pages, sectionOrder
	// their app_help topics, and privacyOrder their /privacy lines.
	Sections []Section
}

func NewService(deps Dependencies) (*Service, error) {
	if deps.Client == nil {
		return nil, fmt.Errorf("Telegram client is required")
	}
	if deps.Identities == nil {
		return nil, fmt.Errorf("Telegram identity service is required")
	}
	if deps.Cursors == nil {
		return nil, fmt.Errorf("Telegram cursor store is required")
	}
	if deps.Logger == nil {
		return nil, fmt.Errorf("Telegram logger is required")
	}
	var language *languageSection
	if deps.Languages != nil {
		language = &languageSection{}
	}
	sections := withLanguageSection(deps.Sections, language)
	if err := validateSections(sections); err != nil {
		return nil, err
	}

	service := &Service{
		client:       deps.Client,
		identities:   deps.Identities,
		cursors:      deps.Cursors,
		conversation: deps.Conversation,
		attachments:  deps.Attachments,
		mediaQuiet:   cmp.Or(deps.MediaQuiet, defaultMediaQuiet),
		approvals:    deps.Approvals,
		schedules:    deps.Schedules,
		locations:    deps.Locations,
		memory:       deps.Memory,
		collections:  deps.Collections,
		projects:     deps.Projects,
		tasks:        deps.Tasks,
		watches:      deps.Watches,
		trips:        deps.Trips,
		parcels:      deps.Parcels,
		looseEnds:    deps.LooseEnds,
		research:     deps.Research,
		routes:       deps.Routes,
		why:          deps.Why,
		exports:      deps.Exports,
		transcriber:  deps.Transcriber,
		model:        deps.Model,
		languages:    deps.Languages,
		chats:        deps.Chats,
		tabs:         cmp.Or(deps.Tabs, NewTabs(deps.Client, nil, nil, nil, nil, nil, deps.Logger, deps.Telemetry)),
		sections:     inSectionOrder(sections),
		logger:       deps.Logger,
		telemetry:    telemetryOrNoop(deps.Telemetry),

		conversations: deps.Conversations,
	}
	if language != nil {
		language.service = service
	}
	// The card guard runs first, so a card number never reaches an intake either.
	cards := &cardGuard{}
	service.interceptors = []messageInterceptor{cards}
	for _, section := range service.sections {
		if interceptor, ok := section.(messageInterceptor); ok {
			service.interceptors = append(service.interceptors, interceptor)
		}
	}
	cards.others = service.interceptors[1:]
	return service, nil
}

func inSectionOrder(sections []Section) []Section {
	ordered := slices.Clone(sections)
	slices.SortStableFunc(ordered, func(left, right Section) int {
		return slices.Index(sectionOrder, left.prefix()) - slices.Index(sectionOrder, right.prefix())
	})
	return ordered
}

// validateSections refuses a page /settings could not place or reach, and a /privacy line without
// a place, so a new section cannot silently go missing.
func validateSections(sections []Section) error {
	seen := make(map[string]bool, len(sections))
	for _, section := range sections {
		if section == nil {
			return fmt.Errorf("Telegram settings section is nil")
		}
		prefix := section.prefix()
		if seen[prefix] {
			return fmt.Errorf("Telegram settings section %q is duplicated", prefix)
		}
		seen[prefix] = true
		if !slices.ContainsFunc(settingsGroups, func(group settingsGroup) bool { return slices.Contains(group.members, prefix) }) {
			return fmt.Errorf("Telegram settings section %q is in no settings group", prefix)
		}
		if !slices.Contains(sectionOrder, prefix) {
			return fmt.Errorf("Telegram settings section %q has no place in the section order", prefix)
		}
		if _, private := section.(privacySection); private && !slices.Contains(privacyOrder, prefix) {
			return fmt.Errorf("Telegram settings section %q has privacy lines without a place in /privacy", prefix)
		}
	}
	return nil
}

func (s *Service) botCommands(language locale.Language) []BotCommand {
	conversationEnabled := s.conversation != nil
	modelEnabled := conversationEnabled && s.model != nil
	return menuCommands(language, []menuCommand{
		{"cancel", locale.T("Stop the current response", "Остановить текущий ответ"), conversationEnabled},
		{"close", locale.T("Close this tab", "Закрыть эту вкладку"), conversationEnabled && s.tabs.enabled()},
		{"collections", locale.T("Show and delete the lists I keep for you", "Показать и удалить списки, которые я веду для тебя"), s.collections != nil},
		{"export", locale.T("Get a file with what you set up and keep here", "Получить файл с тем, что настроено и хранится здесь"), s.exports != nil},
		{"jobs", locale.T("Show and manage your reminders and scheduled jobs", "Показать и изменить твои напоминания и задания по расписанию"), s.schedules != nil},
		{"memory", locale.T("Show and delete what I remember about you", "Показать и удалить то, что я о тебе помню"), s.memory != nil},
		{"model", ModelCommandDescription, modelEnabled},
		{"new", locale.T("Start a fresh conversation", "Начать новый разговор"), conversationEnabled},
		{"projects", locale.T("Show your projects and what is left in each", "Показать твои проекты и что осталось в каждом"), s.projects != nil},
		{"restore", locale.T("Restore what is missing from an export file", "Восстановить недостающее из файла экспорта"), s.exports != nil},
		{"sessions", locale.T("Return to a recent conversation", "Вернуться к недавнему разговору"), conversationEnabled},
		{"settings", locale.T("Show and change your settings", "Показать и изменить настройки"), len(s.sections) > 0},
		{"usage", locale.T("Show your ChatGPT subscription usage", "Показать использование твоей подписки ChatGPT"), modelEnabled && s.model.Usage != nil},
		{"tasks", locale.T("Show and cancel your background tasks", "Показать и отменить твои фоновые задачи"), s.tasks != nil},
		{"why", locale.T("Reply with it to one of my messages to see what it was based on", "Ответь этой командой на моё сообщение, чтобы увидеть, на чём оно основано"), s.why != nil},
	})
}

func (s *Service) Start(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.done != nil {
		return fmt.Errorf("Telegram service is already running")
	}

	bot, err := s.client.GetMe(ctx)
	if err != nil {
		return fmt.Errorf("validate Telegram bot credentials: %w", err)
	}
	if bot.ID <= 0 || bot.Username == "" || bot.Username != strings.TrimSpace(bot.Username) {
		return fmt.Errorf("Telegram getMe returned an invalid bot identity")
	}
	if bot.HasTopicsEnabled {
		s.tabs.refreshTopicIcons(ctx)
	} else {
		s.leaveTabs(ctx)
	}

	commands := s.botCommands(locale.English)
	// Private chats resolve the all-private-chats scope before the default one, so a stale list there would hide the default registration.
	for _, scope := range []CommandScope{{}, CommandScopeAllPrivateChats} {
		if err := s.client.SetMyCommands(ctx, scope, commands); err != nil {
			s.telemetry.ContextLogger(ctx, s.logger).WarnContext(ctx, "telegram.commands.register_failed", "scope", cmp.Or(scope.Type, "default"), "error", err)
		}
	}
	s.registerChosenMenus(ctx)

	loadCursorCtx, endLoadCursor := s.telemetry.StartStore(ctx, "telegram_cursor_load")
	committed, found, err := s.cursors.LoadTelegramCursor(loadCursorCtx, bot.ID)
	endLoadCursor(err)
	if err != nil {
		return fmt.Errorf("load Telegram polling cursor: %w", err)
	}
	lastCommittedUpdateID := int64(-1)
	if found {
		if committed == math.MaxInt64 {
			return fmt.Errorf("Telegram polling cursor cannot advance")
		}
		lastCommittedUpdateID = committed
	}

	pollerCtx := oteltrace.ContextWithSpanContext(ctx, oteltrace.SpanContext{})
	runCtx, cancel := context.WithCancel(pollerCtx)
	done := make(chan struct{})
	s.cancel = cancel
	s.done = done
	s.ready.Store(true)

	go s.run(runCtx, done, bot, lastCommittedUpdateID)
	return nil
}

// leaveTabs closes the conversations still active in a tab, for a bot whose tabs are off, so the main
// view is the one place they are resumed. It runs at every start with tabs off and finds nothing once
// nothing is left in a tab. A failure is logged and left to the next start.
func (s *Service) leaveTabs(ctx context.Context) {
	if s.conversation == nil {
		return
	}
	logger := s.telemetry.ContextLogger(ctx, s.logger)
	closed, err := s.conversation.CloseTabs(ctx)
	if err != nil {
		logger.WarnContext(ctx, "telegram.tab.leave_failed", "error", err)
	}
	for _, lane := range closed {
		logger.InfoContext(ctx, "telegram.tab.left", "principal_id", lane.Lane.PrincipalID, "thread_id", lane.Lane.ThreadID, "session_id", lane.SessionID)
	}
}

func (s *Service) Ready(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !s.ready.Load() {
		return fmt.Errorf("Telegram poller is not ready")
	}
	return nil
}

func (s *Service) Shutdown(ctx context.Context) error {
	s.ready.Store(false)

	s.mu.Lock()
	cancel := s.cancel
	done := s.done
	s.mu.Unlock()

	if done == nil {
		return nil
	}
	cancel()

	select {
	case <-done:
		s.mu.Lock()
		if s.done == done {
			s.cancel = nil
			s.done = nil
		}
		s.mu.Unlock()
		return nil
	case <-ctx.Done():
		return fmt.Errorf("shutdown Telegram poller: %w", ctx.Err())
	}
}

func (s *Service) run(ctx context.Context, done chan<- struct{}, bot Bot, lastCommittedUpdateID int64) {
	defer close(done)
	defer s.ready.Store(false)

	s.logger.Info("telegram.poller.started")
	defer s.logger.Info("telegram.poller.stopped")

	offset := lastCommittedUpdateID + 1
	backoff := initialRetryBackoff
	var retryCap int64
	for {
		updates, err := s.client.GetUpdates(ctx, offset)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			s.retry(ctx, "get_updates", err, backoff)
			if !waitForRetry(ctx, backoff) {
				return
			}
			backoff = nextRetryBackoff(backoff)
			continue
		}

		updates = s.settleMedia(ctx, offset, updates)

		var nextOffset int64
		var failureReason string
		var failureErr error
		nextOffset, retryCap, failureReason, failureErr = s.processBatch(ctx, bot, updates, lastCommittedUpdateID, retryCap)
		if nextOffset > offset {
			offset = nextOffset
			lastCommittedUpdateID = nextOffset - 1
		}
		if failureReason != "" {
			if ctx.Err() != nil {
				return
			}
			s.retry(ctx, failureReason, failureErr, backoff)
			if !waitForRetry(ctx, backoff) {
				return
			}
			backoff = nextRetryBackoff(backoff)
			continue
		}

		backoff = initialRetryBackoff
		s.ready.Store(true)
	}
}

// processBatch handles a batch in update order. Plain text messages that follow each other from
// one user in one tab are merged into one update, so they get one turn, and so are photos and
// files. retryCap is the newest update ID whose merged run was processed but whose cursor advance failed; a retry must not grow
// that run, because the store deduplicates on the last update ID alone and a grown run would be a
// new request for messages already answered.
func (s *Service) processBatch(ctx context.Context, bot Bot, updates []Update, lastCommittedUpdateID, retryCap int64) (int64, int64, string, error) {
	slices.SortStableFunc(updates, func(left, right Update) int {
		switch {
		case left.UpdateID < right.UpdateID:
			return -1
		case left.UpdateID > right.UpdateID:
			return 1
		default:
			return 0
		}
	})

	nextOffset := lastCommittedUpdateID + 1
	for index := 0; index < len(updates); {
		original := updates[index]
		if original.UpdateID < 0 || original.UpdateID == math.MaxInt64 {
			_, endUpdate := s.telemetry.StartTelegramUpdate(ctx)
			err := errors.New("Telegram update has an invalid update ID")
			endUpdate("failed", "invalid_update", "", err)
			return nextOffset, retryCap, "invalid_update", err
		}
		if original.UpdateID <= lastCommittedUpdateID {
			index++
			continue
		}

		members, consumed := s.mergeRun(ctx, updates[index:], retryCap)
		index += consumed
		update := original
		if len(members) > 1 {
			update = mergeUpdates(members)
		}

		updateCtx, endUpdate := s.telemetry.StartTelegramUpdate(ctx)
		result, failureReason, failureErr := s.processUpdate(updateCtx, bot, update)
		if failureReason != "" {
			endUpdate("failed", failureReason, "", failureErr)
			return nextOffset, retryCap, failureReason, failureErr
		}

		// A successful send is completed before its cursor commit so an ambiguous
		// delivery is retried instead of silently losing the reply.
		advanceCtx, endAdvance := s.telemetry.StartStore(updateCtx, "telegram_cursor_advance")
		err := s.cursors.AdvanceTelegramCursor(advanceCtx, bot.ID, update.UpdateID)
		endAdvance(err)
		if err != nil {
			endUpdate("failed", "advance_cursor", result.command, err)
			return nextOffset, update.UpdateID, "advance_cursor", err
		}

		lastCommittedUpdateID = update.UpdateID
		nextOffset = update.UpdateID + 1
		outcome := "handled"
		switch result.event {
		case "telegram.update.ignored":
			outcome = "ignored"
		case "telegram.command.undeliverable", "telegram.callback.undeliverable":
			outcome = "undeliverable"
		}
		endUpdate(outcome, result.reason, result.command, result.err)
		s.logResult(updateCtx, result)
		if len(members) > 1 {
			for range members[:len(members)-1] {
				_, endAbsorbed := s.telemetry.StartTelegramUpdate(ctx)
				endAbsorbed(outcome, "merged", "", nil)
			}
			s.telemetry.ContextLogger(updateCtx, s.logger).InfoContext(updateCtx, "telegram.burst.merged", "messages", len(members))
		}
	}

	return nextOffset, retryCap, "", nil
}

// mergeRun returns the run of mergeable updates that starts at pending[0], and how many updates of
// pending it consumed, counting duplicates of an update ID inside the run. A run of one is a
// single update handled as before. A run holds only texts or only photos and files. A guarded text
// or caption stands alone, because a secret guard only recognizes a token sent as the whole
// message, and so does every one of a sender an intake is waiting for, so the intake is offered
// each as it was sent.
func (s *Service) mergeRun(ctx context.Context, pending []Update, retryCap int64) ([]Update, int) {
	first := pending[0]
	joins := mergeable
	if joinsMedia(first) {
		joins = joinsMedia
	} else if !mergeable(first) {
		return pending[:1], 1
	}
	members := []Update{first}
	runes := utf8.RuneCountInString(messageBody(first.Message))
	size := mediaBytes(first.Message)
	principalID := ""
	consumed := 1
	for ; consumed < len(pending); consumed++ {
		candidate := pending[consumed]
		last := members[len(members)-1]
		if candidate.UpdateID == last.UpdateID {
			continue
		}
		if !joins(candidate) || last.UpdateID <= retryCap && candidate.UpdateID > retryCap {
			break
		}
		message := candidate.Message
		if message.From.ID != first.Message.From.ID || message.Chat.ID != first.Message.Chat.ID ||
			message.MessageThreadID != first.Message.MessageThreadID || message.Forwarded() != first.Message.Forwarded() {
			break
		}
		// Every message of an album sent as a reply names the same target.
		if target := repliedTo(message); target != 0 && (!joinsMedia(first) || target != repliedTo(first.Message)) {
			break
		}
		runes += len("\n\n") + utf8.RuneCountInString(messageBody(message))
		size += mediaBytes(message)
		if runes > conversation.MaximumMessageRunes || size > maximumRunBytes {
			break
		}
		if principalID == "" {
			principalID = s.mergingPrincipal(ctx, first.Message.From)
			if principalID == "" || s.standsAlone(ctx, principalID, first.Message) {
				return pending[:1], 1
			}
		}
		if s.standsAlone(ctx, principalID, message) {
			break
		}
		members = append(members, candidate)
	}
	return members, consumed
}

// standsAlone reports whether an intake is waiting for the message's text or caption, or a secret
// guard claims it. A photo or a file without a caption has nothing for either.
func (s *Service) standsAlone(ctx context.Context, principalID string, message *Message) bool {
	body := messageBody(message)
	return body != "" && (s.awaitsMessage(principalID) || s.guardSecrets(ctx, principalID, body).handled)
}

// messageBody is what the sender wrote: the text, or the caption of a photo or a file.
func messageBody(message *Message) string {
	return cmp.Or(message.Text, message.Caption)
}

// mergingPrincipal is the authorized principal of a burst's sender, or "" when there is none or it
// cannot be told, so the burst is not merged and each message is handled on its own.
func (s *Service) mergingPrincipal(ctx context.Context, from *User) string {
	authorization, err := s.identities.Authorize(ctx, from.ID)
	if err != nil || !authorization.Authorized() {
		return ""
	}
	return authorization.Principal.ID
}

// awaitsMessage reports whether an intake is waiting for the principal's next message.
func (s *Service) awaitsMessage(principalID string) bool {
	for _, interceptor := range s.interceptors {
		if intake, ok := interceptor.(intakeSection); ok && intake.awaiting(principalID) {
			return true
		}
	}
	return false
}

// yieldOtherIntakes ends every other intake waiting for the principal's message once a press opened
// section's intake, so the next message goes to the newest press.
func (s *Service) yieldOtherIntakes(section Section, principalID string) {
	if !waitsFor(section, principalID) {
		return
	}
	for _, other := range s.sections {
		if other.prefix() != section.prefix() && waitsFor(other, principalID) {
			other.(intakeSection).yield(principalID)
		}
	}
}

// endIntakesOnCommand ends the intakes that keep waiting after a refused message once the principal
// sends a command.
func (s *Service) endIntakesOnCommand(principalID string) {
	for _, interceptor := range s.interceptors {
		if intake, ok := interceptor.(commandEndedIntake); ok {
			intake.endOnCommand(principalID)
		}
	}
}

// refuseVoice is the refusal of the first intake that will not take a voice message while it
// waits for the principal's text.
func (s *Service) refuseVoice(ctx context.Context, principalID string) (interception, bool) {
	for _, interceptor := range s.interceptors {
		if refusing, ok := interceptor.(voiceRefusingIntake); ok {
			if result, refused := refusing.refuseVoice(ctx, principalID); refused {
				return result, true
			}
		}
	}
	return interception{}, false
}

// yieldForeignSecrets ends a waiting intake that does not claim the text when a guard recognises
// it, so one service's secret is never taken, and sent out, as another's key; the guard then
// handles it as it would without the intake.
func (s *Service) yieldForeignSecrets(ctx context.Context, principalID, text string) {
	for _, interceptor := range s.interceptors {
		intake, ok := interceptor.(intakeSection)
		if ok && intake.awaiting(principalID) && !intake.claims(principalID, text) && s.guardSecrets(ctx, principalID, text).handled {
			intake.yield(principalID)
		}
	}
}

// mergeable reports whether an update is plain text that may share a turn with its neighbours.
// It is an allow-list: anything with another meaning, such as a command, media or a forward, does
// not join a run of texts.
func mergeable(update Update) bool {
	if !newPrivateMessage(update) {
		return false
	}
	message := update.Message
	if strings.TrimSpace(message.Text) == "" || message.Caption != "" ||
		len(message.Photo) > 0 || message.Document != nil || message.Location != nil || message.Venue != nil ||
		message.Voice != nil || message.Audio != nil || message.Video != nil || message.VideoNote != nil ||
		message.Sticker != nil || message.Animation != nil ||
		message.Forwarded() {
		return false
	}
	return !strings.HasPrefix(strings.TrimSpace(message.Text), "/")
}

// newPrivateMessage reports whether an update is a well-formed new message in its sender's own chat.
func newPrivateMessage(update Update) bool {
	message := update.Message
	if update.UpdateID < 0 || update.UpdateID == math.MaxInt64 || message == nil ||
		update.EditedMessage != nil || update.CallbackQuery != nil ||
		update.StoppedMessageGeneration != nil || update.MessageReaction != nil {
		return false
	}
	return message.ForumTopicCreated == nil && message.ForumTopicEdited == nil &&
		validatePrivateMessage(message.From, message.Chat, message.MessageID) == ""
}

// mergeUpdates joins a run into the update of its last message, which carries the first message's
// reply target so the turn resumes where the run began.
func mergeUpdates(members []Update) Update {
	var bodies []string
	messages := make([]*Message, len(members))
	for i, member := range members {
		messages[i] = member.Message
		if body := messageBody(member.Message); body != "" {
			bodies = append(bodies, body)
		}
	}
	merged := *members[len(members)-1].Message
	if joinsMedia(members[0]) {
		merged.Caption = strings.Join(bodies, "\n\n")
		merged.joined = messages
	} else {
		merged.Text = strings.Join(bodies, "\n\n")
	}
	merged.ReplyToMessage = members[0].Message.ReplyToMessage
	return Update{UpdateID: members[len(members)-1].UpdateID, Message: &merged}
}

type processingResult struct {
	event       string
	reason      string
	principalID string
	command     string
	err         error
}

// processUpdate handles one update in the tab it came from, so every reply lands beside it. With
// tabs off every update is in the main view.
func (s *Service) processUpdate(ctx context.Context, bot Bot, update Update) (processingResult, string, error) {
	if bot.HasTopicsEnabled {
		ctx = thread.With(ctx, updateThread(update))
	}
	if update.CallbackQuery != nil {
		return s.processCallback(ctx, bot, update.UpdateID, update.CallbackQuery)
	}
	if update.WidgetQuery != nil {
		return s.processWidgetQuery(ctx, bot, update.UpdateID, update.WidgetQuery)
	}
	if update.StoppedMessageGeneration != nil {
		return s.processDraftStop(ctx, update.StoppedMessageGeneration)
	}
	if update.MessageReaction != nil {
		return s.processReaction(ctx, bot, update.UpdateID, update.MessageReaction)
	}
	if update.EditedMessage != nil {
		return s.processEdit(ctx, update.EditedMessage)
	}
	if update.Message == nil {
		return ignoredResult("non_message"), "", nil
	}

	message := update.Message
	// A topic service message may come from the bot itself, so it is read before the sender check.
	if message.ForumTopicCreated != nil || message.ForumTopicEdited != nil {
		return s.processTopicService(ctx, bot, message)
	}
	if reason := validatePrivateMessage(message.From, message.Chat, message.MessageID); reason != "" {
		return ignoredResult(reason), "", nil
	}
	authorization, reason, failure, err := s.resolvePrincipal(ctx, message.From)
	if err != nil {
		return processingResult{}, failure, err
	}
	if reason != "" {
		return ignoredResult(reason), "", nil
	}
	ctx = s.withLanguage(ctx, authorization.Principal.ID)
	s.tabs.noteTab(ctx, bot, authorization.Principal.ID, message)

	command, isCommand := ParseCommand(message.Text, bot.Username)
	// An export file is sent back with /restore as its caption, the only command read from one.
	if captioned, ok := ParseCommand(message.Caption, bot.Username); !isCommand && ok && captioned == "restore" && message.Document != nil && s.exports != nil {
		command, isCommand = captioned, true
	}
	if isCommand {
		s.endIntakesOnCommand(authorization.Principal.ID)
	}
	if threadID := thread.From(ctx); isCommand && s.openedForCommand(message.Chat.ID, threadID) {
		return s.processMainViewCommand(ctx, bot, message, authorization.Principal.ID, command, threadID)
	}
	s.freshTabs.Delete(chatTab{message.Chat.ID, thread.From(ctx)})
	if isCommand {
		return s.dispatchCommand(ctx, bot, message, authorization.Principal.ID, command)
	}
	if strings.HasPrefix(strings.TrimSpace(message.Text), "/") {
		return ignoredResult("command_for_other_bot"), "", nil
	}

	if message.Location != nil || message.Venue != nil {
		return s.processLocation(ctx, message, authorization.Principal.ID)
	}

	text := cmp.Or(message.Text, message.Caption)
	if message.Text == "" && message.Caption != "" && s.conversation != nil && s.awaitsMessage(authorization.Principal.ID) {
		result, err := s.interceptCaption(ctx, authorization.Principal.ID, message.Caption)
		if err != nil {
			return processingResult{}, "intercept_message", err
		}
		if result.handled {
			return s.finishInterception(ctx, message, authorization.Principal.ID, result)
		}
	}
	transcribed := false
	if item, found := voiceRecording(message); found && s.transcriber != nil && s.conversation != nil {
		if result, refused := s.refuseVoice(ctx, authorization.Principal.ID); refused {
			return s.finishInterception(ctx, message, authorization.Principal.ID, result)
		}
		transcript, reply, reason, err := s.transcribe(ctx, authorization.Principal.ID, item)
		if err != nil {
			return processingResult{}, "transcribe_voice", err
		}
		if reply == "" {
			if result := s.guardSecrets(ctx, authorization.Principal.ID, transcript, message.Caption); result.handled {
				return s.finishInterception(ctx, message, authorization.Principal.ID, result)
			}
			text, reply, reason = voiceTurn(ctx, transcript, message.Caption)
		}
		if reply != "" {
			return s.sendMediaReply(ctx, message, authorization.Principal.ID, reason, reply)
		}
		transcribed = true
	}
	var carried []media
	var unsupported string
	if !transcribed && len(message.joined) == 0 {
		carried, unsupported = classifyMedia(message)
	}
	hasMedia := len(carried) > 0 || len(message.joined) > 0
	if s.conversation == nil || (unsupported == "" && !hasMedia && strings.TrimSpace(text) == "") {
		return processingResult{
			event:       "telegram.update.ignored",
			reason:      "unhandled_text",
			principalID: authorization.Principal.ID,
		}, "", nil
	}
	if unsupported != "" || hasMedia {
		if result := s.guardSecrets(ctx, authorization.Principal.ID, message.Caption); result.handled {
			return s.finishInterception(ctx, message, authorization.Principal.ID, result)
		}
	}
	if unsupported != "" {
		return s.sendMediaReply(ctx, message, authorization.Principal.ID, unsupported, unsupportedMediaReply(ctx, unsupported))
	}

	var attachments []attachment.Incoming
	var skipped string
	if hasMedia {
		messages := message.joined
		if len(messages) == 0 {
			messages = []*Message{message}
		}
		attachments, skipped, err = s.fetchMedia(ctx, messages)
		if err != nil {
			return processingResult{}, "fetch_media", err
		}
		if len(attachments) == 0 {
			return s.sendMediaReply(ctx, message, authorization.Principal.ID, "refused", skipped)
		}
	} else if !transcribed {
		s.yieldForeignSecrets(ctx, authorization.Principal.ID, text)
		for _, interceptor := range s.interceptors {
			result, err := interceptor.intercept(ctx, authorization.Principal.ID, text)
			if err != nil {
				return processingResult{}, "intercept_message", err
			}
			if result.handled {
				return s.finishInterception(ctx, message, authorization.Principal.ID, result)
			}
		}
		if s.why != nil && isProvenanceQuestion(text) {
			result, handled, failure, err := s.processWhy(ctx, message, authorization.Principal.ID, false)
			if handled {
				return result, failure, err
			}
		}
	}

	err = s.conversation.Enqueue(ctx, conversation.EnqueueInput{
		BotUserID:         bot.ID,
		TelegramUpdateID:  update.UpdateID,
		TelegramMessageID: message.MessageID,
		PrincipalID:       authorization.Principal.ID,
		ThreadID:          thread.From(ctx),
		ChatID:            message.Chat.ID,
		Message:           text,
		Attachments:       attachments,
		ReplyToMessageID:  repliedTo(message),
		Forwarded:         message.Forwarded(),
	})
	if errors.Is(err, conversation.ErrBusy) {
		return s.sendCommandReply(ctx, message, authorization.Principal.ID, "busy", conversation.BusyReply.Format(ctx), nil)
	}
	if elsewhere := (*conversation.OpenElsewhereError)(nil); errors.As(err, &elsewhere) {
		return s.sendCommandReply(ctx, message, authorization.Principal.ID, "elsewhere", sessionOpenIn(ctx, elsewhere.ThreadID, elsewhere.TabName), nil)
	}
	// A retry would be refused the same way and hold every later update behind this one.
	if errors.Is(err, conversation.ErrInvalidRequest) {
		s.telemetry.ContextLogger(ctx, s.logger).WarnContext(ctx, "telegram.conversation.refused", "principal_id", authorization.Principal.ID, "error", err)
		return s.sendCommandReply(ctx, message, authorization.Principal.ID, "invalid", InvalidMessageReply.Format(ctx), nil)
	}
	if err != nil {
		return processingResult{}, "enqueue_conversation", err
	}
	if skipped != "" {
		// The turn is already queued, so a failed note is not retried with the update.
		if err := s.client.SendReply(ctx, message.Chat.ID, message.MessageID, skipped); err != nil {
			s.telemetry.ContextLogger(ctx, s.logger).WarnContext(ctx, "telegram.media.skip_note_failed", "principal_id", authorization.Principal.ID, "error", err)
		}
	}
	return processingResult{
		event:       "telegram.conversation.queued",
		principalID: authorization.Principal.ID,
	}, "", nil
}

// guardSecrets runs only the secret guards, for a caption or transcript that cannot be an intake
// reply, so it never consumes a pending intake.
func (s *Service) guardSecrets(ctx context.Context, principalID string, texts ...string) interception {
	for _, text := range texts {
		for _, interceptor := range s.interceptors {
			if result := interceptor.guard(ctx, principalID, text); result.handled {
				return result
			}
		}
	}
	return interception{}
}

// interceptCaption offers a caption to the intakes waiting for the principal's message, as a text
// message would be, so a key sent as a photo's or document's caption is consumed with its message.
func (s *Service) interceptCaption(ctx context.Context, principalID, caption string) (interception, error) {
	s.yieldForeignSecrets(ctx, principalID, caption)
	for _, interceptor := range s.interceptors {
		if intake, ok := interceptor.(intakeSection); !ok || !intake.awaiting(principalID) {
			continue
		}
		result, err := interceptor.intercept(ctx, principalID, caption)
		if err != nil || result.handled {
			return result, err
		}
	}
	return interception{}, nil
}

// processDraftStop cancels the turn whose draft the user stopped. The update names no user, and a
// private chat's ID is its user's ID, so the chat authorizes like a sender would.
func (s *Service) processDraftStop(ctx context.Context, stopped *MessageGenerationStopped) (processingResult, string, error) {
	if stopped.Chat.Type != ChatTypePrivate || stopped.Chat.ID <= 0 || stopped.DraftID == 0 {
		return ignoredResult("non_private_chat"), "", nil
	}
	if s.conversation == nil {
		return ignoredResult("unhandled_stop"), "", nil
	}
	authorizeCtx, endAuthorize := s.telemetry.StartStore(ctx, "identity_authorize")
	authorization, err := s.identities.Authorize(authorizeCtx, stopped.Chat.ID)
	endAuthorize(err)
	if err != nil {
		return processingResult{}, "authorize_identity", err
	}
	if !authorization.Authorized() {
		return ignoredResult(string(authorization.Status)), "", nil
	}
	principalID := authorization.Principal.ID
	ctx = s.withLanguage(ctx, principalID)
	cancelled, err := s.conversation.StopDraft(ctx, laneOf(ctx, principalID), stopped.DraftID)
	if err != nil {
		return processingResult{}, "stop_draft", err
	}
	if !cancelled {
		return processingResult{event: "telegram.draft.stale", principalID: principalID}, "", nil
	}
	result := processingResult{event: "telegram.draft.stopped", principalID: principalID}
	// The turn is already cancelled and a retried update would find its draft gone, so a failed
	// confirmation is only reported.
	if err := s.client.SendReply(ctx, stopped.Chat.ID, 0, CancelledReply.Format(ctx)); err != nil {
		result.event, result.err = "telegram.command.undeliverable", err
	}
	return result, "", nil
}

// processReaction passes a user's reaction in their own private chat on to the conversation, which
// keeps it only for one of the principal's replies, and otherwise to Research, which keeps it only
// for one of its finds. A reaction from a chat identity names no user and is ignored. Only the
// class of the reaction is reported, never what it reacted to.
func (s *Service) processReaction(ctx context.Context, bot Bot, updateID int64, reaction *MessageReactionUpdated) (processingResult, string, error) {
	if reaction.User == nil {
		return ignoredResult("reaction_without_user"), "", nil
	}
	if reason := validatePrivateMessage(reaction.User, reaction.Chat, reaction.MessageID); reason != "" {
		return ignoredResult(reason), "", nil
	}
	emojis, valid := reactionEmojis(reaction.NewReaction)
	if !valid {
		return ignoredResult("malformed_reaction"), "", nil
	}
	authorization, reason, failure, err := s.resolvePrincipal(ctx, reaction.User)
	if err != nil {
		return processingResult{}, failure, err
	}
	if reason != "" {
		return ignoredResult(reason), "", nil
	}
	ctx = s.withLanguage(ctx, authorization.Principal.ID)
	principalID := authorization.Principal.ID
	if s.conversation == nil {
		return processingResult{event: "telegram.update.ignored", reason: "unhandled_reaction", principalID: principalID}, "", nil
	}
	reacted, err := s.conversation.React(ctx, conversation.ReactionInput{
		BotUserID:        bot.ID,
		TelegramUpdateID: updateID,
		PrincipalID:      principalID,
		ChatID:           reaction.Chat.ID,
		MessageID:        reaction.MessageID,
		Emojis:           emojis,
		TabsOff:          !bot.HasTopicsEnabled,
	})
	if err != nil {
		return processingResult{}, "record_reaction", err
	}
	if !reacted.Recorded && s.research != nil {
		class, recorded, err := s.research.React(ctx, principalID, reaction.MessageID, emojis)
		if err != nil {
			return processingResult{}, "record_reaction", err
		}
		reacted.Recorded, reacted.Class = recorded, class
	}
	result := processingResult{event: "telegram.reaction.recorded", reason: reacted.Class, principalID: principalID, command: "reaction"}
	switch {
	case !reacted.Recorded:
		result.event, result.reason = "telegram.update.ignored", "unknown_message"
	case reacted.Class == "":
		result.event, result.reason = "telegram.reaction.removed", ""
	case reacted.Reconsider == conversation.ReconsiderStarted:
		result.event = "telegram.reaction.reconsider_queued"
	case reacted.Reconsider == conversation.ReconsiderBusy:
		result.event = "telegram.reaction.reconsider_skipped"
	}
	return result, "", nil
}

// reactionEmojis lists a reaction's emoji. A custom or paid reaction has none, so it stands as its
// type, which still counts as a reaction.
func reactionEmojis(reactions []ReactionType) ([]string, bool) {
	emojis := make([]string, 0, len(reactions))
	for _, reaction := range reactions {
		emoji := reaction.Emoji
		if reaction.Type != "emoji" {
			emoji = reaction.Type
		}
		if emoji == "" || !utf8.ValidString(emoji) || utf8.RuneCountInString(emoji) > 32 {
			return nil, false
		}
		emojis = append(emojis, emoji)
	}
	return emojis, true
}

// sendMediaReply answers a message carrying something that cannot become a turn, quoting it so
// the user sees which message was refused.
func (s *Service) sendMediaReply(ctx context.Context, message *Message, principalID, reason, reply string) (processingResult, string, error) {
	result := processingResult{event: "telegram.media.refused", reason: reason, principalID: principalID}
	if err := s.client.SendReply(ctx, message.Chat.ID, message.MessageID, reply); err != nil {
		if isPermanentAPIError(err) {
			result.event, result.err = "telegram.command.undeliverable", err
			return result, "", nil
		}
		return processingResult{}, "send_message", err
	}
	return result, "", nil
}

// finishInterception removes the consumed message when the interceptor asked for it and sends the
// reply, with any text it quotes, without replying to the message. A failed deletion is reported to
// the user rather than retried, because the message has already been consumed.
func (s *Service) finishInterception(ctx context.Context, message *Message, principalID string, result interception) (processingResult, string, error) {
	reply := result.reply
	if result.remove {
		if err := s.client.DeleteMessage(ctx, message.Chat.ID, message.MessageID); err != nil {
			s.telemetry.ContextLogger(ctx, s.logger).WarnContext(ctx, "telegram.message.delete_failed", "principal_id", principalID, "reason", result.reason, "error", err)
			reply += " " + DeleteFailedLine.Format(ctx)
		}
	}
	send := s.client.SendReply
	if result.quote != "" {
		reply += "\n\n" + clipUnits(result.quote, messageLimit-utf16Length(reply)-2)
		send = s.client.SendPlainReply
	}
	outcome := processingResult{event: "telegram.message.intercepted", reason: result.reason, principalID: principalID}
	if err := send(ctx, message.Chat.ID, 0, reply); err != nil {
		if isPermanentAPIError(err) {
			outcome.event, outcome.err = "telegram.command.undeliverable", err
			return outcome, "", nil
		}
		return processingResult{}, "send_message", err
	}
	return outcome, "", nil
}

// validatePrivateMessage returns the ignore reason for input that is not a well-formed message
// from a user in their own private chat, or an empty string.
func validatePrivateMessage(from *User, chat Chat, messageID int64) string {
	if !validSender(from) {
		return "malformed_sender"
	}
	if chat.ID == 0 || chat.Type == "" {
		return "malformed_chat"
	}
	if chat.Type != ChatTypePrivate {
		return "non_private_chat"
	}
	if chat.ID <= 0 || chat.ID != from.ID {
		return "malformed_chat"
	}
	if messageID <= 0 {
		return "malformed_message"
	}
	displayName := strings.TrimSpace(strings.Join([]string{from.FirstName, from.LastName}, " "))
	if !validObservedNames(from.Username, displayName) {
		return "malformed_sender"
	}
	return ""
}

// resolvePrincipal authorizes the sender and records the observed identity. It returns an ignore
// reason for an unauthorized sender, or a failure reason with the error for a store problem.
func (s *Service) resolvePrincipal(ctx context.Context, from *User) (identity.Authorization, string, string, error) {
	authorizeCtx, endAuthorize := s.telemetry.StartStore(ctx, "identity_authorize")
	authorization, err := s.identities.Authorize(authorizeCtx, from.ID)
	endAuthorize(err)
	if err != nil {
		return identity.Authorization{}, "", "authorize_identity", err
	}
	if !authorization.Authorized() {
		return identity.Authorization{}, string(authorization.Status), "", nil
	}

	observeCtx, endObserve := s.telemetry.StartStore(ctx, "identity_observe")
	err = s.identities.Observe(observeCtx, identity.TelegramUser{
		ID:          from.ID,
		Username:    from.Username,
		DisplayName: strings.TrimSpace(strings.Join([]string{from.FirstName, from.LastName}, " ")),
	})
	endObserve(err)
	if err != nil {
		return identity.Authorization{}, "", "observe_identity", err
	}
	return authorization, "", "", nil
}

const (
	undoCallbackPrefix = "undo:"
	// removedBacklogCallbackPrefix opened the buttons of /backlog, which plan 0181 removed; a press on
	// an old /backlog message is answered and otherwise ignored.
	removedBacklogCallbackPrefix = "bl:"
)

// processCallback handles a button press on a settings message: the press is answered first, the
// section acts, and the message is refreshed from current state so stale buttons stay harmless.
func (s *Service) processCallback(ctx context.Context, bot Bot, updateID int64, callback *CallbackQuery) (processingResult, string, error) {
	if callback.ID == "" || callback.Message == nil {
		return ignoredResult("malformed_callback"), "", nil
	}
	message := callback.Message
	if reason := validatePrivateMessage(callback.From, message.Chat, message.MessageID); reason != "" {
		return ignoredResult(reason), "", nil
	}
	authorization, reason, failure, err := s.resolvePrincipal(ctx, callback.From)
	if err != nil {
		return processingResult{}, failure, err
	}
	if reason != "" {
		return ignoredResult(reason), "", nil
	}
	ctx = s.withLanguage(ctx, authorization.Principal.ID)
	principalID := authorization.Principal.ID
	chatID := message.Chat.ID

	if action, approvalID, isApproval := approval.ParseCallback(callback.Data); isApproval && action == approval.ActionPreview {
		return s.processPreviewPress(ctx, pressTrigger(bot, updateID), s.callbackPress(callback), principalID, approvalID)
	}
	if recordID, isUndo := approval.ParseUndoCallback(callback.Data); isUndo {
		return s.processUndoPress(ctx, callback, principalID, recordID)
	}
	if strings.HasPrefix(callback.Data, undoCallbackPrefix) || strings.HasPrefix(callback.Data, removedBacklogCallbackPrefix) {
		return s.ignoreUnknownPress(ctx, callback, principalID)
	}
	if _, _, isApproval := approval.ParseCallback(callback.Data); !isApproval && strings.HasPrefix(callback.Data, approvalCallbackPrefix) {
		return s.ignoreUnknownPress(ctx, callback, principalID)
	}
	if err := s.client.AnswerCallback(ctx, callback.ID, ""); err != nil && !isPermanentAPIError(err) {
		return processingResult{}, "answer_callback", err
	}

	if callback.Data == labelCallbackData {
		return processingResult{event: "telegram.callback.handled", principalID: principalID, command: "label"}, "", nil
	}
	if action, approvalID, isApproval := approval.ParseCallback(callback.Data); isApproval {
		return s.processApprovalPress(ctx, bot, updateID, s.callbackPress(callback), principalID, action, approvalID)
	}
	if action, jobID, page, isJob := parseJobCallback(callback.Data); isJob && s.schedules != nil {
		return s.processJobPress(ctx, pressTrigger(bot, updateID), callback, principalID, action, jobID, page)
	}
	if press, isMemory := parseMemoryCallback(callback.Data); isMemory && s.memory != nil {
		return s.processMemoryPress(ctx, callback, principalID, press)
	}
	if press, isCollection := parseCollectionCallback(callback.Data); isCollection && s.collections != nil {
		return s.processCollectionPress(ctx, callback, principalID, press)
	}
	if snooze, jobID, isSnooze := parseReminderCallback(callback.Data); isSnooze && s.schedules != nil {
		return s.processSnoozePress(ctx, callback, principalID, snooze, jobID)
	}
	if action, watchID, isWatch := parseWatchCallback(callback.Data); isWatch && s.watches != nil {
		return s.processWatchPress(ctx, callback, principalID, action, watchID)
	}
	if action, tripID, isTrip := parseTripCallback(callback.Data); isTrip && s.trips != nil {
		return s.processTripPress(ctx, callback, principalID, action, tripID)
	}
	if _, parcelID, isParcel := parseParcelCallback(callback.Data); isParcel && s.parcels != nil {
		return s.processParcelPress(ctx, callback, principalID, parcelID)
	}
	if press, isLooseEnd := parseLooseEndCallback(callback.Data); isLooseEnd && s.looseEnds != nil {
		return s.processLooseEndPress(ctx, callback, principalID, press)
	}
	if action, sessionID, isSession := parseSessionCallback(callback.Data); isSession && s.conversation != nil {
		return s.processSessionPress(ctx, bot, callback, principalID, action, sessionID)
	}
	if action, threadID, isTab := parseTabCallback(callback.Data); isTab && s.conversation != nil && bot.HasTopicsEnabled {
		return s.processTabPress(ctx, callback, principalID, action, threadID)
	}
	if press, isModel := parseModelCallback(callback.Data); isModel && s.conversation != nil && s.model != nil {
		return s.processModelPress(ctx, callback, principalID, press)
	}
	if taskID, isTask := parseTaskCallback(callback.Data); isTask && s.tasks != nil {
		return s.processTaskPress(ctx, callback, principalID, taskID)
	}

	result := processingResult{event: "telegram.callback.handled", principalID: principalID, command: "settings"}
	sections := sectionsFor(s.sections, principalID)
	page, outcome := settingsRootPage, settingsOutcome{}
	if target, isNav := settingsNavFor(callback.Data); isNav {
		page, result.command = target, "settings.nav"
	} else if section, action, known := settingsSectionFor(sections, callback.Data); known {
		page = settingsPageOf(sections, section.prefix())
		opening := !waitsFor(section, principalID)
		outcome, err = section.act(withPressTrigger(ctx, pressTrigger(bot, updateID)), principalID, chatID, action)
		switch {
		case errors.Is(err, errUnknownSettingsAction):
			result.reason = "unknown_action"
		case err != nil:
			return processingResult{}, "settings_action", err
		default:
			if opening {
				s.yieldOtherIntakes(section, principalID)
			}
			if _, isLanguage := section.(*languageSection); isLanguage {
				ctx = s.withLanguage(ctx, principalID)
			}
			if named, ok := section.(verbSection); ok {
				action = named.verb(action)
			}
			result.command = section.prefix() + "." + action
		}
	} else {
		result.reason = "unknown_action"
	}

	text, keyboard, err := renderSettings(ctx, principalID, sections, page, outcome.note)
	if err != nil {
		return processingResult{}, "render_settings", err
	}
	err = s.client.EditKeyboard(ctx, chatID, message.MessageID, text, keyboard)
	if err != nil && isPermanentAPIError(err) {
		// Telegram no longer allows editing an old message; a fresh settings message replaces it.
		err = s.client.SendKeyboard(ctx, chatID, 0, text, keyboard)
	}
	if err == nil && outcome.message != "" {
		if outcome.link.URL != "" {
			err = s.client.SendKeyboard(ctx, chatID, 0, outcome.message, InlineKeyboard{{outcome.link}})
		} else {
			err = s.client.SendReply(ctx, chatID, 0, outcome.message)
		}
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

// processApprovalPress resolves a Confirm or Reject press and replaces the proposal message with
// its outcome; a press on another principal's proposal or without an approval service is ignored.
// A press that ran the actions queues a turn that continues the request from their outcome.
func (s *Service) processApprovalPress(ctx context.Context, bot Bot, updateID int64, tap press, principalID, action, approvalID string) (processingResult, string, error) {
	result := processingResult{event: "telegram.callback.handled", principalID: principalID, command: "approval." + action}
	if s.approvals == nil {
		result.event, result.reason = "telegram.update.ignored", "unknown_action"
		return result, "", nil
	}
	pressed, err := s.approvals.Press(ctx, principalID, action, approvalID)
	if err != nil {
		return processingResult{}, "approval_press", err
	}
	if !pressed.Owned {
		result.event, result.reason = "telegram.update.ignored", "foreign_approval"
		return result, "", nil
	}
	if pressed.Ran {
		s.continueConversation(ctx, bot, updateID, tap, principalID)
	}
	shown := pressed.Shown
	if tap.widget && shown.Widget == approval.NotWidget {
		shown.Widget = approval.ProposalWidget
	}
	err = s.client.EditText(ctx, tap.chatID, tap.messageID, shown)
	if err != nil && isPermanentAPIError(err) {
		err = s.sendReplyChunks(ctx, tap.chatID, 0, shown.Text)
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

// processUndoPress reverses a direct action and answers the press with the outcome; the approval
// service updates the "Done" message itself.
func (s *Service) processUndoPress(ctx context.Context, callback *CallbackQuery, principalID, recordID string) (processingResult, string, error) {
	result := processingResult{event: "telegram.callback.handled", principalID: principalID, command: "approval.undo"}
	var undid approval.Undid
	if s.approvals != nil {
		var err error
		undid, err = s.approvals.Undo(ctx, principalID, recordID)
		if err != nil {
			return processingResult{}, "approval_undo", err
		}
	}
	if err := s.client.AnswerCallback(ctx, callback.ID, undid.Answer); err != nil && !isPermanentAPIError(err) {
		return processingResult{}, "answer_callback", err
	}
	switch {
	case s.approvals == nil:
		result.event, result.reason = "telegram.update.ignored", "unknown_action"
	case !undid.Owned:
		result.event, result.reason = "telegram.update.ignored", "foreign_approval"
	}
	return result, "", nil
}

// ignoreUnknownPress answers a press whose data no handler accepts without touching the message.
func (s *Service) ignoreUnknownPress(ctx context.Context, callback *CallbackQuery, principalID string) (processingResult, string, error) {
	if err := s.client.AnswerCallback(ctx, callback.ID, ""); err != nil && !isPermanentAPIError(err) {
		return processingResult{}, "answer_callback", err
	}
	return processingResult{event: "telegram.update.ignored", principalID: principalID, reason: "unknown_action"}, "", nil
}

// processPreviewPress starts a preview of the pressed bundle and answers the press with what it
// did, leaving the proposal message and its buttons as they are. The press is answered after the
// preview starts, so the answer can say whether one was already running; a retried update gets the
// same answer and starts nothing.
func (s *Service) processPreviewPress(ctx context.Context, trigger string, tap press, principalID, approvalID string) (processingResult, string, error) {
	result := processingResult{event: "telegram.callback.handled", principalID: principalID, command: "approval." + approval.ActionPreview}
	var pressed approval.PreviewPressed
	if s.approvals != nil {
		var err error
		pressed, err = s.approvals.Preview(ctx, principalID, approvalID, trigger, tap.chatID, tap.messageID)
		if err != nil {
			return processingResult{}, "approval_preview", err
		}
	}
	if err := tap.answer(ctx, pressed.Text); err != nil && !isPermanentAPIError(err) {
		return processingResult{}, tap.failure, err
	}
	switch {
	case s.approvals == nil:
		result.event, result.reason = "telegram.update.ignored", "unknown_action"
	case !pressed.Owned:
		result.event, result.reason = "telegram.update.ignored", "foreign_approval"
	}
	return result, "", nil
}

// continueConversation queues the turn after a confirmed proposal. It is queued before the message
// edit, because a replayed press finds the bundle resolved and would not queue it again. While
// another turn is in flight it is deferred until that turn is delivered. Failing to queue costs
// only the automatic step: the outcome still reaches the user's next turn as a notice.
func (s *Service) continueConversation(ctx context.Context, bot Bot, updateID int64, tap press, principalID string) {
	if s.conversation == nil {
		return
	}
	input := conversation.EnqueueInput{
		BotUserID:         bot.ID,
		TelegramUpdateID:  updateID,
		TelegramMessageID: tap.messageID,
		PrincipalID:       principalID,
		ThreadID:          thread.From(ctx),
		ChatID:            tap.chatID,
		Message:           prompt.Continue,
	}
	err := s.conversation.Enqueue(ctx, input)
	if errors.Is(err, conversation.ErrBusy) && s.approvals != nil {
		s.approvals.DeferContinuation(principalID, input.ThreadID, func(ctx context.Context) {
			s.continueConversation(ctx, bot, updateID, tap, principalID)
		})
		// The busy turn may have been delivered before the deferral was stored, so nothing would
		// run it; queueing again closes that gap, and the turn it queues drops the deferral.
		if err = s.conversation.Enqueue(ctx, input); errors.Is(err, conversation.ErrBusy) {
			s.telemetry.ContextLogger(ctx, s.logger).InfoContext(ctx, "telegram.continuation.deferred", "principal_id", principalID, "reason", "busy")
			return
		}
	}
	logger := s.telemetry.ContextLogger(ctx, s.logger)
	switch {
	case errors.Is(err, conversation.ErrBusy):
		logger.InfoContext(ctx, "telegram.continuation.skipped", "principal_id", principalID, "reason", "busy")
	case err != nil:
		logger.WarnContext(ctx, "telegram.continuation.failed", "principal_id", principalID, "error", err)
	default:
		logger.InfoContext(ctx, "telegram.continuation.queued", "principal_id", principalID)
	}
}

// press is a tap on a message's controls, from a button or from a widget: the chat and the message
// that carry the controls, how the tap is answered, the failure reason of an answer that may be
// retried, and whether the message is a widget, which a tap in one proves.
type press struct {
	chatID, messageID int64
	answer            func(ctx context.Context, text string) error
	failure           string
	widget            bool
}

func (s *Service) callbackPress(callback *CallbackQuery) press {
	return press{
		chatID: callback.Message.Chat.ID, messageID: callback.Message.MessageID, failure: "answer_callback",
		answer: func(ctx context.Context, text string) error { return s.client.AnswerCallback(ctx, callback.ID, text) },
	}
}

// processWidgetQuery validates and authorizes a widget tap the way a button press is, and offers it
// to each kind's handler in turn. A tap no handler takes is answered as doing nothing.
func (s *Service) processWidgetQuery(ctx context.Context, bot Bot, updateID int64, query *WidgetQuery) (processingResult, string, error) {
	if query.ID == "" {
		return ignoredResult("malformed_widget_query"), "", nil
	}
	chat := widgetChat(query)
	if reason := validatePrivateMessage(query.From, chat, query.MessageID); reason != "" {
		return ignoredResult(reason), "", nil
	}
	authorization, reason, failure, err := s.resolvePrincipal(ctx, query.From)
	if err != nil {
		return processingResult{}, failure, err
	}
	if reason != "" {
		return ignoredResult(reason), "", nil
	}
	ctx = s.withLanguage(ctx, authorization.Principal.ID)
	principalID := authorization.Principal.ID
	tap := press{
		chatID: chat.ID, messageID: query.MessageID, failure: "answer_widget_query", widget: true,
		answer: func(ctx context.Context, text string) error { return s.client.AnswerWidgetQuery(ctx, query.ID, text) },
	}
	for _, handle := range widgetHandlers {
		if own, result, failure, err := handle(s, ctx, bot, updateID, tap, principalID, query.Data); own {
			return result, failure, err
		}
	}
	return s.ignoreWidgetTap(ctx, tap, principalID, "unknown_action")
}

// widgetHandler takes the taps of one kind of widget. It reports false, doing nothing, for data
// that is not its own. A tap it takes it answers exactly once, within Telegram's 15 seconds, and
// acts on only when the tap comes from the message its own stored record names, since the tap names
// no tab and its message is not proof of where anything is.
type widgetHandler func(s *Service, ctx context.Context, bot Bot, updateID int64, tap press, principalID, data string) (own bool, result processingResult, failure string, err error)

// widgetHandlers are offered a tap in turn.
var widgetHandlers = []widgetHandler{
	(*Service).processProposalWidgetTap,
	(*Service).processChangesWidgetTap,
	(*Service).processParcelWidgetTap,
}

// ignoreWidgetTap answers a tap as doing nothing and logs it as ignored for the reason.
func (s *Service) ignoreWidgetTap(ctx context.Context, tap press, principalID, reason string) (processingResult, string, error) {
	if err := tap.answer(ctx, WidgetIgnoredAnswer.Format(ctx)); err != nil && !isPermanentAPIError(err) {
		return processingResult{}, tap.failure, err
	}
	return processingResult{event: "telegram.update.ignored", reason: reason, principalID: principalID}, "", nil
}

// processProposalWidgetTap handles a tap in a proposal widget as a press of the button it stands
// for, in the tab of the proposal it names, and only from the message that shows the proposal. A
// Confirm or Reject tap is answered before its actions run, so the answer never waits on them; a
// Preview tap is answered as its button is.
func (s *Service) processProposalWidgetTap(ctx context.Context, bot Bot, updateID int64, tap press, principalID, data string) (bool, processingResult, string, error) {
	action, approvalID, isApproval := approval.ParseCallback(data)
	if !isApproval || s.approvals == nil {
		return false, processingResult{}, "", nil
	}
	ctx, ignored, result, failure, err := s.placeWidgetTap(ctx, bot, tap, principalID, approvalID)
	if ignored {
		return true, result, failure, err
	}
	if action == approval.ActionPreview {
		result, failure, err := s.processPreviewPress(ctx, pressTrigger(bot, updateID), tap, principalID, approvalID)
		return true, result, failure, err
	}
	if err := tap.answer(ctx, WidgetWorkingAnswer.Format(ctx)); err != nil && !isPermanentAPIError(err) {
		return true, processingResult{}, tap.failure, err
	}
	result, failure, err = s.processApprovalPress(ctx, bot, updateID, tap, principalID, action, approvalID)
	return true, result, failure, err
}

// placeWidgetTap checks that a tap names the principal's own proposal and comes from the message
// that shows it, and restores the proposal's tab. Otherwise the tap is answered as doing nothing,
// and ignored reports that its result is the one to return.
func (s *Service) placeWidgetTap(ctx context.Context, bot Bot, tap press, principalID, approvalID string) (_ context.Context, ignored bool, result processingResult, failure string, err error) {
	place, owned, err := s.approvals.ProposalPlace(ctx, principalID, approvalID)
	if err != nil {
		return ctx, true, processingResult{}, "approval_place", err
	}
	if !owned || place.ChatID != tap.chatID || place.MessageID != tap.messageID {
		reason := "foreign_approval"
		if owned {
			reason = "misplaced_widget_tap"
		}
		result, failure, err := s.ignoreWidgetTap(ctx, tap, principalID, reason)
		return ctx, true, result, failure, err
	}
	if bot.HasTopicsEnabled {
		ctx = thread.With(ctx, place.ThreadID)
	}
	return ctx, false, processingResult{}, "", nil
}

// widgetChatTypeSender is how Telegram may name the user's own chat with the bot.
const widgetChatTypeSender = "sender"

// widgetChat is the chat of a widget tap. Telegram may leave the chat out, and then a private
// chat, whose ID is its user's, is named by the chat type alone.
func widgetChat(query *WidgetQuery) Chat {
	if query.Chat != nil {
		chat := *query.Chat
		if chat.Type == "" {
			chat.Type = query.ChatType
		}
		if chat.Type == widgetChatTypeSender {
			chat.Type = ChatTypePrivate
		}
		return chat
	}
	if (query.ChatType == ChatTypePrivate || query.ChatType == widgetChatTypeSender) && query.From != nil {
		return Chat{ID: query.From.ID, Type: ChatTypePrivate}
	}
	return Chat{Type: query.ChatType}
}

// pressTrigger names a button press uniquely across retries of its update.
func pressTrigger(bot Bot, updateID int64) string {
	return fmt.Sprintf("telegram:%d:%d", bot.ID, updateID)
}

// processJobPress acts on one of the principal's jobs and refreshes the /jobs message from current
// state, so a button on an outdated list cannot act on anything but the principal's own job.
func (s *Service) processJobPress(ctx context.Context, trigger string, callback *CallbackQuery, principalID, action, jobID string, page int) (processingResult, string, error) {
	result := processingResult{event: "telegram.callback.handled", principalID: principalID, command: "jobs." + action}
	chatID, messageID := callback.Message.Chat.ID, callback.Message.MessageID
	followUp, err := actOnJob(ctx, principalID, action, jobID, trigger, s.schedules, s.watches, s.routes)
	if errors.Is(err, errUnknownJobAction) {
		result.command, result.reason, err = "jobs", "unknown_action", nil
	}
	if err != nil {
		return processingResult{}, "jobs_action", err
	}

	text, keyboard, err := renderJobs(ctx, principalID, s.schedules, s.watches, s.routes, page)
	if err != nil {
		return processingResult{}, "render_jobs", err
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

func (s *Service) handleCommand(ctx context.Context, principalID string, command string) (string, InlineKeyboard, error) {
	switch command {
	case "status":
		if s.conversation != nil {
			reply, err := s.statusReply(ctx, principalID)
			return reply, nil, err
		}
		return StatusReply.Format(ctx), nil, nil
	case "usage":
		if s.model == nil || s.model.Usage == nil {
			return s.helpReply(ctx), nil, nil
		}
		return strings.Join(s.model.statusUsageLines(ctx, principalID), "\n"), nil, nil
	case "privacy":
		reply, err := s.privacyReply(ctx, principalID)
		return reply, nil, err
	case "cancel":
		if s.conversation == nil {
			return NothingToCancelReply.Format(ctx), nil, nil
		}
		cancelled, err := s.conversation.Cancel(ctx, laneOf(ctx, principalID))
		if err != nil {
			return "", nil, err
		}
		if cancelled {
			return CancelledReply.Format(ctx), nil, nil
		}
		return NothingToCancelReply.Format(ctx), nil, nil
	case "new":
		if s.conversation == nil {
			return NoSessionReply.Format(ctx), nil, nil
		}
		reset, err := s.conversation.NewSession(ctx, laneOf(ctx, principalID))
		if err != nil {
			return "", nil, err
		}
		if reset {
			return NewSessionReply.Format(ctx), nil, nil
		}
		return NoSessionReply.Format(ctx), nil, nil
	case "sessions":
		if s.conversation == nil {
			return s.helpReply(ctx), nil, nil
		}
		return renderSessions(ctx, laneOf(ctx, principalID), s.conversation, s.tabs.enabled())
	case "jobs":
		if s.schedules == nil {
			return s.helpReply(ctx), nil, nil
		}
		return renderJobs(ctx, principalID, s.schedules, s.watches, s.routes, 1)
	case "memory":
		if s.memory == nil {
			return s.helpReply(ctx), nil, nil
		}
		return renderMemory(ctx, principalID, s.memory, 1)
	case "collections":
		if s.collections == nil {
			return s.helpReply(ctx), nil, nil
		}
		return renderCollections(ctx, principalID, s.collections)
	case "projects":
		if s.projects == nil {
			return s.helpReply(ctx), nil, nil
		}
		return renderProjects(ctx, principalID, s.projects)
	case "tasks":
		if s.tasks == nil {
			return s.helpReply(ctx), nil, nil
		}
		return renderTasks(ctx, principalID, s.tasks)
	case "settings":
		if len(s.sections) == 0 {
			return s.helpReply(ctx), nil, nil
		}
		text, keyboard, err := renderSettings(ctx, principalID, sectionsFor(s.sections, principalID), settingsRootPage, "")
		if err != nil {
			return "", nil, err
		}
		return text, keyboard, nil
	default:
		return s.helpReply(ctx), nil, nil
	}
}

// helpReply lists the commands registered with Telegram and those answered only when typed, so it
// cannot drift from either.
func (s *Service) helpReply(ctx context.Context) string {
	language := locale.From(ctx)
	reply := HelpHeading.Format(ctx) + commandList(s.botCommands(language)) + commandList(menuCommands(language, typedCommands))
	if s.conversation != nil {
		reply += "\n\n" + HelpConversationLine.Format(ctx)
	}
	return reply
}

func commandList(commands []BotCommand) string {
	var builder strings.Builder
	for _, command := range commands {
		fmt.Fprintf(&builder, "\n/%s: %s", command.Command, command.Description)
	}
	return builder.String()
}

// dispatchCommand runs one command and answers it in the tab of ctx.
func (s *Service) dispatchCommand(ctx context.Context, bot Bot, message *Message, principalID, command string) (processingResult, string, error) {
	if command == "model" && s.conversation != nil && s.model != nil {
		return s.processModelCommand(ctx, message, principalID, command)
	}
	if command == "close" && bot.HasTopicsEnabled && s.conversation != nil {
		return s.processCloseCommand(ctx, message, principalID)
	}
	if command == "export" && s.exports != nil {
		return s.processExport(ctx, message, principalID)
	}
	if command == "restore" && s.exports != nil {
		return s.processRestore(ctx, message, principalID)
	}
	if command == "why" && s.why != nil {
		result, _, failure, err := s.processWhy(ctx, message, principalID, true)
		return result, failure, err
	}
	reply, keyboard, err := s.handleCommand(ctx, principalID, command)
	if err != nil {
		return processingResult{}, "handle_command", err
	}
	return s.sendCommandReply(ctx, message, principalID, command, reply, keyboard)
}

func (s *Service) sendCommandReply(
	ctx context.Context,
	message *Message,
	principalID string,
	command string,
	reply string,
	keyboard InlineKeyboard,
) (processingResult, string, error) {
	var err error
	if len(keyboard) > 0 {
		err = s.client.SendKeyboard(ctx, message.Chat.ID, message.MessageID, reply, keyboard)
	} else {
		err = s.client.SendReply(ctx, message.Chat.ID, message.MessageID, reply)
	}
	if err != nil {
		if isPermanentAPIError(err) {
			return processingResult{
				event:       "telegram.command.undeliverable",
				reason:      "send_rejected",
				principalID: principalID,
				command:     command,
				err:         err,
			}, "", nil
		}
		return processingResult{}, "send_message", err
	}
	return processingResult{
		event:       "telegram.command.handled",
		principalID: principalID,
		command:     command,
	}, "", nil
}

func validSender(user *User) bool {
	return user != nil && user.ID > 0
}

func validObservedNames(username, displayName string) bool {
	if username != strings.TrimSpace(username) || utf8.RuneCountInString(username) > maximumUsernameRunes {
		return false
	}
	return utf8.RuneCountInString(displayName) <= maximumDisplayRunes
}

func ignoredResult(reason string) processingResult {
	return processingResult{event: "telegram.update.ignored", reason: reason}
}

func (s *Service) logResult(ctx context.Context, result processingResult) {
	attributes := make([]any, 0, 6)
	if result.reason != "" {
		attributes = append(attributes, "reason", result.reason)
	}
	if result.principalID != "" {
		attributes = append(attributes, "principal_id", result.principalID)
	}
	if result.command != "" {
		attributes = append(attributes, "command", result.command)
	}
	if result.err != nil {
		attributes = append(attributes, "error", result.err)
	}
	s.telemetry.ContextLogger(ctx, s.logger).Info(result.event, attributes...)
}

func (s *Service) retry(ctx context.Context, reason string, err error, backoff time.Duration) {
	s.ready.Store(false)
	s.telemetry.RecordTelegramRetry(ctx, reason)
	s.telemetry.ContextLogger(ctx, s.logger).WarnContext(
		ctx,
		"telegram.poll.retry",
		"reason", reason,
		"error", err,
		"retry_after", backoff,
	)
}

func waitForRetry(ctx context.Context, backoff time.Duration) bool {
	timer := time.NewTimer(backoff)
	defer timer.Stop()

	select {
	case <-timer.C:
		return true
	case <-ctx.Done():
		return false
	}
}

func nextRetryBackoff(current time.Duration) time.Duration {
	if current >= maximumRetryBackoff/2 {
		return maximumRetryBackoff
	}
	return current * 2
}
