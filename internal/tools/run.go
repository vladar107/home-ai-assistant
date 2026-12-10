package tools

import (
	"context"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/vladar107/home-ai-assistant/internal/outbox"
)

// maximumSeenURLs bounds what one run remembers; a run that reads more links than this can still
// open the ones it saw first.
const maximumSeenURLs = 512

var urlPattern = regexp.MustCompile(`https?://[^\s<>"'\x60]+`)

// Run is what one model run has read: whether text from outside the household or private content
// reached it, and the addresses that text and the run's own instruction named. It is created when
// the run starts and shared by every tool call of that run.
type Run struct {
	mu         sync.Mutex
	external   bool
	suspicious bool
	private    bool
	// userMessage marks a run that answers a message the user wrote, rather than one of ours.
	userMessage bool
	// forwarded marks a run whose user message the user forwarded from someone else.
	forwarded bool
	// reconsider marks a run that looks again at a reply the user marked 👎, sent at reconsidered.
	reconsider   bool
	reconsidered time.Time
	lesson       bool
	reacted      bool
	writeFailed  bool
	withdrew     bool
	seen         map[string]struct{}
	image        outbox.Once
	attributions []Attribution
}

// Attribution is a line a source's terms ask to show wherever the user reads its data, and the
// text, such as its domain, whose presence in a reply already names it.
type Attribution struct {
	Mark string
	Line string
}

// NewRun starts the record of a run whose trusted instruction is the given text: the user's own
// message, a confirmed task brief, or a scheduled job's prompt, never text a tool returned.
func NewRun(instruction string) *Run {
	run := &Run{seen: make(map[string]struct{})}
	run.remember(instruction)
	return run
}

type runKey struct{}

// WithRun attaches a run record to the context tools are collected and called under.
func WithRun(ctx context.Context, run *Run) context.Context {
	return context.WithValue(ctx, runKey{}, run)
}

// RunFrom returns the run record of a call, or nil when the call belongs to no run.
func RunFrom(ctx context.Context) *Run {
	run, _ := ctx.Value(runKey{}).(*Run)
	return run
}

// MarkExternal records that text from outside the household reached the run, and remembers the
// addresses it names.
func (r *Run) MarkExternal(text string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.external = true
	r.remember(text)
}

func (r *Run) remember(text string) {
	for _, address := range urlPattern.FindAllString(text, -1) {
		if len(r.seen) >= maximumSeenURLs {
			return
		}
		r.seen[trimURL(address)] = struct{}{}
	}
}

// External reports whether text from outside the household has reached the run.
func (r *Run) External() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.external
}

// MarkSuspicious records that the screener flagged a result the run read as instructions aimed at
// the assistant.
func (r *Run) MarkSuspicious() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.suspicious = true
}

// Suspicious reports whether the screener flagged a result the run read.
func (r *Run) Suspicious() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.suspicious
}

// MarkPrivate records that Notion page content or NAS file contents reached the run.
func (r *Run) MarkPrivate() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.private = true
}

// Private reports whether Notion page content or NAS file contents have reached the run, so what
// the run reports carries them on.
func (r *Run) Private() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.private
}

// MarkUserMessage records that the run answers a message the user wrote, so tools that act on that
// message are offered. It is set before the run's tools are collected.
func (r *Run) MarkUserMessage() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.userMessage = true
}

// UserMessage reports whether the run answers a message the user wrote.
func (r *Run) UserMessage() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.userMessage
}

// MarkForwarded records that the run's message is one the user forwarded from someone else, so
// tools that read the message as the user's own words refuse it. It is set before the run's tools
// are called.
func (r *Run) MarkForwarded() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.forwarded = true
}

// Forwarded reports whether the run's message is one the user forwarded from someone else.
func (r *Run) Forwarded() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.forwarded
}

// MarkReconsider records that the run looks again at a reply the user marked 👎, sent at sentAt,
// which is zero when unknown. It is set before the run's tools are called.
func (r *Run) MarkReconsider(sentAt time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.reconsider, r.reconsidered = true, sentAt
}

// Reconsider reports whether the run looks again at a reply the user marked 👎, and when that reply
// was sent.
func (r *Run) Reconsider() (time.Time, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.reconsidered, r.reconsider
}

// ClaimLesson reports whether the run may propose its one lesson, claiming it when it may.
func (r *Run) ClaimLesson() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.lesson {
		return false
	}
	r.lesson = true
	return true
}

// ReleaseLesson gives back a claimed lesson whose proposal was not made.
func (r *Run) ReleaseLesson() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.lesson = false
}

// MarkReacted records that the run set a reaction on the user's message.
func (r *Run) MarkReacted() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.reacted = true
}

// Reacted reports whether the run set a reaction on the user's message.
func (r *Run) Reacted() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.reacted
}

// MarkWriteFailed records that a write call of the run ended in an error.
func (r *Run) MarkWriteFailed() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.writeFailed = true
}

// WriteFailed reports whether a write call of the run ended in an error.
func (r *Run) WriteFailed() bool {
	if r == nil {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.writeFailed
}

// MarkWithdrew records that the run withdrew proposals of its own.
func (r *Run) MarkWithdrew() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.withdrew = true
}

// Withdrew reports whether the run withdrew proposals of its own.
func (r *Run) Withdrew() bool {
	if r == nil {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.withdrew
}

// Attribute records that the run read data whose source must be named in its reply; a line already
// recorded is kept once.
func (r *Run) Attribute(mark, line string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, known := range r.attributions {
		if known.Line == line {
			return
		}
	}
	r.attributions = append(r.attributions, Attribution{Mark: mark, Line: line})
}

// Attributed ends the reply with each recorded source line whose mark the reply does not already
// hold, whatever its case, so the source is named even when the model left it out.
func (r *Run) Attributed(reply string) string {
	if r == nil {
		return reply
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	var missing []string
	for _, attribution := range r.attributions {
		if !strings.Contains(strings.ToLower(reply), strings.ToLower(attribution.Mark)) {
			missing = append(missing, attribution.Line)
		}
	}
	if len(missing) == 0 {
		return reply
	}
	return strings.TrimRight(reply, "\n") + "\n\n" + strings.Join(missing, "\n")
}

// Image is the record of the image the run staged for its reply.
func (r *Run) Image() *outbox.Once {
	return &r.image
}

// Seen reports whether the address appeared whole in the run's instruction or in outside text the
// run read.
func (r *Run) Seen(address string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	_, seen := r.seen[address]
	return seen
}

// trimURL drops punctuation that ends the sentence around an address rather than the address. A
// closing bracket stays when the address opened it, as in a wiki title such as Mercury_(planet).
func trimURL(address string) string {
	for address != "" {
		last := address[len(address)-1]
		switch {
		case strings.IndexByte(".,;:!?*", last) >= 0:
		case last == ')' && strings.Count(address, "(") < strings.Count(address, ")"):
		case last == ']' && strings.Count(address, "[") < strings.Count(address, "]"):
		case last == '}' && strings.Count(address, "{") < strings.Count(address, "}"):
		default:
			return address
		}
		address = address[:len(address)-1]
	}
	return address
}
