package thread

import (
	"context"
	"slices"
	"strings"
)

type contextKey struct{}

// Apart from contextKey, which scopes a lane's attachments, approvals, and exchanges, so a
// scheduled run delivered into a feed tab never reads that tab's conversation.
type deliveryKey struct{}

func With(ctx context.Context, threadID int64) context.Context {
	if threadID <= 0 {
		return context.WithValue(ctx, contextKey{}, int64(0))
	}
	return context.WithValue(ctx, contextKey{}, threadID)
}

func From(ctx context.Context) int64 {
	threadID, _ := ctx.Value(contextKey{}).(int64)
	return threadID
}

// It overrides the tab From names, and only the Telegram client reads it.
func WithDelivery(ctx context.Context, threadID int64) context.Context {
	return context.WithValue(ctx, deliveryKey{}, max(threadID, 0))
}

// The tab is found the first time a send needs it, so a delivery that sends nothing makes no tab.
type Route interface {
	Tab(ctx context.Context) int64
	// It never makes a tab: it returns false when finding the tab would make one.
	Peek(ctx context.Context) (int64, bool)
	Resolved() int64
	// A route finds one replacement at most, and then sends to the main view.
	Replace(ctx context.Context, gone int64, cause error) (int64, bool)
}

func WithRoute(ctx context.Context, route Route) context.Context {
	return context.WithValue(ctx, deliveryKey{}, route)
}

func Delivery(ctx context.Context) (int64, bool) {
	switch delivery := ctx.Value(deliveryKey{}).(type) {
	case int64:
		return delivery, true
	case Route:
		return delivery.Tab(ctx), true
	}
	return 0, false
}

func Peek(ctx context.Context) (int64, bool) {
	if route, set := ctx.Value(deliveryKey{}).(Route); set {
		return route.Peek(ctx)
	}
	threadID, _ := Delivery(ctx)
	return threadID, true
}

func Resolved(ctx context.Context) (int64, bool) {
	if route, set := ctx.Value(deliveryKey{}).(Route); set {
		return route.Resolved(), true
	}
	return Delivery(ctx)
}

func RouteOf(ctx context.Context) (Route, bool) {
	route, set := ctx.Value(deliveryKey{}).(Route)
	return route, set
}

const (
	FeedReminders = "reminders"
	FeedReports   = "reports"
	FeedHome      = "home"
	FeedWatches   = "watches"
	FeedEvents    = "events"
	FeedInbox     = "inbox"
	FeedParcels   = "parcels"
)

func FeedSubject(feed string) string {
	return "feed:" + feed
}

const (
	ObjectTrip    = "trip"
	ObjectProject = "project"
	// The destination is the subject a conversation about any watch has, so a watch of another kind
	// has that subject and no tab.
	ObjectWatch = "watch"
)

var objectKinds = []string{ObjectTrip, ObjectProject, ObjectWatch}

func ObjectKinds() []string { return slices.Clone(objectKinds) }

func ObjectDestination(kind, id string) string {
	return kind + ":" + id
}

func ObjectOf(destination string) (kind, id string, found bool) {
	kind, id, cut := strings.Cut(destination, ":")
	if !cut || id == "" || !slices.Contains(objectKinds, kind) {
		return "", "", false
	}
	return kind, id, true
}

func TripDestination(tripID string) string {
	return ObjectDestination(ObjectTrip, tripID)
}

func TripOf(destination string) (string, bool) {
	return objectOfKind(destination, ObjectTrip)
}

func ProjectDestination(projectID string) string {
	return ObjectDestination(ObjectProject, projectID)
}

func ProjectOf(destination string) (string, bool) {
	return objectOfKind(destination, ObjectProject)
}

func WatchDestination(watchID string) string {
	return ObjectDestination(ObjectWatch, watchID)
}

func objectOfKind(destination, wanted string) (string, bool) {
	kind, id, found := ObjectOf(destination)
	if !found || kind != wanted {
		return "", false
	}
	return id, true
}

// Zero is the main view, which is where everything goes while the bot has tabs off.
type Feeds interface {
	Thread(ctx context.Context, principalID string, chatID int64, feed string) (int64, error)
	// Falls back to the feed when the destination has no tab to offer.
	Destination(ctx context.Context, principalID string, chatID int64, destination, feed string) (int64, error)
	// A tab it makes is named in the language of ctx.
	Route(ctx context.Context, principalID string, chatID int64, destination, feed string) Route
}

type FixedRoute int64

func (r FixedRoute) Tab(context.Context) int64 { return max(int64(r), 0) }

func (r FixedRoute) Peek(context.Context) (int64, bool) { return max(int64(r), 0), true }

func (r FixedRoute) Resolved() int64 { return max(int64(r), 0) }

func (r FixedRoute) Replace(context.Context, int64, error) (int64, bool) {
	return max(int64(r), 0), false
}
