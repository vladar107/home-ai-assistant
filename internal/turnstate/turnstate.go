// Memory-only by design: a restart forgets it, and pending approvals expire on restart anyway.
package turnstate

import (
	"strings"
	"sync"
	"time"
)

const (
	Window      = 30 * time.Minute
	MaxMessages = 2
	// The question a user answers is usually at the end of a reply. A reader scrubs the reply and
	// keeps a much shorter end of it, so a fragment this cut leaves at the start never leaves the
	// process.
	MaxReplyRunes = 4000
)

const (
	RoleUser      = "user"
	RoleAssistant = "assistant"
)

type Line struct {
	Role string
	Text string
}

type Level int

const (
	LevelNone Level = iota
	LevelExposed
	LevelSuspicious
)

type message struct {
	text string
	at   time.Time
	// seq orders messages and replies recorded within the same clock reading.
	seq uint64
}

type exchange struct {
	messages []message
	reply    message
}

// Exposure is per principal rather than per tab: outside content one tab read can still steer what
// the principal does in another.
type entry struct {
	exchanges  map[int64]*exchange
	exposedAt  time.Time
	suspicious time.Time
}

// Tool calls of one turn may run in parallel, so it must be safe for concurrent use.
type Registry struct {
	now func() time.Time

	mu         sync.Mutex
	principals map[string]*entry
	seq        uint64
}

func New(now func() time.Time) *Registry {
	if now == nil {
		now = time.Now
	}
	return &Registry{now: now, principals: make(map[string]*entry)}
}

func (r *Registry) RecordMessage(principalID string, threadID int64, text string) {
	if strings.TrimSpace(text) == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now()
	r.pruneLocked(now)
	e := r.exchangeLocked(principalID, threadID)
	r.seq++
	e.messages = append(e.messages, message{text: text, at: now, seq: r.seq})
	if len(e.messages) > MaxMessages {
		e.messages = e.messages[len(e.messages)-MaxMessages:]
	}
}

// Cuts at a line start, so it never splits a path or address for the scrubber to miss.
func (r *Registry) RecordReply(principalID string, threadID int64, text string) {
	if strings.TrimSpace(text) == "" {
		return
	}
	if runes := []rune(text); len(runes) > MaxReplyRunes {
		text = string(runes[len(runes)-MaxReplyRunes:])
		if _, rest, found := strings.Cut(text, "\n"); found {
			text = rest
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now()
	r.pruneLocked(now)
	r.seq++
	r.exchangeLocked(principalID, threadID).reply = message{text: text, at: now, seq: r.seq}
}

func (r *Registry) RecentMessages(principalID string, threadID int64) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.pruneLocked(r.now())
	e := r.findLocked(principalID, threadID)
	if e == nil {
		return nil
	}
	texts := make([]string, 0, len(e.messages))
	for _, m := range e.messages {
		texts = append(texts, m.text)
	}
	return texts
}

func (r *Registry) RecentExchange(principalID string, threadID int64) []Line {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.pruneLocked(r.now())
	e := r.findLocked(principalID, threadID)
	if e == nil {
		return nil
	}
	lines := make([]Line, 0, len(e.messages)+1)
	pending := e.reply.text != ""
	for _, m := range e.messages {
		if pending && e.reply.seq < m.seq {
			lines = append(lines, Line{Role: RoleAssistant, Text: e.reply.text})
			pending = false
		}
		lines = append(lines, Line{Role: RoleUser, Text: m.text})
	}
	if pending {
		lines = append(lines, Line{Role: RoleAssistant, Text: e.reply.text})
	}
	return lines
}

func (r *Registry) MarkExposed(principalID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now()
	r.pruneLocked(now)
	r.entryLocked(principalID).exposedAt = now
}

func (r *Registry) MarkSuspicious(principalID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now()
	r.pruneLocked(now)
	e := r.entryLocked(principalID)
	e.exposedAt = now
	e.suspicious = now
}

func (r *Registry) Exposure(principalID string) Level {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.pruneLocked(r.now())
	e, ok := r.principals[principalID]
	switch {
	case !ok:
		return LevelNone
	case !e.suspicious.IsZero():
		return LevelSuspicious
	case !e.exposedAt.IsZero():
		return LevelExposed
	}
	return LevelNone
}

func (r *Registry) entryLocked(principalID string) *entry {
	e, ok := r.principals[principalID]
	if !ok {
		e = &entry{exchanges: make(map[int64]*exchange)}
		r.principals[principalID] = e
	}
	return e
}

func (r *Registry) exchangeLocked(principalID string, threadID int64) *exchange {
	e := r.entryLocked(principalID)
	x, ok := e.exchanges[threadID]
	if !ok {
		x = &exchange{}
		e.exchanges[threadID] = x
	}
	return x
}

func (r *Registry) findLocked(principalID string, threadID int64) *exchange {
	e, ok := r.principals[principalID]
	if !ok {
		return nil
	}
	return e.exchanges[threadID]
}

// Runs on every access, which keeps memory bounded without a background sweeper.
func (r *Registry) pruneLocked(now time.Time) {
	cutoff := now.Add(-Window)
	for id, e := range r.principals {
		for threadID, x := range e.exchanges {
			kept := x.messages[:0]
			for _, m := range x.messages {
				if m.at.After(cutoff) {
					kept = append(kept, m)
				}
			}
			x.messages = kept
			if !x.reply.at.After(cutoff) {
				x.reply = message{}
			}
			if len(x.messages) == 0 && x.reply.text == "" {
				delete(e.exchanges, threadID)
			}
		}
		if !e.exposedAt.After(cutoff) {
			e.exposedAt = time.Time{}
		}
		if !e.suspicious.After(cutoff) {
			e.suspicious = time.Time{}
		}
		if len(e.exchanges) == 0 && e.exposedAt.IsZero() && e.suspicious.IsZero() {
			delete(r.principals, id)
		}
	}
}
