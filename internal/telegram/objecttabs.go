package telegram

import (
	"context"
	"sync"

	"github.com/vladar107/home-ai-assistant/internal/thread"
)

type tabObject struct {
	ID               string
	Title            string
	SummaryMessageID int64
	// Open is whether the object gets a tab when it has none.
	Open    bool
	Summary string
}

type objectKind struct {
	kind               string
	icon, fallbackName string
	event, idKey       string
	load               func(ctx context.Context, principalID, id string) (tabObject, bool, error)
	setSummary         func(ctx context.Context, principalID, id string, messageID int64) error
}

var _ thread.Feeds = (*Tabs)(nil)

// A closed or missing object without a tab, and one whose tab cannot be had, resolves to the feed.
func (s *Tabs) Destination(ctx context.Context, principalID string, chatID int64, destination, feed string) (int64, error) {
	threadID, _, err := s.destination(ctx, principalID, chatID, destination, feed)
	return threadID, err
}

// The bool is false when the tab is the feed's rather than the object's.
func (s *Tabs) destination(ctx context.Context, principalID string, chatID int64, destination, feed string) (int64, bool, error) {
	if kind, id, isObject := thread.ObjectOf(destination); isObject {
		if registered, known := s.objects[kind]; known {
			if threadID, err := s.objectThread(ctx, registered, principalID, chatID, id, false); err == nil && threadID > 0 {
				return threadID, true, nil
			}
		}
	}
	threadID, err := s.Thread(ctx, principalID, chatID, feed)
	return threadID, false, err
}

// False means destination would make a tab, or the registry cannot be read.
func (s *Tabs) peekDestination(ctx context.Context, principalID, destination, feed string) (int64, bool) {
	if s.store == nil {
		return 0, true
	}
	on, err := s.tabsOn(ctx)
	if err != nil {
		return 0, false
	}
	if !on {
		return 0, true
	}
	if kind, id, isObject := thread.ObjectOf(destination); isObject {
		if registered, known := s.objects[kind]; known {
			threadID, tabbed, err := s.store.SubjectTab(ctx, principalID, destination)
			if err != nil {
				return 0, false
			}
			if tabbed {
				return threadID, true
			}
			found, exists, err := registered.load(ctx, principalID, id)
			if err != nil || exists && found.Open {
				return 0, false
			}
		}
	}
	threadID, tabbed, err := s.store.SubjectTab(ctx, principalID, thread.FeedSubject(feed))
	if err != nil || !tabbed {
		return 0, false
	}
	return threadID, true
}

// A failure is logged and left to the next write.
func (s *Tabs) summarize(ctx context.Context, kind, principalID string, chatID int64, id string) {
	if registered, known := s.objects[kind]; known {
		_, _ = s.objectThread(ctx, registered, principalID, chatID, id, true)
	}
}

// An object keeps its tab whatever becomes of it, so its last notice lands there; only an open one
// is given a new one. One caller at a time resolves an object's tab.
func (s *Tabs) objectThread(ctx context.Context, kind objectKind, principalID string, chatID int64, id string, refresh bool) (int64, error) {
	if s.store == nil {
		return 0, nil
	}
	logger := s.telemetry.ContextLogger(ctx, s.logger)
	failed := kind.event + ".failed"
	on, err := s.tabsOn(ctx)
	if err != nil {
		logger.WarnContext(ctx, failed, "principal_id", principalID, kind.idKey, id, "stage", "topics", "error", err)
		return 0, err
	}
	if !on {
		return 0, nil
	}
	subject := thread.ObjectDestination(kind.kind, id)
	lock, _ := s.feedLocks.LoadOrStore(principalID+"\x00"+subject, &sync.Mutex{})
	lock.(*sync.Mutex).Lock()
	defer lock.(*sync.Mutex).Unlock()

	found, known, err := kind.load(ctx, principalID, id)
	if err != nil {
		logger.WarnContext(ctx, failed, "principal_id", principalID, kind.idKey, id, "stage", "load", "error", err)
		return 0, err
	}
	if !known {
		return 0, nil
	}
	threadID, tabbed, err := s.store.SubjectTab(ctx, principalID, subject)
	if err != nil {
		logger.WarnContext(ctx, failed, "principal_id", principalID, kind.idKey, id, "stage", "load", "error", err)
		return 0, err
	}
	if !tabbed {
		if !found.Open {
			return 0, nil
		}
		if threadID, err = s.makeObjectTab(ctx, kind, principalID, chatID, found); err != nil {
			return 0, err
		}
		if !s.sendObjectSummary(ctx, kind, principalID, chatID, threadID, found) {
			return 0, nil
		}
		return threadID, nil
	}
	s.giveFixedIcon(ctx, principalID, chatID, threadID, kind.icon, failed, kind.idKey, id)
	if refresh {
		s.renameObjectTab(ctx, kind, principalID, chatID, threadID, found)
	}
	kept := true
	switch {
	case found.SummaryMessageID <= 0:
		kept = s.sendObjectSummary(ctx, kind, principalID, chatID, threadID, found)
	case refresh:
		err := editPlain(ctx, s.client, chatID, found.SummaryMessageID, found.Summary)
		switch {
		case err != nil && isPermanentAPIError(err):
			// Telegram no longer has the summary to edit, so it is sent and pinned again.
			kept = s.sendObjectSummary(ctx, kind, principalID, chatID, threadID, found)
		case err != nil:
			logger.WarnContext(ctx, failed, "principal_id", principalID, kind.idKey, id, "thread_id", threadID, "stage", "edit_summary", "error", err)
		}
	}
	if !kept {
		return 0, nil
	}
	return threadID, nil
}

