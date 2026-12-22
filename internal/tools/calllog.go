package tools

import (
	"context"
	"sync"
	"time"
)

// A run's budget allows far fewer calls.
const maximumLoggedCalls = 256

// Learned from the tool calls themselves rather than from what the model reports.
type CallLog struct {
	mu        sync.Mutex
	exhausted bool
	newest    time.Time
	calls     map[string]CallRecord
	opened    map[openedKey]OpenedMessage
}

type openedKey struct{ account, id string }

// The label can be private, so it never reaches a log or telemetry.
type CallRecord struct {
	Outcome string
	Label   string
}

type callLogKey struct{}

func WithCallLog(ctx context.Context, log *CallLog) context.Context {
	return context.WithValue(ctx, callLogKey{}, log)
}

func CallLogFrom(ctx context.Context) *CallLog {
	log, _ := ctx.Value(callLogKey{}).(*CallLog)
	return log
}

// Learned from the message itself rather than from what the model reports.
type OpenedMessage struct {
	// When the mailbox received it, zero when unknown.
	Received time.Time
	Unread   bool
	// Lowercase, empty when the message has no single readable sender.
	From string
	// The first address of the To header, lowercase, empty when it names none.
	To       string
	ThreadID string
	// Taken from the mailbox's own authentication check, for the sender's domain.
	DMARCPass bool
}

// A zero received time leaves the newest receipt time alone.
func (l *CallLog) ReadMessage(account, id string, received time.Time, unread bool) {
	l.Read(account, id, OpenedMessage{Received: received, Unread: unread})
}

func (l *CallLog) Read(account, id string, message OpenedMessage) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if !message.Received.IsZero() && message.Received.After(l.newest) {
		l.newest = message.Received
	}
	key := openedKey{account: account, id: id}
	if l.opened == nil {
		l.opened = make(map[openedKey]OpenedMessage)
	}
	if _, kept := l.opened[key]; !kept && len(l.opened) >= maximumLoggedCalls {
		return
	}
	l.opened[key] = message
}

func (l *CallLog) Opened(account, id string) (unread bool, found bool) {
	message, found := l.Message(account, id)
	return message.Unread, found
}

func (l *CallLog) Message(account, id string) (OpenedMessage, bool) {
	if l == nil {
		return OpenedMessage{}, false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	message, found := l.opened[openedKey{account: account, id: id}]
	return message, found
}

func (l *CallLog) refused() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.exhausted = true
}

// A call without an id cannot be matched to its events, so it is not kept.
func (l *CallLog) record(id, outcome, label string) {
	if id == "" {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.calls == nil {
		l.calls = make(map[string]CallRecord)
	}
	if _, kept := l.calls[id]; !kept && len(l.calls) >= maximumLoggedCalls {
		return
	}
	l.calls[id] = CallRecord{Outcome: outcome, Label: label}
}

func (l *CallLog) Call(id string) (CallRecord, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	record, found := l.calls[id]
	return record, found
}

func (l *CallLog) Exhausted() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.exhausted
}

func (l *CallLog) NewestRead() time.Time {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.newest
}

func (l *CallLog) NewestReadWhere(keep func(account, id string) bool) time.Time {
	if l == nil {
		return time.Time{}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	var newest time.Time
	for key, message := range l.opened {
		if message.Received.After(newest) && keep(key.account, key.id) {
			newest = message.Received
		}
	}
	return newest
}
