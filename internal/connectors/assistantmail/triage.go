package assistantmail

import (
	"cmp"
	"context"
	"encoding/json"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/vladar107/home-ai-assistant/internal/connectors/gmail"
	"github.com/vladar107/home-ai-assistant/internal/locale"
	"github.com/vladar107/home-ai-assistant/internal/modelreply"
	"github.com/vladar107/home-ai-assistant/internal/notify"
	"github.com/vladar107/home-ai-assistant/internal/prompt"
	"github.com/vladar107/home-ai-assistant/internal/tools"
)

// A failed run comes back as its error kind; an error means ctx ended.
type Checker interface {
	RunConfined(ctx context.Context, principalID, message string, scope tools.Scope) (text, errorKind string, err error)
}

const (
	// Threads past this wait for the next poll.
	triageThreads      = 10
	triageBudget       = 12
	maximumTriageBytes = 16 << 10
	maximumWhyRunes    = 200
	// Keeps a flood of threads from spending the principal's subscription; past it, new mail is
	// listed untriaged.
	maximumDailyRuns = 30
	runWindow        = 24 * time.Hour
)

// A reason written from a stranger's mail must not carry a link or a domain into the notice.
var webText = regexp.MustCompile(`(?i)[a-z][a-z0-9+.-]*://|\bwww\.|\b[a-z0-9-]+(?:\.[a-z0-9-]+)*\.[a-z]{2,}\b`)

const (
	triageSilent   = "silent"
	triageNotified = "notified"
	triageFallback = "fallback"
	triageFailed   = "failed"
	triageCapped   = "capped"
)

type verdict uint8

const (
	verdictSilent verdict = iota
	verdictNeeds
	verdictUnsorted
)

type decision struct {
	verdict verdict
	why     string
	forced  bool
	refusal locale.Text
}

// triageMu guards running; the rest is touched only by the principal's one running triage.
type triageState struct {
	running bool
	// Kept until the mail is settled, so a notice that failed is sent again without running the
	// model again.
	decided        map[string]decision
	failures       int
	headerFailures map[string]int
	runs           []time.Time
	// Makes undelivered routine replies wait for the next notice of new mail instead of being tried
	// again every poll.
	repliesHeld bool
}

func (state *triageState) allowRun(now time.Time) bool {
	state.runs = slices.DeleteFunc(state.runs, func(at time.Time) bool { return !at.After(now.Add(-runWindow)) })
	if len(state.runs) >= maximumDailyRuns {
		return false
	}
	state.runs = append(state.runs, now)
	return true
}

type readIDs struct {
	mu  sync.Mutex
	ids map[string]bool
}

func (r *readIDs) add(id string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.ids[id] = true
}

func (r *readIDs) has(id string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.ids[id]
}

// Mail that arrives while a triage runs waits for a later poll.
func (s *Service) startTriage(ctx context.Context) {
	for _, principal := range s.principals() {
		if !s.observed[principal].Enabled {
			continue
		}
		s.triageMu.Lock()
		state := s.triages[principal]
		if state == nil {
			state = &triageState{decided: make(map[string]decision), headerFailures: make(map[string]int)}
			s.triages[principal] = state
		}
		if state.running {
			s.triageMu.Unlock()
			continue
		}
		state.running = true
		s.triageWG.Add(1)
		s.triageMu.Unlock()
		go func() {
			defer s.triageWG.Done()
			s.triage(ctx, principal, state)
			s.triageMu.Lock()
			state.running = false
			s.triageMu.Unlock()
		}()
	}
}

