package tools

import (
	"context"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/vladar107/home-ai-assistant/internal/outbox"
	"github.com/vladar107/home-ai-assistant/internal/tagchars"
)

// A run that reads more links than this can still open the ones it saw first.
const maximumSeenURLs = 512

var urlPattern = regexp.MustCompile(`https?://[^\s<>"'\x60]+`)

type Run struct {
	mu          sync.Mutex
	external    bool
	suspicious  bool
	private     bool
	userMessage bool
	// The user forwarded the message from someone else.
	forwarded bool
	// The run looks again at a reply the user marked 👎, sent at reconsidered.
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

// A source's terms ask to show Line wherever the user reads its data; a reply that already holds
// Mark, such as its domain, already names it.
type Attribution struct {
	Mark string
	Line string
}

// The instruction must be trusted text: the user's own message, a confirmed task brief, or a
// scheduled job's prompt, never text a tool returned.
func NewRun(instruction string) *Run {
	run := &Run{seen: make(map[string]struct{})}
	run.remember(instruction)
	return run
}

type runKey struct{}

func WithRun(ctx context.Context, run *Run) context.Context {
	return context.WithValue(ctx, runKey{}, run)
}

func RunFrom(ctx context.Context) *Run {
	run, _ := ctx.Value(runKey{}).(*Run)
	return run
}

func (r *Run) MarkExternal(text string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.external = true
	r.remember(text)
}

func (r *Run) remember(text string) {
	for _, address := range urlPattern.FindAllString(tagchars.Strip(text), -1) {
		if len(r.seen) >= maximumSeenURLs {
			return
		}
		r.seen[trimURL(address)] = struct{}{}
	}
}

func (r *Run) External() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.external
}

func (r *Run) MarkSuspicious() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.suspicious = true
}

func (r *Run) Suspicious() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.suspicious
}

func (r *Run) MarkPrivate() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.private = true
}

func (r *Run) Private() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.private
}

// Set before the run's tools are collected, since tools that act on the message are offered only
// then.
func (r *Run) MarkUserMessage() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.userMessage = true
}

func (r *Run) UserMessage() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.userMessage
}

// Set before the run's tools are called, since tools that read the message as the user's own words
// must refuse a forwarded one.
func (r *Run) MarkForwarded() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.forwarded = true
}

func (r *Run) Forwarded() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.forwarded
}

// Set before the run's tools are called; sentAt is zero when unknown.
func (r *Run) MarkReconsider(sentAt time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.reconsider, r.reconsidered = true, sentAt
}

func (r *Run) Reconsider() (time.Time, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.reconsidered, r.reconsider
}

func (r *Run) ClaimLesson() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.lesson {
		return false
	}
	r.lesson = true
	return true
}

func (r *Run) ReleaseLesson() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.lesson = false
}

func (r *Run) MarkReacted() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.reacted = true
}

func (r *Run) Reacted() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.reacted
}

func (r *Run) MarkWriteFailed() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.writeFailed = true
}

func (r *Run) WriteFailed() bool {
	if r == nil {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.writeFailed
}

func (r *Run) MarkWithdrew() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.withdrew = true
}

func (r *Run) Withdrew() bool {
	if r == nil {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.withdrew
}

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

// The source must be named even when the model left it out.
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

func (r *Run) Image() *outbox.Once {
	return &r.image
}

func (r *Run) Seen(address string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	_, seen := r.seen[address]
	return seen
}

// A closing bracket stays when the address opened it, as in a wiki title such as Mercury_(planet).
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
