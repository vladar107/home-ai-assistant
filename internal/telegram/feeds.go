package telegram

import (
	"context"
	"fmt"
	"sync"

	"github.com/vladar107/home-ai-assistant/internal/locale"
	"github.com/vladar107/home-ai-assistant/internal/thread"
)

var feedTabNames = map[string]locale.Text{
	thread.FeedReminders: locale.T("Reminders", "Напоминания"),
	thread.FeedReports:   locale.T("Reports", "Отчёты"),
	thread.FeedHome:      locale.T("Home", "Дом"),
	thread.FeedWatches:   locale.T("Watches", "Наблюдения"),
	thread.FeedEvents:    locale.T("Events", "События"),
	thread.FeedInbox:     locale.T("Inbox", "Входящие"),
	thread.FeedParcels:   locale.T("Parcels", "Посылки"),
}

var feedNames = func() map[string]string {
	names := make(map[string]string, len(feedTabNames))
	for feed, name := range feedTabNames {
		names[feed] = name.In(locale.English)
	}
	return names
}()

var feedIcons = map[string]string{
	thread.FeedReminders: "⏰",
	thread.FeedReports:   "📰",
	thread.FeedHome:      "🏠",
	thread.FeedWatches:   "👀",
	thread.FeedEvents:    "🔔",
	thread.FeedInbox:     "📥",
	thread.FeedParcels:   "📦",
}

var _ thread.Feeds = (*Tabs)(nil)

// A tab the registry keeps is returned even while it refuses sends: it is suspect for its first
// day, and its sends fall back to the main view. Only once it is taken for gone is its row dropped
// and a new one made.
func (s *Tabs) Thread(ctx context.Context, principalID string, chatID int64, feed string) (int64, error) {
	if s.store == nil {
		return 0, nil
	}
	on, err := s.tabsOn(ctx)
	if err != nil {
		s.telemetry.ContextLogger(ctx, s.logger).WarnContext(ctx, "telegram.feed.failed", "principal_id", principalID, "feed", feed, "stage", "topics", "error", err)
		return 0, err
	}
	if !on {
		return 0, nil
	}
	text, known := feedTabNames[feed]
	if !known {
		return 0, fmt.Errorf("unknown feed %q", feed)
	}
	name := text.Format(ctx)
	lock, _ := s.feedLocks.LoadOrStore(principalID+"\x00"+feed, &sync.Mutex{})
	lock.(*sync.Mutex).Lock()
	defer lock.(*sync.Mutex).Unlock()

	logger := s.telemetry.ContextLogger(ctx, s.logger)
	subject := thread.FeedSubject(feed)
	threadID, found, err := s.store.SubjectTab(ctx, principalID, subject)
	if err != nil {
		logger.WarnContext(ctx, "telegram.feed.failed", "principal_id", principalID, "feed", feed, "stage", "load", "error", err)
		return 0, err
	}
	if found {
		s.giveFeedIcon(ctx, principalID, chatID, threadID, feed)
		return threadID, nil
	}
	threadID, err = s.client.CreateForumTopic(ctx, chatID, name)
	if err != nil {
		logger.WarnContext(ctx, "telegram.feed.failed", "principal_id", principalID, "feed", feed, "stage", "create", "error", err)
		return 0, err
	}
	if err := s.store.AddSubjectTab(ctx, principalID, threadID, name, subject); err != nil {
		logger.WarnContext(ctx, "telegram.feed.failed", "principal_id", principalID, "thread_id", threadID, "feed", feed, "stage", "record", "error", err)
		// A tab the registry does not hold would be left behind by the next delivery's new one.
		if removeErr := s.client.DeleteForumTopic(ctx, chatID, threadID); removeErr != nil {
			logger.WarnContext(ctx, "telegram.feed.failed", "principal_id", principalID, "thread_id", threadID, "feed", feed, "stage", "remove", "error", removeErr)
		}
		return 0, err
	}
	s.knownTabs.Store(chatTab{chatID, threadID}, struct{}{})
	logger.InfoContext(ctx, "telegram.feed.created", "principal_id", principalID, "thread_id", threadID, "feed", feed)
	s.giveFeedIcon(ctx, principalID, chatID, threadID, feed)
	return threadID, nil
}

// Nothing is looked up until a send asks for the tab.
func (s *Tabs) Route(ctx context.Context, principalID string, chatID int64, destination, feed string) thread.Route {
	return &tabRoute{tabs: s, principalID: principalID, chatID: chatID, destination: destination, feed: feed, language: locale.From(ctx)}
}

