package telegram

import (
	"context"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/vladar107/home-ai-assistant/internal/conversation"
	"github.com/vladar107/home-ai-assistant/internal/locale"
	"github.com/vladar107/home-ai-assistant/internal/thread"
)

const (
	tabsPrefix     = "tabs"
	tabCloseAction = "close"
	tabKeepAction  = "keep"

	// Telegram refuses sends to some tabs that exist, including fresh ones the bot made, and says
	// nothing when a tab is deleted.
	tabSuspectWindow = 24 * time.Hour
)

var (
	CloseTabButton     = locale.T("Close tab", "Закрыть вкладку")
	KeepTabButton      = locale.T("Keep", "Оставить")
	CloseTabPrompt     = locale.T("Close this tab? Telegram deletes its messages, so resuming the conversation later cannot bring them back. The conversation stays in /sessions.", "Закрыть эту вкладку? Telegram удаляет её сообщения, поэтому возобновление разговора позже не вернёт их. Разговор останется в /sessions.")
	TabKeptReply       = locale.T("Kept the tab.", "Вкладка оставлена.")
	TabClosedReply     = locale.T("Closed the tab. Its conversation stays in /sessions.", "Вкладка закрыта. Её разговор остаётся в /sessions.")
	TabNotRemovedReply = locale.T("I ended that tab's conversation, which stays in /sessions, but Telegram did not let me remove the tab. You can delete it from the tab's menu.", "Разговор этой вкладки завершён и остаётся в /sessions, но Telegram не позволил убрать саму вкладку. Её можно удалить из меню вкладки.")
	CloseMainViewReply = locale.T("The main view cannot be closed. /new starts a fresh conversation here.", "Главный экран закрыть нельзя. Команда /new начинает здесь новый разговор.")
)

// Nil leaves tabs unnamed and treats every refused tab as gone.
type TabStore interface {
	AddTab(ctx context.Context, principalID string, threadID int64, name, namedBy string) (bool, error)
	RenameTab(ctx context.Context, principalID string, threadID int64, name string) (bool, error)
	ConfirmTab(ctx context.Context, principalID string, threadID int64) (bool, error)
	Tab(ctx context.Context, principalID string, threadID int64) (thread.Tab, bool, error)
	DeleteTab(ctx context.Context, principalID string, threadID int64) error
	ClaimTabName(ctx context.Context, principalID string, threadID int64, sessionID string) (bool, error)
	NameBotTab(ctx context.Context, principalID string, threadID int64, sessionID, name, iconCustomEmojiID string) (bool, error)
	LaneLastRequest(ctx context.Context, lane conversation.Lane) (time.Time, bool, error)
	SubjectTab(ctx context.Context, principalID, subject string) (int64, bool, error)
	AddSubjectTab(ctx context.Context, principalID string, threadID int64, name, subject string) error
	SetFixedTabIcon(ctx context.Context, principalID string, threadID int64, iconCustomEmojiID string) error
	SetFixedTabName(ctx context.Context, principalID string, threadID int64, name string) error
	// The tab is taken only while it still serves holder.
	TakeTab(ctx context.Context, principalID string, threadID int64, subject, holder string) (bool, error)
	MoveOfferedApprovals(ctx context.Context, principalID string, from, to int64) (int64, error)
}

type chatTab struct{ chatID, threadID int64 }

var _ TabObserver = (*Service)(nil)

func (s *Service) TabAccepted(ctx context.Context, chatID, threadID int64) {
	if s.tabs.store == nil || s.tabs.confirmed(chatID, threadID) {
		return
	}
	principalID, found := s.chatPrincipal(ctx, chatID)
	if !found {
		return
	}
	s.tabs.confirm(ctx, chatID, principalID, threadID)
}

// A gone tab's conversation closes, to come back if the user writes there again. Each refused send
// is logged, but a gone tab is counted once, by the close of its conversation.
func (s *Service) TabRefused(ctx context.Context, chatID, threadID int64, refused error) TabVerdict {
	logger := s.telemetry.ContextLogger(ctx, s.logger)
	refusal := refusalAttributes(refused)
	principalID, found := s.chatPrincipal(ctx, chatID)
	if !found {
		logger.WarnContext(ctx, "telegram.send.thread_gone", append([]any{"thread_id", threadID}, refusal...)...)
		return TabGone
	}
	lane := conversation.Lane{PrincipalID: principalID, ThreadID: threadID}
	if s.tabs.suspect(ctx, lane) {
		logger.InfoContext(ctx, "telegram.send.thread_gone_suspect", append([]any{"principal_id", principalID, "thread_id", threadID}, refusal...)...)
		s.telemetry.RecordTab(ctx, principalID, "tab_gone_suspect")
		return TabSuspect
	}
	logger.WarnContext(ctx, "telegram.send.thread_gone", append([]any{"principal_id", principalID, "thread_id", threadID}, refusal...)...)
	if s.conversation != nil {
		closed, err := s.conversation.CloseLane(ctx, lane, conversation.CloseTabGone)
		if err != nil {
			logger.WarnContext(ctx, "telegram.tab.close_failed", "principal_id", principalID, "thread_id", threadID, "error", err)
		}
		if closed {
			s.telemetry.RecordTab(ctx, principalID, "tab_gone")
		}
	}
	s.tabs.forget(ctx, chatID, lane)
	return TabGone
}

