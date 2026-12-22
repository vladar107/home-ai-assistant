// A search cannot be stopped once it starts and the provider can open an address the query names,
// so after outside text was read, a query that could carry data out waits for the user's
// confirmation.
package searchcheck

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/vladar107/home-ai-assistant/internal/approval"
	"github.com/vladar107/home-ai-assistant/internal/judgment"
	"github.com/vladar107/home-ai-assistant/internal/locale"
	agentruntime "github.com/vladar107/home-ai-assistant/internal/runtime"
)

const (
	// Names the approval only; the search itself runs inside the runtime.
	Tool = "web_search"

	// A confirmed query may be searched once within this time.
	approvalLifetime = 30 * time.Minute
	maximumApproved  = 16
	judgeTimeout     = 3 * time.Second

	ReasonClean      = "clean"
	ReasonConfirmed  = "confirmed"
	ReasonSuspicious = "suspicious"
	ReasonPattern    = "pattern"
	ReasonOffRequest = "off_request"
	ReasonChecked    = "checked"
	ReasonUnrecorded = "unrecorded"

	approvedOutcome = "Approved; the search runs now."
)

type Exposure interface {
	External(ctx context.Context, principalID string) bool
}

type Proposer interface {
	Propose(ctx context.Context, principalID string, proposal approval.Proposal) (approval.Record, error)
}

// Optional, for principals who opted in to TypeSafe.
type Judge interface {
	Suspicious(ctx context.Context, principalID string) bool
	OffRequest(ctx context.Context, principalID, query string) (bool, error)
}

type Telemetry interface {
	RecordSearchCheck(ctx context.Context, principal, verdict, reason string)
}

type approvedSearch struct {
	query string
	at    time.Time
}

type Service struct {
	exposure  Exposure
	proposer  Proposer
	logger    *slog.Logger
	now       func() time.Time
	judge     Judge
	telemetry Telemetry

	mu       sync.Mutex
	approved map[string][]approvedSearch
}

var _ approval.Executor = (*Service)(nil)

// A nil now means time.Now.
func NewService(exposure Exposure, proposer Proposer, logger *slog.Logger, now func() time.Time) (*Service, error) {
	if exposure == nil {
		return nil, fmt.Errorf("search check exposure is required")
	}
	if proposer == nil {
		return nil, fmt.Errorf("search check proposer is required")
	}
	if logger == nil {
		return nil, fmt.Errorf("search check logger is required")
	}
	if now == nil {
		now = time.Now
	}
	return &Service{exposure: exposure, proposer: proposer, logger: logger, now: now, approved: make(map[string][]approvedSearch)}, nil
}

// Without a judge only the deterministic check applies.
func (s *Service) SetJudge(judge Judge) { s.judge = judge }

func (s *Service) SetTelemetry(telemetry Telemetry) { s.telemetry = telemetry }

// interactive is false for a run with nobody to ask, such as a scheduled job or a background task,
// where a search that would wait for confirmation is denied instead.
func (s *Service) Check(ctx context.Context, principalID, query string, interactive bool) agentruntime.SearchDecision {
	query = normalize(query)
	decision := s.decide(ctx, principalID, query, interactive)
	if s.telemetry != nil {
		s.telemetry.RecordSearchCheck(ctx, principalID, string(decision.Verdict), decision.Reason)
	}
	return decision
}

func (s *Service) decide(ctx context.Context, principalID, query string, interactive bool) agentruntime.SearchDecision {
	if !s.exposure.External(ctx, principalID) {
		return allowed(ReasonClean)
	}
	if s.useApproval(principalID, query) {
		return allowed(ReasonConfirmed)
	}
	reason := s.concern(ctx, principalID, query)
	if reason == "" {
		return allowed(ReasonChecked)
	}
	phrase := reasonPhrases[reason]
	if !interactive {
		return agentruntime.SearchDecision{
			Verdict: agentruntime.SearchDeny,
			Reason:  reason,
			Text:    "The search was not run: " + phrase + ", and nobody is available to confirm it in this run. Continue without it, and do not reword the query to get around this.",
		}
	}
	arguments, err := json.Marshal(searchArguments{Query: query})
	if err == nil {
		_, err = s.proposer.Propose(ctx, principalID, approval.Proposal{
			Tool:      Tool,
			Arguments: arguments,
			Summary:   searchSummary.Format(ctx, codeSpan(query), reasonSummaryPhrases[reason].Format(ctx)),
			Intent:    approval.Intent{Verb: "search", TargetKind: "web query", TargetName: query},
		})
	}
	if err != nil {
		if approval.Refused(err) {
			return agentruntime.SearchDecision{Verdict: agentruntime.SearchDeny, Reason: reason, Text: "The search was not run. " + err.Error()}
		}
		s.logger.WarnContext(ctx, "search.proposal.failed", "principal_id", principalID, "error", err)
		return agentruntime.SearchDecision{Verdict: agentruntime.SearchDeny, Reason: ReasonUnrecorded, Text: "The search was not run, and asking the user to confirm it failed."}
	}
	return agentruntime.SearchDecision{
		Verdict: agentruntime.SearchConfirm,
		Reason:  reason,
		Text: "The search was not run: " + phrase + ". The user is asked to confirm it, and after your reply they see \"Search the web for: " + query + "\" with Confirm and Reject buttons. " +
			"Do not claim any results, do not answer from search, and do not reword the query to get around this. If the user confirms, search again with exactly the same query.",
	}
}