func (s *Service) WaitTriage(ctx context.Context) error {
	triaged := make(chan struct{})
	go func() {
		s.triageWG.Wait()
		close(triaged)
	}()
	select {
	case <-triaged:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *Service) triage(ctx context.Context, principalID string, state *triageState) {
	outcome, err := s.triageTo(ctx, principalID, state)
	if ctx.Err() != nil {
		return
	}
	if outcome != "" {
		s.telemetry.RecordAssistantMailNotice(ctx, outcome)
	}
	if err != nil {
		s.logger.WarnContext(ctx, "assistant_mail.notice.failed", "principal_id", principalID, "outcome", outcome, "error", err)
	}
}

// Spam is settled unseen. Mail is settled without a notice when the principal has no active chat,
// the chat refuses the bot, or the notice failed abandonAfter polls in a row.
func (s *Service) triageTo(ctx context.Context, principalID string, state *triageState) (string, error) {
	pending, err := s.repository.PendingNotices(ctx, principalID, pendingRead)
	if err != nil {
		return noticeFailed, err
	}
	state.keepOnly(pending)
	if len(pending) == 0 {
		replies, err := s.repository.UnreportedRoutineReplies(ctx, principalID)
		if err != nil {
			return noticeFailed, err
		}
		if len(replies) == 0 || state.repliesHeld {
			state.failures = 0
			return "", nil
		}
	}
	chatID, found, err := s.chats.ResolveActiveChat(ctx, principalID)
	if err != nil {
		return noticeFailed, err
	}
	if !found {
		clear(state.decided)
		state.failures, state.repliesHeld = 0, true
		return s.settle(ctx, principalID, routeIDs(pending), noticeNoChat)
	}
	ctx, err = locale.ForPrincipal(ctx, s.languages, principalID)
	if err != nil {
		s.logger.WarnContext(ctx, "assistant_mail.language.load_failed", "principal_id", principalID, "error", err)
	}
	var spam []string
	var threads [][]Route
	threadIndex := make(map[string]int)
	for _, route := range pending {
		if route.Spam {
			spam = append(spam, route.GmailID)
			continue
		}
		if _, decided := state.decided[route.GmailID]; decided {
			continue
		}
		key := cmp.Or(route.ThreadID, route.GmailID)
		index, found := threadIndex[key]
		if !found {
			index = len(threads)
			threadIndex[key] = index
			threads = append(threads, nil)
		}
		threads[index] = append(threads[index], route)
	}
	if len(spam) > 0 {
		if outcome, err := s.settle(ctx, principalID, spam, ""); err != nil {
			return outcome, err
		}
	}
	if s.checker == nil {
		for _, routes := range threads {
			leaveUnsorted(state, routeIDs(routes))
		}
		threads = nil
	}
	for _, routes := range threads[:min(len(threads), triageThreads)] {
		if err := s.decide(ctx, principalID, routes, state); err != nil {
			return noticeFailed, err
		}
	}
	notice, silent, err := s.buildNotice(ctx, principalID, pending, state)
	if err != nil {
		return noticeFailed, err
	}
	if outcome, err := s.settleDecided(ctx, principalID, silent, "", state); err != nil {
		return outcome, err
	}
	if notice.listed() == 0 {
		return s.settleDecided(ctx, principalID, notice.covered, "", state)
	}
	// Triage can take minutes, so the switch and the chat are read again: mail of a switch turned
	// off meanwhile is settled, as turning it on again would settle it unannounced.
	enabled, err := s.switches.Enabled(ctx, principalID, Switch)
	if err != nil {
		return noticeFailed, err
	}
	if !enabled {
		state.failures = 0
		return s.settleDecided(ctx, principalID, notice.covered, noticeSwitchedOff, state)
	}
	if chatID, found, err = s.chats.ResolveActiveChat(ctx, principalID); err != nil {
		return noticeFailed, err
	}
	if !found {
		state.failures, state.repliesHeld = 0, true
		return s.settleDecided(ctx, principalID, notice.covered, noticeNoChat, state)
	}
	if err := s.sender.SendPlainReply(notify.With(ctx, notify.Routine), chatID, 0, s.noticeText(ctx, &notice)); err != nil {
		if ctx.Err() != nil {
			return noticeFailed, err
		}
		outcome := noticeBlocked
		if !isPermanent(err) {
			if state.failures++; state.failures < abandonAfter {
				return noticeFailed, err
			}
			outcome = noticeAbandoned
		}
		state.failures = 0
		state.repliesHeld = len(notice.covered) == 0
		s.logger.WarnContext(ctx, "assistant_mail.notice.dropped", "principal_id", principalID, "outcome", outcome, "error", err)
		return s.settleDecided(ctx, principalID, notice.covered, outcome, state)
	}
	state.failures, state.repliesHeld = 0, false
	if s.notices != nil {
		s.notices.keep(principalID, s.turnNotice(notice))
	}
	// The notice is in the chat, so marking its mail and its replies outlives a shutdown that has
	// begun; otherwise the next poll announces them again.
	storeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), noticeStoreTimeout)
	defer cancel()
	if err := s.repository.MarkRoutineRepliesReported(storeCtx, principalID, notice.replyIDs(), s.now()); err != nil {
		s.logger.WarnContext(ctx, "assistant_mail.routine.unmarked", "principal_id", principalID, "error", err)
	}
	return s.settleDecided(storeCtx, principalID, notice.covered, noticeSent, state)
}