// Telegram's description is logged so a refusal the bot does not recognize can be read.
func (s *Service) TabSendRefused(ctx context.Context, chatID, threadID int64, refused error) {
	attributes := []any{"thread_id", threadID}
	if principalID, found := s.chatPrincipal(ctx, chatID); found {
		attributes = append([]any{"principal_id", principalID}, attributes...)
	}
	s.telemetry.ContextLogger(ctx, s.logger).WarnContext(ctx, "telegram.send.refused", append(attributes, refusalAttributes(refused)...)...)
}

// A private chat's ID is its user's.
func (s *Service) chatPrincipal(ctx context.Context, chatID int64) (string, bool) {
	authorization, err := s.identities.Authorize(ctx, chatID)
	if err != nil || !authorization.Authorized() {
		return "", false
	}
	return authorization.Principal.ID, true
}

// The bot's own messages are read too, because a rename the bot made comes back as one; it changes
// nothing.
func (s *Service) processTopicService(ctx context.Context, bot Bot, message *Message) (processingResult, string, error) {
	threadID := message.MessageThreadID
	if !bot.HasTopicsEnabled || message.Chat.Type != ChatTypePrivate || message.Chat.ID <= 0 || message.From == nil || threadID <= 0 {
		return ignoredResult("malformed_topic"), "", nil
	}
	authorizeCtx, endAuthorize := s.telemetry.StartStore(ctx, "identity_authorize")
	authorization, err := s.identities.Authorize(authorizeCtx, message.Chat.ID)
	endAuthorize(err)
	if err != nil {
		return processingResult{}, "authorize_identity", err
	}
	if !authorization.Authorized() {
		return ignoredResult(string(authorization.Status)), "", nil
	}
	principalID := authorization.Principal.ID
	byBot := message.From.ID == bot.ID
	result := processingResult{event: "telegram.topic.handled", principalID: principalID, command: "topic"}
	if created := message.ForumTopicCreated; created != nil {
		s.tabs.logTopicService(ctx, principalID, threadID, "created", "message", byBot, created.Name != "", created.IsNameImplicit, created.IconCustomEmojiID != "")
		if !byBot {
			s.rememberFreshTab(chatTab{message.Chat.ID, threadID})
		}
		if s.tabs.store == nil {
			return result, "", nil
		}
		if name := topicName(created.Name); name != "" {
			namedBy := thread.NamedByUser
			if byBot || created.IsNameImplicit {
				namedBy = thread.NamedByBot
			}
			if err := s.tabs.addTab(ctx, principalID, threadID, name, namedBy); err != nil {
				return processingResult{}, "record_tab", err
			}
		}
	} else if edited := message.ForumTopicEdited; edited != nil {
		s.tabs.logTopicService(ctx, principalID, threadID, "edited", "message", byBot, edited.Name != nil, false, edited.IconCustomEmojiID != nil)
		if s.tabs.store == nil || byBot || edited.Name == nil {
			return result, "", nil
		}
		if name := topicName(*edited.Name); name != "" {
			if err := s.tabs.renameTab(ctx, principalID, threadID, name); err != nil {
				return processingResult{}, "record_tab", err
			}
		}
	}
	if !byBot {
		s.tabs.confirm(ctx, message.Chat.ID, principalID, threadID)
	}
	return result, "", nil
}

func topicName(name string) string {
	name = strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, strings.ToValidUTF8(name, "")))
	if runes := []rune(name); len(runes) > topicNameLimit {
		name = strings.TrimSpace(string(runes[:topicNameLimit]))
	}
	return name
}

func closeTabKeyboard(ctx context.Context, threadID int64) InlineKeyboard {
	return InlineKeyboard{{
		{Text: CloseTabButton.Format(ctx), CallbackData: tabsPrefix + ":" + tabCloseAction + ":" + strconv.FormatInt(threadID, 10)},
		{Text: KeepTabButton.Format(ctx), CallbackData: tabsPrefix + ":" + tabKeepAction},
	}}
}

func parseTabCallback(data string) (string, int64, bool) {
	if len(data) > maximumCallbackDataBytes {
		return "", 0, false
	}
	parts := strings.Split(data, ":")
	switch {
	case len(parts) == 2 && parts[0] == tabsPrefix && parts[1] == tabKeepAction:
		return tabKeepAction, 0, true
	case len(parts) == 3 && parts[0] == tabsPrefix && parts[1] == tabCloseAction:
		threadID, err := strconv.ParseInt(parts[2], 10, 64)
		if err != nil || threadID <= 0 {
			return "", 0, false
		}
		return tabCloseAction, threadID, true
	}
	return "", 0, false
}