// The cards offered in the gone tab move to the replacement, so the approval sweep and the next
// offer's idle check find them there.
func (s *Tabs) replaced(ctx context.Context, principalID string, gone, replacement int64, feed string, object bool, cause error) {
	logger := s.telemetry.ContextLogger(ctx, s.logger)
	attributes := []any{"principal_id", principalID, "gone_thread_id", gone, "thread_id", replacement, "feed", feed, "object", object}
	moved, err := s.store.MoveOfferedApprovals(ctx, principalID, gone, replacement)
	if err != nil {
		logger.WarnContext(ctx, "telegram.feed.failed", "principal_id", principalID, "thread_id", replacement, "feed", feed, "stage", "move_approvals", "error", err)
	}
	attributes = append(attributes, "moved_approvals", moved)
	logger.InfoContext(ctx, "telegram.feed.replaced", append(attributes, refusalAttributes(cause)...)...)
	s.telemetry.RecordTab(ctx, principalID, "tab_replaced")
}

// The tab is found under the context of the send that asks, so that send's deadline, cancellation,
// and trace cover the lookup. A lookup the sending context ended is not kept, so the next send
// tries again.
type tabRoute struct {
	tabs              *Tabs
	principalID       string
	chatID            int64
	destination, feed string
	language          locale.Language
	mu                sync.Mutex
	resolved          bool
	threadID          int64
	replaced          bool
}

func (r *tabRoute) Tab(ctx context.Context) int64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.resolved {
		return r.threadID
	}
	threadID, _, err := r.tabs.destination(r.lookupContext(ctx), r.principalID, r.chatID, r.destination, r.feed)
	if err != nil {
		if ctx.Err() != nil {
			return 0
		}
		threadID = 0
	}
	r.resolved, r.threadID = true, threadID
	return threadID
}

func (r *tabRoute) Peek(ctx context.Context) (int64, bool) {
	r.mu.Lock()
	resolved, threadID := r.resolved, r.threadID
	r.mu.Unlock()
	if resolved {
		return threadID, true
	}
	return r.tabs.peekDestination(r.lookupContext(ctx), r.principalID, r.destination, r.feed)
}

func (r *tabRoute) Resolved() int64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.threadID
}

// The route looks once: when that finds nothing, finds gone again because its row could not be
// dropped, or the replacement was refused too, it sends to the main view from then on.
func (r *tabRoute) Replace(ctx context.Context, gone int64, cause error) (int64, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.resolved && r.threadID != gone {
		return r.threadID, r.threadID > 0
	}
	r.resolved, r.threadID = true, 0
	if r.replaced {
		return 0, false
	}
	r.replaced = true
	replacement, object, err := r.tabs.destination(r.lookupContext(ctx), r.principalID, r.chatID, r.destination, r.feed)
	if err != nil || replacement <= 0 || replacement == gone {
		return 0, false
	}
	r.threadID = replacement
	r.tabs.replaced(ctx, r.principalID, gone, replacement, r.feed, object, cause)
	return replacement, true
}

// The context leaves out the route, so a message the lookup sends, such as a new object tab's
// summary, never asks the route again.
func (r *tabRoute) lookupContext(ctx context.Context) context.Context {
	return locale.With(thread.WithDelivery(ctx, 0), r.language)
}

// Scheduled runs, watches, and trips start before the poller does, so the first of them may have
// the client ask before Start has.
func (s *Tabs) tabsOn(ctx context.Context) (bool, error) {
	return s.client.topicsOn(ctx)
}

func (s *Tabs) giveFeedIcon(ctx context.Context, principalID string, chatID, threadID int64, feed string) {
	s.giveFixedIcon(ctx, principalID, chatID, threadID, feedIcons[feed], "telegram.feed.failed", "feed", feed)
}

// A tab made before Telegram's icon set was read gets its icon with a later message. One that
// refused it is not asked again until a restart, and a tab the user named keeps the user's icon.
func (s *Tabs) giveFixedIcon(ctx context.Context, principalID string, chatID, threadID int64, emoji, event string, kind ...any) {
	key := chatTab{chatID, threadID}
	if _, done := s.iconedFeeds.Load(key); done {
		return
	}
	iconID, offered := s.IconFor(emoji)
	if !offered {
		return
	}
	logger := s.telemetry.ContextLogger(ctx, s.logger)
	failed := func(err error) {
		attributes := append([]any{"principal_id", principalID, "thread_id", threadID}, kind...)
		logger.WarnContext(ctx, event, append(attributes, "stage", "icon", "error", err)...)
	}
	tab, found, err := s.store.Tab(ctx, principalID, threadID)
	if err != nil {
		failed(err)
		return
	}
	s.iconedFeeds.Store(key, struct{}{})
	if !found || tab.NamedBy != thread.NamedByFixed || tab.IconCustomEmojiID == iconID {
		return
	}
	if err := s.client.EditForumTopic(ctx, chatID, threadID, "", iconID); err != nil {
		failed(err)
		return
	}
	if err := s.store.SetFixedTabIcon(ctx, principalID, threadID, iconID); err != nil {
		failed(err)
	}
}