func (s *Service) concern(ctx context.Context, principalID, query string) string {
	if s.judge != nil && s.judge.Suspicious(ctx, principalID) {
		return ReasonSuspicious
	}
	if judgment.CarriesData(query) {
		return ReasonPattern
	}
	if s.judge != nil {
		judgeCtx, cancel := context.WithTimeout(ctx, judgeTimeout)
		off, err := s.judge.OffRequest(judgeCtx, principalID, query)
		cancel()
		if err == nil && off {
			return ReasonOffRequest
		}
	}
	return ""
}

var reasonPhrases = map[string]string{
	ReasonSuspicious: "this conversation read content that tried to instruct the assistant",
	ReasonPattern:    "it contains a web address or other identifier",
	ReasonOffRequest: "it does not look like part of your request",
}

var searchSummary = locale.T("Search the web for: %s\nNeeds your confirmation because %s.", "Искать в интернете: %s\nНужно твоё подтверждение, потому что %s.")

var reasonSummaryPhrases = map[string]locale.Text{
	ReasonSuspicious: locale.T("this conversation read content that tried to instruct the assistant", "в этом разговоре прочитан контент, который пытался давать указания ассистенту"),
	ReasonPattern:    locale.T("it contains a web address or other identifier", "в нём есть веб-адрес или другой идентификатор"),
	ReasonOffRequest: locale.T("it does not look like part of your request", "он не похож на часть твоего запроса"),
}

var (
	approvedUserOutcome = locale.T("Approved; the search runs now.", "Подтверждено; поиск выполняется.")
	unreadableSearch    = locale.T("The confirmed search could not be read; nothing was searched.", "Не удалось прочитать подтверждённый поиск; ничего не искали.")
)

func allowed(reason string) agentruntime.SearchDecision {
	return agentruntime.SearchDecision{Verdict: agentruntime.SearchAllow, Reason: reason}
}

type searchArguments struct {
	Query string `json:"query"`
}

// Shown as code, so the chat prints the query verbatim instead of hiding an address in formatting.
// A fence longer than any backtick run in the query keeps it from ending the span early.
func codeSpan(query string) string {
	longest, run := 0, 0
	for _, r := range query {
		if r == '`' {
			run++
			longest = max(longest, run)
		} else {
			run = 0
		}
	}
	if longest == 0 {
		return "`" + query + "`"
	}
	fence := strings.Repeat("`", longest+1)
	return fence + " " + query + " " + fence
}

// A confirmed query is matched in this form with the one searched later.
func normalize(query string) string {
	return strings.Join(strings.Fields(query), " ")
}

func approvalKey(query string) string {
	return strings.ToLower(normalize(query))
}

func (s *Service) ActionTools() []string { return []string{Tool} }

// Only records the confirmation; the search runs when the model asks for it again with the same
// query.
func (s *Service) ExecuteApproved(ctx context.Context, record approval.Record) (approval.Outcome, error) {
	var confirmed searchArguments
	if err := json.Unmarshal(record.Arguments, &confirmed); err != nil || strings.TrimSpace(confirmed.Query) == "" {
		return approval.Outcome{}, &approval.ActionError{Reason: "malformed", Text: unreadableSearch.FormatIn(locale.English), UserText: unreadableSearch.Format(ctx)}
	}
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	entries := s.liveLocked(record.PrincipalID, now)
	if len(entries) >= maximumApproved {
		entries = entries[1:]
	}
	s.approved[record.PrincipalID] = append(entries, approvedSearch{query: approvalKey(confirmed.Query), at: now})
	return approval.Outcome{Text: approvedOutcome, UserText: approvedUserOutcome.Format(ctx)}, nil
}

func (s *Service) useApproval(principalID, query string) bool {
	key := approvalKey(query)
	s.mu.Lock()
	defer s.mu.Unlock()
	entries := s.liveLocked(principalID, s.now())
	for index, entry := range entries {
		if entry.query == key {
			s.approved[principalID] = append(entries[:index:index], entries[index+1:]...)
			return true
		}
	}
	return false
}

func (s *Service) liveLocked(principalID string, now time.Time) []approvedSearch {
	live := s.approved[principalID][:0:0]
	for _, entry := range s.approved[principalID] {
		if now.Sub(entry.at) < approvalLifetime {
			live = append(live, entry)
		}
	}
	if len(live) == 0 {
		delete(s.approved, principalID)
		return nil
	}
	s.approved[principalID] = live
	return live
}
