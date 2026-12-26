package watch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/vladar107/home-ai-assistant/internal/clip"
	"github.com/vladar107/home-ai-assistant/internal/locale"
	"github.com/vladar107/home-ai-assistant/internal/localtime"
	"github.com/vladar107/home-ai-assistant/internal/notify"
	"github.com/vladar107/home-ai-assistant/internal/personal"
	"github.com/vladar107/home-ai-assistant/internal/prompt"
	"github.com/vladar107/home-ai-assistant/internal/turn"
)

const (
	maximumAgentChecks = 2
	// A result can go uncollected when its watch was paused, muted, or deleted while the check ran.
	agentResultLifetime = 10 * time.Minute
	agentWaitLifetime   = 2 * AgentPollInterval

	maximumValueRunes    = 200
	maximumHeadlineRunes = 300
	maximumDetailsRunes  = 1000

	maximumLinks            = 5
	maximumLinkAddressRunes = 200
	maximumLinkTitleRunes   = 60
	linkMarker              = "🔗 "
	linkSeparator           = ": "
	linkMarkup              = "`[]()"
	linkBreaks              = `"<>|`
	linkEndings             = ".,;:!?"

	agentMet   = "met"
	agentUnmet = "unmet"
	// The watch's state is stored without the user's own saved details.
	withheldValue = "withheld: it held the user's own saved details"

	checkTraceKind = "check"
	codeTraceKind  = "watch"
)

type CheckRunner interface {
	RunCheck(ctx context.Context, principalID, message string) (turn.ScheduledReply, error)
}

type AgentConfig struct {
	Now func() time.Time
	// Lets the service collect the result at once rather than at its next tick.
	Finished func()
	// A reported value is stored without the user's own saved details.
	Details personal.Reader
	Logger  *slog.Logger
}

// A turn takes far longer than a code check, so Evaluate starts a due check and returns ErrSkip,
// and the first Evaluate after it finishes returns what it found.
type AgentEvaluator struct {
	runner   CheckRunner
	now      func() time.Time
	finished func()
	details  personal.Reader
	logger   *slog.Logger

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup

	mu      sync.Mutex
	running map[string]string
	// Due watches that could not start, by principal and then by watch.
	waiting map[string]map[string]agentWait
	results map[string]agentResult
}

// Version is the watch's UpdatedAt when the check started, so a check of a watch edited since is
// thrown away.
type agentResult struct {
	version     time.Time
	finishedAt  time.Time
	observation Observation
	err         error
}

type agentWait struct {
	since time.Time
	seen  time.Time
}

var (
	_ Evaluator = (*AgentEvaluator)(nil)
	_ Stopper   = (*AgentEvaluator)(nil)
)

func NewAgentEvaluator(runner CheckRunner, cfg AgentConfig) (*AgentEvaluator, error) {
	if runner == nil {
		return nil, fmt.Errorf("agent watch runner is required")
	}
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	finished := cfg.Finished
	if finished == nil {
		finished = func() {}
	}
	logger := cfg.Logger
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &AgentEvaluator{
		runner:   runner,
		now:      now,
		finished: finished,
		details:  cfg.Details,
		logger:   logger,
		ctx:      ctx,
		cancel:   cancel,
		running:  make(map[string]string),
		waiting:  make(map[string]map[string]agentWait),
		results:  make(map[string]agentResult),
	}, nil
}

func (e *AgentEvaluator) Evaluate(ctx context.Context, principalID string, watch Watch, occurrence Occurrence) (Observation, error) {
	if watch.Check == nil {
		return Observation{}, fmt.Errorf("the agent watch has no check")
	}
	now := e.now()
	e.mu.Lock()
	defer e.mu.Unlock()
	for id, result := range e.results {
		if now.Sub(result.finishedAt) > agentResultLifetime {
			delete(e.results, id)
		}
	}
	if result, done := e.results[watch.ID]; done {
		delete(e.results, watch.ID)
		if result.version.Equal(watch.UpdatedAt) {
			return result.observation, result.err
		}
	}
	if !occurrence.Checked.IsZero() && now.Sub(occurrence.Checked) < watch.Check.interval()-checkSlack {
		return Observation{}, ErrSkip
	}
	if e.running[principalID] == watch.ID {
		return Observation{}, ErrSkip
	}
	if e.running[principalID] != "" || len(e.running) >= maximumAgentChecks || e.ctx.Err() != nil || e.behind(principalID, watch.ID, now) {
		e.wait(principalID, watch.ID, now)
		return Observation{}, ErrSkip
	}
	delete(e.waiting[principalID], watch.ID)
	e.running[principalID] = watch.ID
	message := checkMessage(watch, occurrence.Previous, now)
	e.wg.Add(1)
	go e.run(locale.From(ctx), principalID, watch, occurrence.Previous, message)
	return Observation{}, ErrSkip
}

func (e *AgentEvaluator) wait(principalID, watchID string, now time.Time) {
	if e.waiting[principalID] == nil {
		e.waiting[principalID] = make(map[string]agentWait)
	}
	entry, known := e.waiting[principalID][watchID]
	if !known {
		entry.since = now
	}
	entry.seen = now
	e.waiting[principalID][watchID] = entry
}