func (s *Tabs) makeObjectTab(ctx context.Context, kind objectKind, principalID string, chatID int64, found tabObject) (int64, error) {
	logger := s.telemetry.ContextLogger(ctx, s.logger)
	failed := kind.event + ".failed"
	name := objectTabName(kind, found)
	threadID, err := s.client.CreateForumTopic(ctx, chatID, name)
	if err != nil {
		logger.WarnContext(ctx, failed, "principal_id", principalID, kind.idKey, found.ID, "stage", "create", "error", err)
		return 0, err
	}
	if err := s.store.AddSubjectTab(ctx, principalID, threadID, name, thread.ObjectDestination(kind.kind, found.ID)); err != nil {
		logger.WarnContext(ctx, failed, "principal_id", principalID, kind.idKey, found.ID, "thread_id", threadID, "stage", "record", "error", err)
		// A tab the registry does not hold would be left behind by the next message's new one.
		if removeErr := s.client.DeleteForumTopic(ctx, chatID, threadID); removeErr != nil {
			logger.WarnContext(ctx, failed, "principal_id", principalID, kind.idKey, found.ID, "thread_id", threadID, "stage", "remove", "error", removeErr)
		}
		return 0, err
	}
	s.knownTabs.Store(chatTab{chatID, threadID}, struct{}{})
	logger.InfoContext(ctx, kind.event+".created", "principal_id", principalID, kind.idKey, found.ID, "thread_id", threadID)
	s.giveFixedIcon(ctx, principalID, chatID, threadID, kind.icon, failed, kind.idKey, found.ID)
	return threadID, nil
}

// The summary goes only to the tab: one in the main view would be pinned there. False means
// Telegram's refusal had the tab taken for gone.
func (s *Tabs) sendObjectSummary(ctx context.Context, kind objectKind, principalID string, chatID, threadID int64, found tabObject) bool {
	logger := s.telemetry.ContextLogger(ctx, s.logger)
	failed := kind.event + ".failed"
	messageID, err := s.client.SendPlainInTab(thread.WithDelivery(ctx, threadID), chatID, found.Summary)
	if err != nil {
		logger.WarnContext(ctx, failed, "principal_id", principalID, kind.idKey, found.ID, "thread_id", threadID, "stage", "send_summary", "error", err)
		verdict, refused := tabRefusal(err)
		return !refused || verdict != TabGone
	}
	// A summary that is not recorded is sent again by the next write, which pins a second one.
	for attempt := 1; attempt <= 2; attempt++ {
		if err = kind.setSummary(ctx, principalID, found.ID, messageID); err == nil {
			break
		}
		logger.WarnContext(ctx, failed, "principal_id", principalID, kind.idKey, found.ID, "thread_id", threadID, "stage", "record_summary", "attempt", attempt, "error", err)
	}
	if err := s.client.PinChatMessage(ctx, chatID, messageID); err != nil {
		if _, logged := s.pinFailures.LoadOrStore(principalID+"\x00"+thread.ObjectDestination(kind.kind, found.ID), struct{}{}); !logged {
			logger.WarnContext(ctx, kind.event+".pin_failed", "principal_id", principalID, kind.idKey, found.ID, "thread_id", threadID, "error", err)
		}
	}
	return true
}

// A tab the user named, such as one a trip took, keeps its name.
func (s *Tabs) renameObjectTab(ctx context.Context, kind objectKind, principalID string, chatID, threadID int64, found tabObject) {
	logger := s.telemetry.ContextLogger(ctx, s.logger)
	failed := kind.event + ".failed"
	tab, known, err := s.store.Tab(ctx, principalID, threadID)
	name := objectTabName(kind, found)
	if err != nil || !known || tab.NamedBy != thread.NamedByFixed || tab.Name == name {
		if err != nil {
			logger.WarnContext(ctx, failed, "principal_id", principalID, kind.idKey, found.ID, "thread_id", threadID, "stage", "rename", "error", err)
		}
		return
	}
	if err := s.client.EditForumTopic(ctx, chatID, threadID, name, ""); err != nil {
		logger.WarnContext(ctx, failed, "principal_id", principalID, kind.idKey, found.ID, "thread_id", threadID, "stage", "rename", "error", err)
		return
	}
	if err := s.store.SetFixedTabName(ctx, principalID, threadID, name); err != nil {
		logger.WarnContext(ctx, failed, "principal_id", principalID, kind.idKey, found.ID, "thread_id", threadID, "stage", "rename", "error", err)
	}
}

func objectTabName(kind objectKind, found tabObject) string {
	if name := topicName(found.Title); name != "" {
		return name
	}
	return kind.fallbackName
}