func (s *Service) buildNotice(ctx context.Context, principalID string, pending []Route, state *triageState) (pendingNotice, []string, error) {
	notice := newPendingNotice()
	replies, err := s.repository.UnreportedRoutineReplies(ctx, principalID)
	if err != nil {
		return pendingNotice{}, nil, err
	}
	for _, reply := range replies {
		var arguments routineArguments
		if err := json.Unmarshal(reply.Arguments, &arguments); err != nil {
			s.logger.WarnContext(ctx, "assistant_mail.routine.unreadable", "principal_id", principalID)
			continue
		}
		if len(notice.replied.entries) == noticeListed {
			notice.replied.more++
			continue
		}
		notice.replied.entries = append(notice.replied.entries, noticeEntry{
			shown: shown{address: cleanAddress(arguments.To), verified: true}, at: reply.StartedAt, body: arguments.Body, sendID: reply.SendID, uncertain: reply.Uncertain,
		})
	}
	var silent []string
	for _, route := range pending {
		decided, found := state.decided[route.GmailID]
		if route.Spam || !found {
			continue
		}
		if decided.verdict == verdictSilent {
			silent = append(silent, route.GmailID)
			continue
		}
		notice.covered = append(notice.covered, route.GmailID)
		section := &notice.unsorted
		if decided.verdict == verdictNeeds {
			section = &notice.needs
		}
		if len(notice.needs.entries)+len(notice.unsorted.entries) == noticeListed {
			section.more++
			continue
		}
		message, found, err := s.triageHeaders(ctx, principalID, route.GmailID, state)
		if err != nil {
			return pendingNotice{}, nil, err
		}
		if found {
			section.entries = append(section.entries, noticeEntry{
				shown: shownMessage(message), at: route.InternalDate, why: decided.why, forced: decided.forced, refusal: decided.refusal,
			})
		}
	}
	return notice, silent, nil
}

// A message whose headers failed abandonAfter polls in a row is given up as gone, so it cannot hold
// back the principal's other mail.
func (s *Service) triageHeaders(ctx context.Context, principalID, id string, state *triageState) (gmail.Message, bool, error) {
	message, err := s.headers(ctx, id)
	switch {
	case err == nil:
		delete(state.headerFailures, id)
		return message, true, nil
	case isGone(err):
		delete(state.headerFailures, id)
		return gmail.Message{}, false, nil
	case ctx.Err() != nil:
		return gmail.Message{}, false, err
	}
	if state.headerFailures[id]++; state.headerFailures[id] < abandonAfter {
		return gmail.Message{}, false, err
	}
	delete(state.headerFailures, id)
	s.telemetry.RecordAssistantMailNotice(ctx, noticeAbandoned)
	s.logger.WarnContext(ctx, "assistant_mail.message.abandoned", "principal_id", principalID, "error", err)
	return gmail.Message{}, false, nil
}