// Without it, watches due again as soon as they finish would keep the others from ever starting. A
// watch no longer asked about, such as a paused one, loses its place.
func (e *AgentEvaluator) behind(principalID, watchID string, now time.Time) bool {
	waiting := e.waiting[principalID]
	maps.DeleteFunc(waiting, func(_ string, entry agentWait) bool { return now.Sub(entry.seen) > agentWaitLifetime })
	since := now
	if entry, known := waiting[watchID]; known {
		since = entry.since
	}
	for id, entry := range waiting {
		if id != watchID && entry.since.Before(since) {
			return true
		}
	}
	return false
}

func (e *AgentEvaluator) run(language locale.Language, principalID string, watch Watch, previous, message string) {
	defer e.wg.Done()
	// Without a trace key the check fails rather than raise an alert that would be explained as
	// written by code.
	var observation Observation
	id, err := turn.NewID()
	if err == nil {
		key := checkTraceKind + "/" + id
		ctx := turn.WithTraceKey(locale.With(notify.With(e.ctx, notify.Routine), language), key)
		if !watch.OutsideAt.IsZero() {
			ctx = turn.WithUntrustedInstruction(ctx)
		}
		var reply turn.ScheduledReply
		if reply, err = e.runner.RunCheck(ctx, principalID, message); err == nil {
			observation, err = e.observe(ctx, principalID, watch, previous, reply)
			observation.Trace = key
		}
	}
	e.mu.Lock()
	delete(e.running, principalID)
	if e.ctx.Err() == nil {
		e.results[watch.ID] = agentResult{version: watch.UpdatedAt, finishedAt: e.now(), observation: observation, err: err}
	}
	e.mu.Unlock()
	e.finished()
}

