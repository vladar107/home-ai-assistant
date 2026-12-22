package assistantmail

import (
	"context"
	"time"
)

type Direction string

const (
	DirectionIn  Direction = "in"
	DirectionOut Direction = "out"
)

type Route struct {
	GmailID      string
	PrincipalID  string
	ThreadID     string
	Direction    Direction
	InternalDate time.Time
	Spam         bool
	RecordedAt   time.Time
	// Zero until the principal has been told about an incoming message.
	NotifiedAt time.Time
}

type SwitchState struct {
	Enabled bool
	// Mail Gmail received before this is never announced.
	OnSince time.Time
	// Zero while the principal has never chosen.
	ChangedAt time.Time
}

type Repository interface {
	// An id that was already seen changes nothing and reports fresh as false; a message with no
	// routes is still recorded.
	RecordSeen(ctx context.Context, gmailID string, internalDate time.Time, routes []Route) (fresh bool, err error)
	// Recorded even when the message was already seen.
	RecordSent(ctx context.Context, gmailID, threadID, principalID string, internalDate, at time.Time) error
	PrincipalsForThread(ctx context.Context, threadID string) ([]string, error)
	NewestSeenInternalDate(ctx context.Context) (time.Time, bool, error)
	Seen(ctx context.Context, gmailID string) (bool, error)
	HistoryCursor(ctx context.Context) (string, bool, error)
	// An expired cursor is recovered from this point when no dated message was seen.
	HistoryCursorSavedAt(ctx context.Context) (time.Time, bool, error)
	SaveHistoryCursor(ctx context.Context, historyID string) error
	// Spam routes are included; the caller decides how to show them.
	PendingNotices(ctx context.Context, principalID string, limit int) ([]Route, error)
	MarkNotified(ctx context.Context, principalID string, gmailIDs []string, at time.Time) error
	MarkNotifiedBefore(ctx context.Context, principalID string, before time.Time, at time.Time) error
	ListMailRoutes(ctx context.Context, principalID string, limit int) ([]Route, error)
	ListThreadRoutes(ctx context.Context, principalID, threadID string, limit int) ([]Route, error)
	// Another principal's route is not found.
	Route(ctx context.Context, principalID, gmailID string) (Route, bool, error)
	MailSwitchState(ctx context.Context, principalID string) (SwitchState, bool, error)
	SaveMailSwitchState(ctx context.Context, principalID string, state SwitchState, at time.Time) error
	IntegrationSwitchChangedAt(ctx context.Context, principalID, integration string) (time.Time, bool, error)
	// Starting the same sendID again is allowed and not counted twice.
	StartSend(ctx context.Context, principalID, sendID string, dayStart, dayEnd time.Time, limit int, at time.Time) (allowed bool, err error)
	RecordContacts(ctx context.Context, principalID string, addresses []string, at time.Time) error
	// The returned addresses are lowercase.
	KnownContacts(ctx context.Context, principalID string, addresses []string) ([]string, error)
	// The route may belong to any principal.
	FirstThreadRoute(ctx context.Context, threadID string) (Route, bool, error)
	// A thread takes one routine reply ever. Every limit is checked and counted in one transaction.
	StartRoutineReply(ctx context.Context, start RoutineStart) (RoutineVerdict, error)
	// Includes replies that may have been sent: the send failed in a way that leaves it unknown,
	// such as a timeout or a restart, or the record never finished.
	UnreportedRoutineReplies(ctx context.Context, principalID string) ([]RoutineReply, error)
	MarkRoutineRepliesReported(ctx context.Context, principalID string, sendIDs []string, at time.Time) error
}

type RoutineStart struct {
	PrincipalID string
	ThreadID    string
	// The ID of the reply's approval record, which also counts it as a send.
	SendID     string
	DayStart   time.Time
	DayEnd     time.Time
	DailyLimit int
	SendLimit  int
	At         time.Time
}

type RoutineVerdict string

const (
	RoutineAllowed       RoutineVerdict = ""
	RoutineThreadReplied RoutineVerdict = "thread"
	RoutineDailyLimit    RoutineVerdict = "day"
	RoutineSendLimit     RoutineVerdict = "send"
)

// Uncertain marks a reply that may or may not have gone out.
type RoutineReply struct {
	SendID    string
	ThreadID  string
	Arguments []byte
	StartedAt time.Time
	Uncertain bool
}
