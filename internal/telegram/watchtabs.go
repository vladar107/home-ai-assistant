package telegram

import (
	"context"

	"github.com/vladar107/home-ai-assistant/internal/locale"
	"github.com/vladar107/home-ai-assistant/internal/thread"
	"github.com/vladar107/home-ai-assistant/internal/watch"
)

const (
	watchTabIcon         = "\U0001F50E"
	watchTabFallbackName = "Watch"
)

type WatchReader interface {
	Watch(ctx context.Context, principalID, id string) (watch.Watch, bool, error)
	SetSummaryMessage(ctx context.Context, principalID, id string, messageID int64) error
}

type WatchFeeds interface {
	SummarizeWatch(ctx context.Context, principalID string, chatID int64, watchID string)
}

var _ WatchFeeds = (*Tabs)(nil)

func (s *Tabs) SummarizeWatch(ctx context.Context, principalID string, chatID int64, watchID string) {
	s.summarize(ctx, thread.ObjectWatch, principalID, chatID, watchID)
}

// A watch of any other kind is unknown here, so its alerts resolve to their feed and it never gets
// a tab. The tab of a removed watch stays until the user closes it.
func watchKind(watches WatchReader) objectKind {
	return objectKind{
		kind: thread.ObjectWatch, icon: watchTabIcon, fallbackName: watchTabFallbackName,
		event: "telegram.watch_tab", idKey: "watch_id",
		load: func(ctx context.Context, principalID, id string) (tabObject, bool, error) {
			found, known, err := watches.Watch(ctx, principalID, id)
			if err != nil || !known || found.Kind != watch.KindAgent {
				return tabObject{}, false, err
			}
			return tabObject{
				ID: found.ID, Title: found.Label(), SummaryMessageID: found.SummaryMessageID,
				Open: true, Summary: clipUnits(watch.SummaryIn(locale.From(ctx), found), messageLimit),
			}, true, nil
		},
		setSummary: watches.SetSummaryMessage,
	}
}

type WatchNotifier struct {
	Chats TripChats
	// Nil leaves watches without tabs of their own.
	Feeds WatchFeeds
}

var _ watch.Tabs = WatchNotifier{}

func (n WatchNotifier) WatchChanged(ctx context.Context, principalID, watchID string) {
	if n.Feeds == nil || n.Chats == nil {
		return
	}
	chatID, found, err := n.Chats.ResolveActiveChat(ctx, principalID)
	if err != nil || !found {
		return
	}
	n.Feeds.SummarizeWatch(ctx, principalID, chatID, watchID)
}