func (s *Service) processCloseCommand(ctx context.Context, message *Message, principalID string) (processingResult, string, error) {
	threadID := thread.From(ctx)
	if threadID <= 0 {
		return s.sendCommandReply(ctx, message, principalID, "close", CloseMainViewReply.Format(ctx), nil)
	}
	return s.sendCommandReply(ctx, message, principalID, "close", CloseTabPrompt.Format(ctx), closeTabKeyboard(ctx, threadID))
}

// Closing cancels the tab's turn first, so no reply of it reaches the main view. The conversation
// stays closed even when Telegram refuses the delete.
func (s *Service) processTabPress(ctx context.Context, callback *CallbackQuery, principalID, action string, threadID int64) (processingResult, string, error) {
	result := processingResult{event: "telegram.callback.handled", principalID: principalID, command: tabsPrefix + "." + action}
	chatID, messageID := callback.Message.Chat.ID, callback.Message.MessageID
	text := TabKeptReply.Format(ctx)
	inClosedTab := false
	if action == tabCloseAction {
		lane := conversation.Lane{PrincipalID: principalID, ThreadID: threadID}
		if _, err := s.conversation.CloseLane(ctx, lane, conversation.CloseTabClosed); err != nil {
			return processingResult{}, "close_tab", err
		}
		err := s.client.DeleteForumTopic(ctx, chatID, threadID)
		if err != nil && !isPermanentAPIError(err) {
			return processingResult{}, "delete_tab", err
		}
		// A tab Telegram does not find is already gone.
		removed := err == nil || isThreadGone(err)
		s.tabs.forget(ctx, chatID, lane)
		s.telemetry.RecordTab(ctx, principalID, "tab_closed")
		s.telemetry.ContextLogger(ctx, s.logger).InfoContext(ctx, "telegram.tab.closed", "principal_id", principalID, "thread_id", threadID, "removed", removed)
		text = TabClosedReply.Format(ctx)
		if !removed {
			text = TabNotRemovedReply.Format(ctx)
		}
		inClosedTab = thread.From(ctx) == threadID
	}
	var err error
	if inClosedTab {
		err = s.client.SendReply(thread.With(ctx, 0), chatID, 0, text)
	} else {
		err = s.client.EditKeyboard(ctx, chatID, messageID, text, nil)
		if err != nil && isPermanentAPIError(err) {
			err = s.client.SendReply(ctx, chatID, 0, text)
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

// The first message of a new tab may be a command sent from the main view; the client sends the two
// about a second apart.
const freshTabWindow = 2 * time.Minute

// Tabs whose window has passed are dropped, so tabs that never get a message are not kept.
func (s *Service) rememberFreshTab(tab chatTab) {
	now := time.Now()
	s.freshTabs.Range(func(key, opened any) bool {
		if now.Sub(opened.(time.Time)) >= freshTabWindow {
			s.freshTabs.Delete(key)
		}
		return true
	})
	s.freshTabs.Store(tab, now)
}

// The client opens a tab for every message sent from the main view, commands included. The tab
// stays fresh until the command is answered, so a retried update is still moved.
func (s *Service) openedForCommand(chatID, threadID int64) bool {
	if threadID <= 0 {
		return false
	}
	opened, fresh := s.freshTabs.Load(chatTab{chatID, threadID})
	return fresh && time.Since(opened.(time.Time)) < freshTabWindow
}

// The answer is not a reply to the command, because a reply lands in the tab of the message it
// answers.
func (s *Service) processMainViewCommand(ctx context.Context, bot Bot, message *Message, principalID, command string, threadID int64) (processingResult, string, error) {
	moved := *message
	moved.MessageID, moved.MessageThreadID, moved.ReplyToMessage = 0, 0, nil
	result, failure, err := s.dispatchCommand(thread.With(ctx, 0), bot, &moved, principalID, command)
	if err != nil || failure != "" {
		return result, failure, err
	}
	key := chatTab{message.Chat.ID, threadID}
	s.freshTabs.Delete(key)
	logger := s.telemetry.ContextLogger(ctx, s.logger)
	logger.InfoContext(ctx, "telegram.tab.command_moved", "principal_id", principalID, "thread_id", threadID)
	// A tab Telegram no longer finds is as good as deleted; any other refusal leaves it.
	if deleteErr := s.client.DeleteForumTopic(ctx, message.Chat.ID, threadID); deleteErr != nil && !isThreadGone(deleteErr) {
		logger.WarnContext(ctx, "telegram.tab.command_tab_left", "principal_id", principalID, "thread_id", threadID, "error", deleteErr)
		return result, failure, nil
	}
	s.tabs.forget(ctx, message.Chat.ID, conversation.Lane{PrincipalID: principalID, ThreadID: threadID})
	return result, failure, nil
}