// A message whose sender is not verified needs the user whatever the run says. When the run fails,
// its reply cannot be read, or the daily limit is reached, every message is listed as it arrived.
func (s *Service) decide(ctx context.Context, principalID string, routes []Route, state *triageState) error {
	var ids []string
	unverified := make(map[string]bool)
	for _, route := range routes {
		message, found, err := s.triageHeaders(ctx, principalID, route.GmailID, state)
		if err != nil {
			return err
		}
		if !found {
			state.decided[route.GmailID] = decision{verdict: verdictSilent}
			continue
		}
		ids = append(ids, route.GmailID)
		unverified[route.GmailID] = !shownMessage(message).verified
	}
	threadID := routes[0].ThreadID
	if len(ids) == 0 {
		return nil
	}
	if threadID == "" {
		leaveUnsorted(state, ids)
		return nil
	}
	if !state.allowRun(s.now()) {
		s.logger.WarnContext(ctx, "assistant_mail.triage.capped", "principal_id", principalID)
		s.telemetry.RecordAssistantMailTriage(ctx, triageCapped)
		leaveUnsorted(state, ids)
		return nil
	}
	read, routine := &readIDs{ids: make(map[string]bool)}, newRoutineLog()
	scope := tools.Scope{Tools: []string{toolList, toolRead}, Bind: func(ctx context.Context) context.Context {
		return withThread(ctx, principalID, threadID, read, routine)
	}}
	offered, err := s.routineOffered(ctx, principalID)
	if err != nil {
		return err
	}
	guidance := ""
	if offered {
		scope.Tools, scope.Writes = append(scope.Tools, toolReply), []string{toolReply}
		guidance = s.routineText(principalID)
	}
	text, errorKind, err := s.checker.RunConfined(tools.WithCallBudget(ctx, triageBudget), principalID, prompt.MailTriage(ids, guidance), scope)
	if err != nil && ctx.Err() != nil {
		return err
	}
	needs, readable := decodeTriage(text)
	switch {
	case err != nil || errorKind != "":
		s.logger.WarnContext(ctx, "assistant_mail.triage.failed", "principal_id", principalID, "error_kind", errorKind, "error", err)
		s.telemetry.RecordAssistantMailTriage(ctx, triageFailed)
		leaveUnsorted(state, ids)
		return nil
	case !readable:
		s.logger.WarnContext(ctx, "assistant_mail.triage.unreadable", "principal_id", principalID)
		s.telemetry.RecordAssistantMailTriage(ctx, triageFallback)
		leaveUnsorted(state, ids)
		return nil
	}
	outcome := triageSilent
	for _, id := range ids {
		why, listed := needs[id]
		refusal, refused := routine.refusal(id)
		switch {
		case listed && read.has(id):
			state.decided[id] = decision{verdict: verdictNeeds, why: why, refusal: refusal}
		case refused:
			state.decided[id] = decision{verdict: verdictNeeds, refusal: refusal}
		case !read.has(id):
			// Mail the run never read, such as one past its call budget, is never settled on its word.
			state.decided[id] = decision{verdict: verdictUnsorted}
		case unverified[id]:
			state.decided[id] = decision{verdict: verdictNeeds, forced: true}
		default:
			state.decided[id] = decision{verdict: verdictSilent}
			continue
		}
		outcome = triageNotified
	}
	s.telemetry.RecordAssistantMailTriage(ctx, outcome)
	return nil
}

func leaveUnsorted(state *triageState, ids []string) {
	for _, id := range ids {
		state.decided[id] = decision{verdict: verdictUnsorted}
	}
}

// A pointer, because a reply without needs_you cannot be read.
type triageReply struct {
	NeedsYou *[]struct {
		ID  string `json:"id"`
		Why string `json:"why"`
	} `json:"needs_you"`
}

// Code, not the model, decides which ids count.
func decodeTriage(text string) (map[string]string, bool) {
	reply, ok := modelreply.Decode[triageReply](text, maximumTriageBytes)
	if !ok || reply.NeedsYou == nil {
		return nil, false
	}
	needs := make(map[string]string, len(*reply.NeedsYou))
	for _, item := range *reply.NeedsYou {
		if id := strings.TrimSpace(item.ID); id != "" {
			if _, seen := needs[id]; !seen {
				needs[id] = reason(item.Why)
			}
		}
	}
	return needs, true
}

// A reason with a link or a domain is dropped, so a stranger's mail cannot point the user anywhere
// through the notice.
func reason(why string) string {
	if webText.MatchString(why) {
		return ""
	}
	return cleanLine(why, maximumWhyRunes)
}

func (s *Service) settleDecided(ctx context.Context, principalID string, ids []string, outcome string, state *triageState) (string, error) {
	if len(ids) == 0 {
		return outcome, nil
	}
	outcome, err := s.settle(ctx, principalID, ids, outcome)
	if err == nil {
		for _, id := range ids {
			delete(state.decided, id)
		}
	}
	return outcome, err
}

// Mail can be settled elsewhere, such as by a switch turned on again, which leaves its decision
// behind.
func (state *triageState) keepOnly(pending []Route) {
	waiting := make(map[string]bool, len(pending))
	for _, route := range pending {
		waiting[route.GmailID] = true
	}
	for id := range state.decided {
		if !waiting[id] {
			delete(state.decided, id)
		}
	}
	for id := range state.headerFailures {
		if !waiting[id] {
			delete(state.headerFailures, id)
		}
	}
}