func (e *AgentEvaluator) Stop(ctx context.Context) error {
	e.cancel()
	done := make(chan struct{})
	go func() {
		e.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func checkMessage(watch Watch, previous string, now time.Time) string {
	last := "none yet"
	if _, value, found := strings.Cut(previous, "|"); found && value != "" {
		last = value
	}
	return prompt.WatchCheck(watch.Target.Name, now, localtime.SavedZone(watch.Zone), fmt.Sprintf(
		"Check: %s\nTell the user when: %s\nValue last reported: %s\n\n"+
			"End your reply with one JSON object and nothing after it: "+
			`{"met": true or false, "value": "the short value the condition is about, such as a price, a sender, or a date", "headline": "one line for the user saying what you found", "details": "optional short text, such as where you found it", "links": [{"title": "a short name of the item", "url": "its https address"}]}. `+
			"In links give the page of each item you found, at most five, each address copied exactly from a tool result of this run; leave links out when no tool returned an address. "+
			`If you cannot do the check, such as when a tool is missing or a page does not load, end instead with {"error": "what failed"}.`,
		watch.Check.Instruction, watch.Check.Condition, last,
	))
}

type verdict struct {
	Met      *bool  `json:"met"`
	Value    string `json:"value"`
	Headline string `json:"headline"`
	Details  string `json:"details"`
	// Links stays raw so that a malformed list or entry is dropped rather than failing the check.
	Links json.RawMessage `json:"links"`
	Error string          `json:"error"`
}

// A failed read of the saved details fails the check, so no value is stored unchecked.
func (e *AgentEvaluator) observe(ctx context.Context, principalID string, watch Watch, previous string, reply turn.ScheduledReply) (Observation, error) {
	var details personal.Details
	if e.details != nil {
		var err error
		if details, err = e.details.PersonalDetails(ctx, principalID); err != nil {
			return Observation{}, fmt.Errorf("read personal details: %w", err)
		}
	}
	observation, err := observe(watch, previous, reply, details)
	if err == nil && strings.HasSuffix(observation.State, "|"+withheldValue) {
		e.logger.InfoContext(ctx, "watch.check.value_withheld", "principal_id", principalID, "watch_id", watch.ID,
			"reason", "the reported value holds the user's own saved details")
	}
	return observation, err
}

// A changed value is stored silently so it is there for the next check's message; a change between
// met and unmet is never silent.
func observe(watch Watch, previous string, reply turn.ScheduledReply, details personal.Details) (Observation, error) {
	if reply.ErrorKind != "" {
		return Observation{}, &UpstreamError{Service: "model", Err: fmt.Errorf("the check turn failed: %s", reply.ErrorKind)}
	}
	found, err := parseVerdict(reply.Text)
	if err != nil {
		return Observation{}, err
	}
	if found.Error != "" {
		return Observation{}, fmt.Errorf("the check could not be done: %s", clip.Runes(found.Error, maximumHeadlineRunes))
	}
	met := *found.Met
	key := agentUnmet
	if met {
		key = agentMet
	}
	value := clip.Runes(strings.ToLower(strings.Join(strings.Fields(found.Value), " ")), maximumValueRunes)
	if details.Contains(found.Value) {
		value = withheldValue
	}
	state := key + "|" + value
	previousKey, _, _ := strings.Cut(previous, "|")
	observation := Observation{
		State:     state,
		Triggered: met,
		Headline:  unmarked(clip.Runes(strings.TrimSpace(found.Headline), maximumHeadlineRunes)),
		Links:     linkLines(found.Links),
		Private:   reply.Private,
		Silent:    previous != "" && previousKey == key && !(met && wanted(watch, TriggerChange)),
	}
	if details := unmarked(clip.Runes(strings.TrimSpace(found.Details), maximumDetailsRunes)); details != "" {
		observation.Details = []string{details}
	}
	if met && observation.Headline == "" {
		return Observation{}, fmt.Errorf("the check's answer has no headline")
	}
	return observation, nil
}

var (
	asteriskRun = regexp.MustCompile(`\*{2,}`)
	// Finds what a chat client links on its own, taking a domain widely as any dot between a
	// letter, digit, or hyphen and two letters.
	addressLike = regexp.MustCompile(`(?i)://|(^|\s)www\.|[\p{L}\p{N}-]\.\p{L}{2,}`)
)

// Whatever is malformed is dropped, since a check that found something must still alert.
func linkLines(raw json.RawMessage) []string {
	var entries []json.RawMessage
	if json.Unmarshal(raw, &entries) != nil {
		return nil
	}
	var lines []string
	for _, entry := range entries {
		var link struct {
			Title any    `json:"title"`
			URL   string `json:"url"`
		}
		if len(lines) == maximumLinks {
			break
		}
		if json.Unmarshal(entry, &link) != nil {
			continue
		}
		address := strings.TrimSpace(link.URL)
		host, valid := linkHost(address)
		if !valid {
			continue
		}
		title, _ := link.Title.(string)
		lines = append(lines, linkMarker+linkTitle(title, host)+linkSeparator+address)
	}
	return lines
}

// Telegram ends the link it makes of a written-out address at some characters, so an address
// holding one of those, or ending in punctuation, would open another page than the one shown.
func linkHost(address string) (string, bool) {
	if utf8.RuneCountInString(address) > maximumLinkAddressRunes || strings.ContainsAny(address, linkMarkup+linkBreaks) ||
		strings.Contains(address, "**") || strings.ContainsFunc(address, func(r rune) bool { return !unicode.IsGraphic(r) || unicode.IsSpace(r) }) ||
		strings.TrimRight(address, linkEndings) != address {
		return "", false
	}
	parsed, err := url.Parse(address)
	if err != nil || parsed.Scheme != "https" || parsed.User != nil {
		return "", false
	}
	host := parsed.Hostname()
	if host == "" || strings.ContainsFunc(host, func(r rune) bool { return r > unicode.MaxASCII }) {
		return "", false
	}
	return host, true
}

// Telegram would make a second link of a title that reads as an address, so the host stands in for
// it.
func linkTitle(title, host string) string {
	title = strings.Map(func(r rune) rune {
		switch {
		case unicode.IsSpace(r):
			return ' '
		case !unicode.IsGraphic(r), strings.ContainsRune(linkMarkup, r):
			return -1
		}
		return r
	}, title)
	title = strings.Join(strings.Fields(asteriskRun.ReplaceAllString(title, "")), " ")
	if title == "" || addressLike.MatchString(title) {
		title = host
	}
	return clip.Runes(title, maximumLinkTitleRunes)
}

func isLinkLine(line string) bool {
	rest, marked := strings.CutPrefix(line, linkMarker)
	separator := strings.LastIndex(rest, linkSeparator)
	if !marked || separator < 0 {
		return false
	}
	host, valid := linkHost(rest[separator+len(linkSeparator):])
	return valid && linkTitle(rest[:separator], host) == rest[:separator]
}

// Only a line that code wrote may be read back as a link line or look like one.
func unmarked(text string) string {
	mark := strings.TrimSpace(linkMarker)
	lines := strings.Split(strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, text), "\n")
	for index, line := range lines {
		for strings.HasPrefix(strings.TrimLeftFunc(line, unicode.IsSpace), mark) {
			line = strings.TrimLeftFunc(line, unicode.IsSpace)[len(mark):]
		}
		lines[index] = line
	}
	return strings.TrimSpace(strings.Join(lines, "\n"))
}

func parseVerdict(text string) (verdict, error) {
	text = strings.TrimSpace(text)
	text = strings.TrimSpace(strings.TrimSuffix(text, "```"))
	end := strings.LastIndex(text, "}")
	if end < 0 {
		return verdict{}, errors.New("the check's reply has no answer object")
	}
	body := text[:end+1]
	for start := strings.LastIndex(body, "{"); start >= 0; start = strings.LastIndex(body[:start], "{") {
		var found verdict
		if err := json.Unmarshal([]byte(body[start:]), &found); err != nil {
			continue
		}
		if found.Met == nil && strings.TrimSpace(found.Error) == "" {
			return verdict{}, errors.New("the check's answer object has neither met nor error")
		}
		found.Error = strings.TrimSpace(found.Error)
		return found, nil
	}
	return verdict{}, errors.New("the check's reply has no valid answer object")
}
