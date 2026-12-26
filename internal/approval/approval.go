package approval

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf16"

	"github.com/vladar107/home-ai-assistant/internal/clip"
	"github.com/vladar107/home-ai-assistant/internal/integration"
	"github.com/vladar107/home-ai-assistant/internal/locale"
	"github.com/vladar107/home-ai-assistant/internal/prompt"
	"github.com/vladar107/home-ai-assistant/internal/thread"
)

const (
	StatusPending   = "pending"
	StatusConfirmed = "confirmed"
	StatusRejected  = "rejected"
	StatusExpired   = "expired"
	StatusExecuted  = "executed"
	StatusFailed    = "failed"
	StatusDone      = "done"
	StatusUndone    = "undone"

	ModeProposed = "proposed"
	ModeDirect   = "direct"

	ReasonReplaced       = "replaced"
	ReasonRestart        = "restart"
	ReasonInterrupted    = "interrupted"
	ReasonTimeout        = "timeout"
	ReasonNoExecutor     = "no_executor"
	ReasonExecutorFailed = "executor_failed"
	ReasonDisabled       = "disabled"
	ReasonLeftOut        = "left_out"
	ReasonWithdrawn      = "withdrawn"
	ReasonUndoRefused    = "undo_refused"
	// The restart sweep turns a leftover ReasonUndoing into ReasonUndoInterrupted, which a later
	// press may still undo.
	ReasonUndoing         = "undoing"
	ReasonUndoInterrupted = "undo_interrupted"

	ActionConfirm = "confirm"
	ActionReject  = "reject"
	ActionPreview = "preview"

	DefaultLifetime      = 10 * time.Minute
	DefaultSweepInterval = 30 * time.Second
	maximumSummaryRunes  = 3000
	intentCheckTimeout   = 3 * time.Second
	// Stored proposals made before plan 0194 may start with these warnings.
	IntentWarning       = "⚠️ This does not look like something you asked for. Check it carefully before confirming."
	DirectIntentWarning = "⚠️ This does not look like something you asked for. Check it, and press Undo if it is wrong."
	UndoWindow          = 24 * time.Hour
	executionTimeout    = 45 * time.Second
	idBytes             = 8
	IDLength            = idBytes * 2

	MaximumBundleItems = 10
	// Leaves room in Telegram's 4096-unit message for the header, the expiry line, and a cut
	// outcome line per item.
	bundleSummaryUnits = 2500
	bundleOutcomeRunes = 120
	summaryLineRunes   = 80

	ProposedText = prompt.Proposed
)

var ErrBundleFull = errors.New("the batch of changes waiting for the user's confirmation is full; nothing was added. Tell the user to confirm or reject it first, then propose the rest")

var ErrBundleWaiting = errors.New("a batch of changes in this tab is still waiting for the user's confirmation; nothing was offered")

// Refused instead of cut, because the confirmation must show the exact action.
var ErrSummaryTooLong = errors.New("the proposal is too long to show the user in full for confirmation; nothing was added. Propose a shorter one")

func Refused(err error) bool {
	var failed *FailedError
	return errors.Is(err, ErrBundleFull) || errors.Is(err, ErrSummaryTooLong) || errors.As(err, &failed)
}

type FailedError struct {
	Text string
}

func (e *FailedError) Error() string { return e.Text }

type Proposal struct {
	Tool      string
	Arguments json.RawMessage
	Summary   string
	// Set when the summary starts with something other than the change; without it the title is
	// read from the summary.
	Title  string
	Intent Intent
	// Unlike the default, this counts the household's own devices as third-party content.
	Strict bool
	// Without it, an action after outside content is proposed instead, as plan 0051 requires.
	ActAfterOutside bool
}

type outsideOriginKey struct{}

func WithOutsideOrigin(ctx context.Context) context.Context {
	return context.WithValue(ctx, outsideOriginKey{}, true)
}

// What such an action stores must not become trusted instruction text.
func OutsideOrigin(ctx context.Context) bool {
	marked, _ := ctx.Value(outsideOriginKey{}).(bool)
	return marked
}

// The intent check sends this to an external service, so it must never carry bodies, IDs, URLs or
// paths. A rename also carries the new name, so a request that names only the new values still
// reads as requested.
type Intent struct {
	Verb       string
	TargetKind string
	TargetName string
	NewName    string
}

type IntentChecker interface {
	Mismatch(ctx context.Context, principalID, tool string, intent Intent) (bool, error)
}

// With outside set, only the user's own messages count, because outside content could have shaped
// the assistant's words.
type IntentGate interface {
	Judge(ctx context.Context, principalID, tool string, intent Intent, outside bool) (IntentVerdict, error)
}

// Requested means nothing when Judged is false.
type IntentVerdict struct {
	Judged    bool
	Requested bool
}

// Arguments hold the canonical form whose hash is stored.
type Record struct {
	ID          string
	BundleID    string
	Position    int
	PrincipalID string
	Tool        string
	Arguments   json.RawMessage
	Hash        string
	Summary     string
	Title       string
	Status      string
	Reason      string
	// Outcome is English for the model; UserOutcome is empty when the executor wrote none, and then
	// the user reads Outcome.
	Outcome     string
	UserOutcome string
	// Records made before plan 0194 also start their summary with the warning.
	Warned    bool
	ChatID    int64
	MessageID int64
	// Zero is the chat's main view.
	ThreadID   int64
	CreatedAt  time.Time
	ExpiresAt  time.Time
	StartedAt  time.Time
	FinishedAt time.Time
	Mode       string
	// Empty for a proposal made outside a chat request; an unattended action holds its
	// UnattendedRequest key.
	RequestID string
	Undo      json.RawMessage
	UndoUntil time.Time
	Heading   string
	Widget    WidgetKind
	Silent    bool
}

type WidgetKind string

const (
	NotWidget      WidgetKind = ""
	ProposalWidget WidgetKind = "proposal"
	ChangesWidget  WidgetKind = "changes"
)

type Outcome struct {
	Text string
	// UserText never reaches the model.
	UserText string
	// Kept apart from the arguments, whose hash stays canonical; an action without it cannot be
	// undone.
	Undo json.RawMessage
}

// An *UndoRefusal refuses for good; any other error leaves the action undoable, so the user can try
// again.
type Undoer interface {
	Undo(ctx context.Context, record Record, undo json.RawMessage) (Outcome, error)
}

type UndoRefusal struct {
	Reason     string
	UserReason string
}

func (e *UndoRefusal) Error() string { return "undo refused: " + e.Reason }

// An interface, because this package cannot read the turn from the context itself without an import
// cycle.
type Exposure interface {
	UserChatRequest(ctx context.Context) (string, bool)
	External(ctx context.Context, principalID string) bool
	// The household's own devices count as third-party content here.
	Exposed(ctx context.Context, principalID string) bool
	Suspicious(ctx context.Context, principalID string) bool
}

type ChatTurns interface {
	ChatRequest(ctx context.Context) (string, bool)
}

type ActionError struct {
	Reason   string
	Text     string
	UserText string
}

func (e *ActionError) Error() string { return "action failed: " + e.Reason }

// It is called only for confirmed records, and never a second time for the same record.
type Executor interface {
	ActionTools() []string
	ExecuteApproved(context.Context, Record) (Outcome, error)
}

// For an executor whose tools are not all known at startup. A tool another executor names exactly
// stays with that executor.
type PrefixExecutor interface {
	// Empty when it owns no prefix.
	ActionPrefix() string
}

// Not called when a proposal expires or is replaced; a failure never blocks the rejection.
type Rejecter interface {
	Rejected(context.Context, Record) error
}

// Its outcome text may retell Notion page content or NAS file contents, so a notice carrying it
// makes the receiving conversation private.
type PrivateExecutor interface {
	PrivateOutcomes() bool
}

// A preview must have none of the action's effects.
type Previewer interface {
	Previewable(context.Context, Record) bool
	// An error means the preview was interrupted and nothing should be shown.
	Preview(context.Context, Record) (Preview, error)
}

type Preview struct {
	Name string
	Text string
}

type Repository interface {
	// A record whose bundle is its own first expires every pending record of the principal with
	// ReasonReplaced; those are returned.
	CreateApproval(context.Context, Record) ([]Record, error)
	// Stores all of the records or none.
	CreateApprovals(context.Context, []Record) ([]Record, error)
	LoadApproval(context.Context, string) (Record, bool, error)
	LoadBundle(ctx context.Context, bundleID string) ([]Record, error)
	PendingApprovals(ctx context.Context, principalID string, threadID int64) ([]Record, error)
	ConfirmBundle(ctx context.Context, bundleID, principalID string, now time.Time) (bool, error)
	// Lets a restart tell a started record from one that never ran.
	StartApproval(ctx context.Context, id string, now time.Time) error
	FinishApproval(ctx context.Context, id, from, status, reason, outcome, userOutcome string) (bool, error)
	// Runs in one transaction and changes nothing when no kept record is still pending and
	// unexpired.
	ConfirmChosen(ctx context.Context, bundleID, principalID string, kept []string, now time.Time) (confirmed, leftOut []string, err error)
	// A zero message ID marks the records as not delivered yet; a sent message is recorded with
	// SetApprovalShownMessage.
	SetApprovalMessage(ctx context.Context, ids []string, chatID, messageID int64, widget WidgetKind) error
	// Also records the message as a reply of the chat request, in the same transaction; an unknown
	// request, such as an unattended run's, records no reply.
	SetApprovalShownMessage(ctx context.Context, principalID, requestID string, ids []string, chatID, messageID int64, widget WidgetKind) error
	MarkApprovalWarned(ctx context.Context, id string) error
	// With all set, a confirmed record that had started becomes failed, not expired, and an
	// interrupted Undo leaves its record done.
	ExpireApprovals(ctx context.Context, now time.Time, all bool) ([]Record, error)
	UndeliveredApprovals(context.Context) ([]Record, error)
	CreateDirectApproval(context.Context, Record) error
	FinishDirectApproval(ctx context.Context, id, status, reason, outcome, userOutcome string, undo json.RawMessage, undoUntil time.Time) (bool, error)
	DirectApprovals(ctx context.Context, principalID, requestID string) ([]Record, error)
	// Leaves out unattended actions.
	UnsentDirectApprovals(ctx context.Context, principalID string, threadID int64, now time.Time) ([]Record, error)
	ShownDirectApprovals(ctx context.Context, principalID string, chatID, messageID int64) ([]Record, error)
	FindDirectApproval(ctx context.Context, principalID, tool, hash, requestID string) (Record, bool, error)
	// The claim makes sure only one press undoes the record.
	ClaimUndo(ctx context.Context, id, principalID string, now time.Time) (bool, error)
	CompleteUndo(ctx context.Context, id, outcome, userOutcome string) error
	// A spent record loses its undo payload, so it cannot be pressed again.
	ReleaseUndo(ctx context.Context, id, reason, outcome, userOutcome string, spent bool) error
}

type Deliverer interface {
	SendText(ctx context.Context, chatID int64, text string, silent bool) (int64, error)
	SendProposal(ctx context.Context, chatID int64, shown Shown, buttons Buttons) (int64, WidgetKind, error)
	EditText(ctx context.Context, chatID, messageID int64, shown Shown) error
	EditProposal(ctx context.Context, chatID, messageID int64, shown Shown, buttons Buttons) error
	SendPreview(ctx context.Context, chatID, replyTo int64, text string) error
	SendDirectActions(ctx context.Context, chatID int64, actions DirectActions) (int64, error)
	EditDirectActions(ctx context.Context, chatID, messageID int64, actions DirectActions) error
}

// A text message shows only Text; a widget shows Body, Status and Caption instead.
type Shown struct {
	Text     string
	Body     string
	Status   string
	Caption  string
	Widget   WidgetKind
	ID       string
	Changes  []Change
	Heading  string
	Language locale.Language
	Silent   bool
}

type ChangeState string

const (
	ChangeWaiting   ChangeState = "w"
	ChangeExecuting ChangeState = "x"
	ChangeDone      ChangeState = "d"
	ChangeRejected  ChangeState = "r"
	ChangeLeftOut   ChangeState = "l"
	ChangeWithdrawn ChangeState = "h"
	ChangeExpired   ChangeState = "e"
	ChangeReplaced  ChangeState = "p"
	ChangeFailed    ChangeState = "f"
)

type Change struct {
	Title   string
	State   ChangeState
	Warned  bool
	Outcome string
	Detail  string
	Text    string
}

const ProposalChangedText = "This proposal changed; look at it again."

var ProposalChanged = locale.T("This proposal changed; look at it again.", "Это предложение изменилось; посмотри его ещё раз.")

type DirectActions struct {
	Text string
	Undo []UndoButton
}

type UndoButton struct {
	Label string
	Data  string
}

// The deliverer sends plain buttons instead when it cannot send a widget.
type Buttons struct {
	Confirm  string
	Reject   string
	Preview  string
	Widget   bool
	Language locale.Language
	// A deliverer that cannot send this kind sends nothing and returns message ID 0.
	Kind WidgetKind
}

type WidgetPreference interface {
	Enabled(ctx context.Context, principalID string) (bool, error)
}

type Config struct {
	Lifetime      time.Duration
	SweepInterval time.Duration
	// Nil means time.Now.
	Now func() time.Time
}

type Service struct {
	repository    Repository
	deliverer     Deliverer
	logger        *slog.Logger
	lifetime      time.Duration
	sweepInterval time.Duration
	now           func() time.Time

	mu sync.Mutex
	// Serialized per principal, so parallel tool calls in one turn join the same bundle and one
	// principal's slow send holds no one else up.
	proposing     map[string]*sync.Mutex
	executors     map[string]Executor
	prefixes      map[string]Executor
	checker       IntentChecker
	gate          IntentGate
	exposure      Exposure
	telemetry     Telemetry
	switches      integration.SwitchReader
	widgets       WidgetPreference
	languages     locale.Preferences
	conversations locale.Conversations
	turns         ChatTurns
	intents       map[string]Intent
	// Kept per tab, so the outcome reaches the conversation that made the proposal.
	notices map[lane]notice
	// Holds a turn that a Confirm could not queue because another was in flight; it runs after that
	// turn is delivered if the outcome is still unanswered.
	continuations map[lane]func(context.Context)
	cancel        context.CancelFunc
	done          chan struct{}
	runCtx        context.Context
	// pressed keeps the answer to each Preview press, so a press Telegram delivers again starts
	// nothing new.
	previewing map[string]bool
	pressed    map[string]previewAnswer
	previews   sync.WaitGroup
}

type previewAnswer struct {
	text string
	at   time.Time
}

func NewService(cfg Config, repository Repository, deliverer Deliverer, logger *slog.Logger) (*Service, error) {
	if repository == nil {
		return nil, fmt.Errorf("approval repository is required")
	}
	if deliverer == nil {
		return nil, fmt.Errorf("approval deliverer is required")
	}
	if logger == nil {
		return nil, fmt.Errorf("approval logger is required")
	}
	lifetime := cfg.Lifetime
	if lifetime <= 0 {
		lifetime = DefaultLifetime
	}
	sweepInterval := cfg.SweepInterval
	if sweepInterval <= 0 {
		sweepInterval = DefaultSweepInterval
	}
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	return &Service{
		repository:    repository,
		deliverer:     deliverer,
		logger:        logger,
		lifetime:      lifetime,
		sweepInterval: sweepInterval,
		now:           now,
		executors:     make(map[string]Executor),
		prefixes:      make(map[string]Executor),
		notices:       make(map[lane]notice),
		continuations: make(map[lane]func(context.Context)),
		intents:       make(map[string]Intent),
		proposing:     make(map[string]*sync.Mutex),
		previewing:    make(map[string]bool),
		pressed:       make(map[string]previewAnswer),
	}, nil
}

type Telemetry interface {
	RecordApproval(ctx context.Context, principal, tool, status string, warned bool)
}

func (s *Service) SetTelemetry(telemetry Telemetry) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.telemetry = telemetry
}

// The verdict is read from the stored record so it survives a restart.
func (s *Service) recordStatus(ctx context.Context, record Record, status string) {
	s.mu.Lock()
	telemetry := s.telemetry
	s.mu.Unlock()
	if telemetry == nil {
		return
	}
	telemetry.RecordApproval(ctx, record.PrincipalID, record.Tool, status, record.Warned)
}

func (s *Service) SetIntentChecker(checker IntentChecker) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.checker = checker
}

func (s *Service) SetIntentGate(gate IntentGate) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.gate = gate
}

// Without it Act always proposes.
func (s *Service) SetExposure(exposure Exposure) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.exposure = exposure
}

// Must be called before executors are registered.
func (s *Service) SetSwitches(switches integration.SwitchReader) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.switches = switches
}

func (s *Service) SetWidgets(widgets WidgetPreference) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.widgets = widgets
}

func (s *Service) SetLanguages(languages locale.Preferences) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.languages = languages
}

func (s *Service) SetConversations(conversations locale.Conversations, turns ChatTurns) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.conversations, s.turns = conversations, turns
}

// Read from the store whatever work asks, so a background edit writes the language the record was
// made in.
func (s *Service) language(ctx context.Context, record Record) locale.Language {
	s.mu.Lock()
	languages, conversations := s.languages, s.conversations
	s.mu.Unlock()
	if languages == nil || record.PrincipalID == "" {
		return locale.From(ctx)
	}
	var conversation locale.ConversationLanguage
	if conversations != nil && record.RequestID != "" && !strings.HasPrefix(record.RequestID, UnattendedRequest) {
		var err error
		if conversation, err = conversations.RequestLanguage(ctx, record.PrincipalID, record.RequestID); err != nil {
			s.logger.WarnContext(ctx, "approval.language.unread", "principal_id", record.PrincipalID, "error", err)
		}
	}
	language, err := locale.FixedLanguage(ctx, languages, record.PrincipalID, conversation)
	if err != nil {
		s.logger.WarnContext(ctx, "approval.language.unread", "principal_id", record.PrincipalID, "error", err)
	}
	return language
}

func (s *Service) wantsWidget(ctx context.Context, principalID string) bool {
	s.mu.Lock()
	widgets := s.widgets
	s.mu.Unlock()
	if widgets == nil {
		return false
	}
	enabled, err := widgets.Enabled(ctx, principalID)
	if err != nil {
		s.logger.WarnContext(ctx, "approval.widget_choice.unread", "principal_id", principalID, "error", err)
		return false
	}
	return enabled
}

// An executor that implements integration.Switched needs the switches set first.
func (s *Service) RegisterExecutor(executor Executor) error {
	if executor == nil {
		return fmt.Errorf("register approval executor: executor is nil")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if switched, ok := executor.(integration.Switched); ok && s.switches == nil {
		return fmt.Errorf("register approval executor: %q is switched but the service has no switches", switched.Switch().Integration)
	}
	for _, tool := range executor.ActionTools() {
		if _, exists := s.executors[tool]; exists {
			return fmt.Errorf("register approval executor: tool %q is already bound", tool)
		}
		s.executors[tool] = executor
	}
	if owner, ok := executor.(PrefixExecutor); ok && owner.ActionPrefix() != "" {
		prefix := owner.ActionPrefix()
		for taken := range s.prefixes {
			if strings.HasPrefix(taken, prefix) || strings.HasPrefix(prefix, taken) {
				return fmt.Errorf("register approval executor: prefix %q overlaps %q", prefix, taken)
			}
		}
		s.prefixes[prefix] = executor
	}
	return nil
}

// The caller holds the lock.
func (s *Service) executorLocked(tool string) (Executor, bool) {
	if executor, bound := s.executors[tool]; bound {
		return executor, true
	}
	for prefix, executor := range s.prefixes {
		if strings.HasPrefix(tool, prefix) {
			return executor, true
		}
	}
	return nil, false
}

func (s *Service) Start(ctx context.Context) error {
	s.mu.Lock()
	if s.done != nil {
		s.mu.Unlock()
		return fmt.Errorf("approval service is already running")
	}
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	s.cancel, s.done, s.runCtx = cancel, done, runCtx
	s.mu.Unlock()

	expired, err := s.repository.ExpireApprovals(ctx, s.now(), true)
	if err != nil {
		cancel()
		s.mu.Lock()
		s.cancel, s.done, s.runCtx = nil, nil, nil
		s.mu.Unlock()
		return fmt.Errorf("expire approvals after restart: %w", err)
	}
	s.report(ctx, expired)
	go s.sweep(runCtx, done)
	return nil
}

func (s *Service) Shutdown(ctx context.Context) error {
	s.mu.Lock()
	cancel, done := s.cancel, s.done
	s.cancel, s.done, s.runCtx = nil, nil, nil
	s.mu.Unlock()
	if cancel == nil {
		return nil
	}
	cancel()
	finished := make(chan struct{})
	go func() {
		<-done
		s.previews.Wait()
		close(finished)
	}()
	select {
	case <-finished:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("shutdown approval service: %w", ctx.Err())
	}
}

func (s *Service) sweep(ctx context.Context, done chan<- struct{}) {
	defer close(done)
	ticker := time.NewTicker(s.sweepInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		expired, err := s.repository.ExpireApprovals(ctx, s.now(), false)
		if err != nil {
			if ctx.Err() == nil {
				s.logger.WarnContext(ctx, "approval.sweep.failed")
			}
			continue
		}
		s.report(ctx, expired)
		s.resendUndelivered(ctx)
	}
}

func (s *Service) Propose(ctx context.Context, principalID string, proposal Proposal) (Record, error) {
	records, err := s.ProposeAll(ctx, principalID, []Proposal{proposal})
	if err != nil {
		return Record{}, err
	}
	return records[0], nil
}

// These actions only make sense together, so all are recorded or none.
func (s *Service) ProposeAll(ctx context.Context, principalID string, proposals []Proposal) ([]Record, error) {
	type prepared struct {
		canonical json.RawMessage
		hash, id  string
	}
	if len(proposals) == 0 {
		return nil, fmt.Errorf("approval proposal is incomplete")
	}
	items := make([]prepared, 0, len(proposals))
	for _, proposal := range proposals {
		if principalID == "" || proposal.Tool == "" || strings.TrimSpace(proposal.Summary) == "" {
			return nil, fmt.Errorf("approval proposal is incomplete")
		}
		s.mu.Lock()
		_, executable := s.executorLocked(proposal.Tool)
		s.mu.Unlock()
		if !executable {
			return nil, fmt.Errorf("approval proposal names a tool without an executor")
		}
		if !SummaryFits(proposal.Summary) {
			return nil, ErrSummaryTooLong
		}
		canonical, err := canonicalJSON(proposal.Arguments)
		if err != nil {
			return nil, fmt.Errorf("canonicalize approval arguments: %w", err)
		}
		id, err := newID()
		if err != nil {
			return nil, err
		}
		digest := sha256.Sum256(canonical)
		items = append(items, prepared{canonical: canonical, hash: hex.EncodeToString(digest[:]), id: id})
	}

	proposing := s.proposalLock(principalID)
	proposing.Lock()
	tools := make([]string, 0, len(items))
	hashes := make([]string, 0, len(items))
	for index, item := range items {
		tools, hashes = append(tools, proposals[index].Tool), append(hashes, item.hash)
	}
	if err := s.checkRoom(ctx, principalID, tools, hashes); err != nil {
		proposing.Unlock()
		return nil, err
	}
	records := make([]Record, 0, len(items))
	replacedBy := make([][]Record, 0, len(items))
	for index, item := range items {
		record, replaced, err := s.store(ctx, principalID, proposals[index].Tool, item.canonical, item.hash, proposals[index].Summary, proposals[index].Title, item.id)
		if err != nil {
			proposing.Unlock()
			return nil, err
		}
		records = append(records, record)
		replacedBy = append(replacedBy, replaced)
	}
	proposing.Unlock()

	for index, record := range records {
		proposal := proposals[index]
		if record.ID != items[index].id {
			continue
		}
		if proposal.Intent != (Intent{}) {
			s.mu.Lock()
			s.intents[record.ID] = proposal.Intent
			s.mu.Unlock()
		}
		s.logger.InfoContext(ctx, "approval.proposed", "principal_id", principalID, "approval_id", record.ID, "bundle_id", record.BundleID, "tool", proposal.Tool, "replaced", len(replacedBy[index]) > 0)
		s.recordStatus(ctx, Record{PrincipalID: principalID, Tool: proposal.Tool}, "proposed")
		s.report(ctx, replacedBy[index])
	}
	return records, nil
}

// A proposal identical to a pending one takes no room, because store returns the pending one
// instead.
func (s *Service) checkRoom(ctx context.Context, principalID string, tools, hashes []string) error {
	if len(tools) > MaximumBundleItems {
		return ErrBundleFull
	}
	pending, err := s.repository.PendingApprovals(ctx, principalID, thread.From(ctx))
	if err != nil {
		return fmt.Errorf("load pending approvals: %w", err)
	}
	s.mu.Lock()
	lifetime := s.lifetime
	s.mu.Unlock()
	if !joinable(pending, s.now(), lifetime) {
		return nil
	}
	room := MaximumBundleItems - len(pending)
	for index, tool := range tools {
		if !slices.ContainsFunc(pending, func(item Record) bool { return item.Tool == tool && item.Hash == hashes[index] }) {
			room--
		}
	}
	if room < 0 {
		return ErrBundleFull
	}
	return nil
}

func (s *Service) proposalLock(principalID string) *sync.Mutex {
	s.mu.Lock()
	defer s.mu.Unlock()
	lock, found := s.proposing[principalID]
	if !found {
		lock = &sync.Mutex{}
		s.proposing[principalID] = lock
	}
	return lock
}

func (s *Service) store(ctx context.Context, principalID, tool string, canonical json.RawMessage, hash, summary, title, id string) (Record, []Record, error) {
	if !SummaryFits(summary) {
		return Record{}, nil, ErrSummaryTooLong
	}
	pending, err := s.repository.PendingApprovals(ctx, principalID, thread.From(ctx))
	if err != nil {
		return Record{}, nil, fmt.Errorf("load pending approvals: %w", err)
	}
	now := s.now()
	s.mu.Lock()
	lifetime, turns, exposure := s.lifetime, s.turns, s.exposure
	s.mu.Unlock()
	record := Record{
		ID:          id,
		BundleID:    id,
		PrincipalID: principalID,
		Tool:        tool,
		Arguments:   canonical,
		Hash:        hash,
		Summary:     strings.TrimSpace(summary),
		Title:       strings.TrimSpace(title),
		Status:      StatusPending,
		ThreadID:    thread.From(ctx),
		CreatedAt:   now,
		ExpiresAt:   now.Add(lifetime),
	}
	if turns != nil {
		if requestID, chat := turns.ChatRequest(ctx); chat {
			record.RequestID = requestID
		}
	}
	if joinable(pending, now, lifetime) {
		for _, item := range pending {
			if item.Tool == record.Tool && item.Hash == record.Hash {
				return item, nil, nil
			}
		}
		if len(pending) >= MaximumBundleItems {
			return Record{}, nil, ErrBundleFull
		}
		// The position follows every record of the bundle, withdrawn ones included, which pending
		// leaves out.
		first := pending[0]
		bundle, err := s.repository.LoadBundle(ctx, first.BundleID)
		if err != nil {
			return Record{}, nil, fmt.Errorf("load approval bundle: %w", err)
		}
		record.BundleID, record.Position = first.BundleID, bundle[len(bundle)-1].Position+1
		record.CreatedAt, record.ExpiresAt = first.CreatedAt, first.ExpiresAt
	}
	if exposure != nil && exposure.Suspicious(ctx, principalID) {
		record.Summary += "\n\n" + suspicionLine.In(s.language(ctx, record))
	}
	replaced, err := s.repository.CreateApproval(ctx, record)
	if err != nil {
		return Record{}, nil, fmt.Errorf("store approval: %w", err)
	}
	return record, replaced, nil
}

// The age limit keeps a turn whose reply never went out from passing its proposals, or a deadline
// about to lapse, to a later turn.
func joinable(pending []Record, now time.Time, lifetime time.Duration) bool {
	if len(pending) == 0 {
		return false
	}
	first := pending[0]
	for _, item := range pending {
		if item.BundleID != first.BundleID || item.ChatID != 0 || item.Heading != "" {
			return false
		}
	}
	return now.Sub(first.CreatedAt) < lifetime/2 && now.Before(first.ExpiresAt)
}

// Thread zero is the chat's main view.
type lane struct {
	principalID string
	threadID    int64
}

func (s *Service) AfterDelivery(ctx context.Context, principalID string, chatID int64) error {
	err := s.afterDelivery(ctx, principalID, chatID)
	s.runDeferredContinuation(ctx, lane{principalID, thread.From(ctx)})
	return err
}

// A failed direct action is shown nowhere, so it does not count.
func (s *Service) Staged(ctx context.Context, principalID, requestID string) (bool, error) {
	pending, err := s.repository.PendingApprovals(ctx, principalID, thread.From(ctx))
	if err != nil {
		return false, err
	}
	if len(pending) > 0 && pending[len(pending)-1].MessageID == 0 {
		return true, nil
	}
	direct, err := s.repository.DirectApprovals(ctx, principalID, requestID)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(direct, func(record Record) bool {
		return record.Status == StatusDone || record.Status == StatusUndone
	}), nil
}

// A later deferral replaces an earlier one, since one notice holds every outcome not yet reported.
func (s *Service) DeferContinuation(principalID string, threadID int64, continuation func(context.Context)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.continuations[lane{principalID, threadID}] = continuation
}

// A turn that took the outcome as its notice has already dropped the continuation.
func (s *Service) runDeferredContinuation(ctx context.Context, key lane) {
	s.mu.Lock()
	continuation, deferred := s.continuations[key]
	delete(s.continuations, key)
	s.mu.Unlock()
	if deferred {
		continuation(ctx)
	}
}

func (s *Service) afterDelivery(ctx context.Context, principalID string, chatID int64) error {
	s.sendDirect(ctx, principalID, chatID)
	bundle, err := s.repository.PendingApprovals(ctx, principalID, thread.From(ctx))
	if err != nil {
		return err
	}
	if len(bundle) == 0 || bundle[len(bundle)-1].MessageID != 0 {
		return nil
	}
	s.checkIntents(ctx, bundle)
	// Holding proposals off until the message is recorded keeps a late proposal from joining a
	// bundle the user has already been shown without it.
	proposing := s.proposalLock(principalID)
	proposing.Lock()
	defer proposing.Unlock()
	current, err := s.repository.PendingApprovals(ctx, principalID, thread.From(ctx))
	if err != nil {
		return err
	}
	if len(current) == 0 || current[0].BundleID != bundle[0].BundleID || current[len(current)-1].MessageID != 0 {
		return nil
	}
	return s.send(ctx, current, chatID)
}

func (s *Service) checkIntents(ctx context.Context, bundle []Record) {
	var group sync.WaitGroup
	for _, record := range bundle {
		group.Add(1)
		go func() {
			defer group.Done()
			s.checkIntent(ctx, record)
		}()
	}
	group.Wait()
}

// The intent is used once, so a proposal resent after a failed delivery is not judged again.
func (s *Service) checkIntent(ctx context.Context, record Record) {
	s.mu.Lock()
	checker := s.checker
	intent, hasIntent := s.intents[record.ID]
	delete(s.intents, record.ID)
	s.mu.Unlock()
	if checker == nil || !hasIntent {
		return
	}
	checkCtx, cancel := context.WithTimeout(ctx, intentCheckTimeout)
	defer cancel()
	mismatch, err := checker.Mismatch(checkCtx, record.PrincipalID, record.Tool, intent)
	if err != nil {
		s.logger.WarnContext(ctx, "approval.intent_check.failed", "principal_id", record.PrincipalID, "approval_id", record.ID)
		return
	}
	if mismatch {
		s.markWarned(ctx, record)
	}
}

func (s *Service) markWarned(ctx context.Context, record Record) bool {
	if err := s.repository.MarkApprovalWarned(ctx, record.ID); err != nil {
		s.logger.WarnContext(ctx, "approval.intent_warning.unsaved", "principal_id", record.PrincipalID, "approval_id", record.ID)
		return false
	}
	return true
}

func (s *Service) dropIntents(bundle []Record) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, record := range bundle {
		delete(s.intents, record.ID)
	}
}

func (s *Service) send(ctx context.Context, bundle []Record, chatID int64) error {
	first := bundle[0]
	start := slices.IndexFunc(bundle, func(record Record) bool { return record.MessageID == 0 })
	if start < 0 {
		return nil
	}
	if start == 0 && len(bundle) > 1 {
		delivered, err := s.sendChanges(ctx, bundle, chatID)
		if err != nil || delivered {
			return err
		}
	}
	ranges := messageRanges(bundle, start)
	language := s.language(ctx, first)
	for index, span := range ranges {
		shown := messageShown(bundle, span[0], span[1], language)
		shown.Silent = first.Silent
		var messageID int64
		var widget WidgetKind
		var err error
		if index == len(ranges)-1 {
			buttons := s.buttons(ctx, bundle)
			buttons.Widget = len(bundle) == 1 && s.wantsWidget(ctx, first.PrincipalID)
			messageID, widget, err = s.deliverer.SendProposal(ctx, chatID, shown, buttons)
		} else {
			messageID, err = s.deliverer.SendText(ctx, chatID, shown.Text, shown.Silent)
		}
		if err != nil {
			s.undeliverable(ctx, bundle[span[0]:], chatID, err)
			return err
		}
		if err := s.recordShown(ctx, bundle, bundle[span[0]:span[1]], chatID, messageID, widget); err != nil {
			return err
		}
	}
	s.logger.InfoContext(ctx, "approval.proposal.sent", "principal_id", first.PrincipalID, "bundle_id", first.BundleID, "items", len(bundle), "messages", len(ranges))
	return nil
}

// The chat is remembered so the sweep can retry until the proposal expires.
func (s *Service) undeliverable(ctx context.Context, records []Record, chatID int64, err error) {
	_ = s.repository.SetApprovalMessage(ctx, recordIDs(records), chatID, 0, NotWidget)
	s.logger.WarnContext(ctx, "approval.proposal.undeliverable", "principal_id", records[0].PrincipalID, "bundle_id", records[0].BundleID, "error", err)
}

func (s *Service) sendChanges(ctx context.Context, bundle []Record, chatID int64) (bool, error) {
	if !s.wantsWidget(ctx, bundle[0].PrincipalID) {
		return false, nil
	}
	buttons := s.buttons(ctx, bundle)
	buttons.Widget, buttons.Kind = true, ChangesWidget
	shown := changesShown(bundle, s.language(ctx, bundle[0]))
	shown.Silent = bundle[0].Silent
	messageID, kind, err := s.deliverer.SendProposal(ctx, chatID, shown, buttons)
	if err != nil {
		s.undeliverable(ctx, bundle, chatID, err)
		return false, err
	}
	if messageID == 0 {
		return false, nil
	}
	if err := s.recordShown(ctx, bundle, bundle, chatID, messageID, kind); err != nil {
		return false, err
	}
	s.logger.InfoContext(ctx, "approval.proposal.sent", "principal_id", bundle[0].PrincipalID, "bundle_id", bundle[0].BundleID, "items", len(bundle), "messages", 1)
	return true, nil
}

// The last record is the newest: a direct group comes in creation order, and a record that joins a
// bundle takes the next position but the first record's creation time.
func (s *Service) recordShown(ctx context.Context, records, shown []Record, chatID, messageID int64, widget WidgetKind) error {
	newest := records[len(records)-1]
	// A newer turn of the tab cancels the delivery, and a message already in the chat but not
	// recorded would be sent again.
	return s.repository.SetApprovalShownMessage(context.WithoutCancel(ctx), newest.PrincipalID, newest.RequestID, recordIDs(shown), chatID, messageID, widget)
}

func recordIDs(records []Record) []string {
	ids := make([]string, len(records))
	for index, record := range records {
		ids[index] = record.ID
	}
	return ids
}

func (s *Service) resendUndelivered(ctx context.Context) {
	undelivered, err := s.repository.UndeliveredApprovals(ctx)
	if err != nil {
		return
	}
	for _, group := range groupBundles(undelivered) {
		bundle, err := s.repository.LoadBundle(ctx, group[0].BundleID)
		bundle = shown(bundle)
		if err != nil || len(bundle) == 0 {
			continue
		}
		_ = s.send(thread.With(ctx, group[0].ThreadID), bundle, group[0].ChatID)
	}
}

type Pressed struct {
	Shown Shown
	Owned bool
	// Stays false for a bundle offered outside a chat turn, which has no conversation to continue.
	Ran     bool
	Buttons Buttons
	Changed bool
}

func (s *Service) Press(ctx context.Context, principalID, action, approvalID string) (Pressed, error) {
	record, found, err := s.repository.LoadApproval(ctx, approvalID)
	if err != nil {
		return Pressed{}, err
	}
	if !found || record.PrincipalID != principalID || record.Mode == ModeDirect {
		return Pressed{}, nil
	}
	bundle, err := s.repository.LoadBundle(ctx, record.BundleID)
	if err != nil {
		return Pressed{}, err
	}
	s.dropIntents(bundle)
	bundle = shown(bundle)
	if len(bundle) == 0 {
		return Pressed{Owned: true}, nil
	}
	language := s.language(ctx, bundle[0])
	pending := slices.IndexFunc(bundle, func(item Record) bool { return item.Status == StatusPending })
	if pending < 0 {
		return Pressed{Shown: bundleShown(bundle, language), Owned: true}, nil
	}
	if !s.now().Before(bundle[pending].ExpiresAt) {
		if _, err := s.finishPending(ctx, bundle, StatusExpired, ReasonTimeout); err != nil {
			return Pressed{}, err
		}
		return Pressed{Shown: bundleShown(bundle, language), Owned: true}, nil
	}
	switch action {
	case ActionReject:
		rejected, err := s.finishPending(ctx, bundle, StatusRejected, "")
		if err != nil {
			return Pressed{}, err
		}
		s.notifyRejected(ctx, rejected)
		s.rememberNotice(bundle)
		return Pressed{Shown: bundleShown(bundle, language), Owned: true}, nil
	case ActionConfirm:
		confirmed, err := s.repository.ConfirmBundle(ctx, record.BundleID, principalID, s.now())
		if err != nil {
			return Pressed{}, err
		}
		if !confirmed {
			current, err := s.repository.LoadBundle(ctx, record.BundleID)
			if err != nil {
				return Pressed{}, err
			}
			return Pressed{Shown: bundleShown(shown(current), language), Owned: true}, nil
		}
		for index := range bundle {
			if bundle[index].Status == StatusPending {
				bundle[index].Status = StatusConfirmed
				bundle[index] = s.execute(ctx, bundle[index])
			}
		}
		s.rememberNotice(bundle)
		return Pressed{Shown: bundleShown(bundle, language), Owned: true, Ran: !offered(bundle)}, nil
	default:
		return Pressed{}, nil
	}
}

// A Confirm that names another number of changes, or keeps none that waits, resolves nothing.
func (s *Service) PressKept(ctx context.Context, principalID, approvalID string, keep []bool) (Pressed, error) {
	record, found, err := s.repository.LoadApproval(ctx, approvalID)
	if err != nil {
		return Pressed{}, err
	}
	if !found || record.PrincipalID != principalID || record.Mode == ModeDirect {
		return Pressed{}, nil
	}
	bundle, err := s.repository.LoadBundle(ctx, record.BundleID)
	if err != nil {
		return Pressed{}, err
	}
	s.dropIntents(bundle)
	bundle = shown(bundle)
	if len(bundle) == 0 {
		return Pressed{Owned: true}, nil
	}
	if len(keep) != len(bundle) {
		return s.stored(ctx, bundle, true, false), nil
	}
	pending := slices.IndexFunc(bundle, func(item Record) bool { return item.Status == StatusPending })
	if pending < 0 {
		return s.stored(ctx, bundle, false, false), nil
	}
	if !s.now().Before(bundle[pending].ExpiresAt) {
		if _, err := s.finishPending(ctx, bundle, StatusExpired, ReasonTimeout); err != nil {
			return Pressed{}, err
		}
		return s.stored(ctx, bundle, false, false), nil
	}
	var kept []string
	for index, item := range bundle {
		if keep[index] && item.Status == StatusPending {
			kept = append(kept, item.ID)
		}
	}
	var confirmed, leftOut []string
	if len(kept) > 0 {
		confirmed, leftOut, err = s.repository.ConfirmChosen(ctx, record.BundleID, principalID, kept, s.now())
		if err != nil {
			return Pressed{}, err
		}
	}
	if len(confirmed) == 0 {
		current, err := s.repository.LoadBundle(ctx, record.BundleID)
		if err != nil {
			return Pressed{}, err
		}
		return s.stored(ctx, shown(current), true, false), nil
	}
	for index := range bundle {
		item := &bundle[index]
		switch {
		case slices.Contains(leftOut, item.ID):
			item.Status, item.Reason = StatusRejected, ReasonLeftOut
			s.recordStatus(ctx, *item, StatusRejected)
			s.logger.InfoContext(ctx, "approval.resolved", "principal_id", item.PrincipalID, "approval_id", item.ID, "bundle_id", item.BundleID, "status", item.Status, "reason", item.Reason)
			s.notifyRejected(ctx, []Record{*item})
		case slices.Contains(confirmed, item.ID):
			item.Status = StatusConfirmed
		}
	}
	for index := range bundle {
		if slices.Contains(confirmed, bundle[index].ID) {
			bundle[index] = s.execute(ctx, bundle[index])
		}
	}
	// The changes already ran, so the bundle as it was left stands in when the store cannot be
	// read; the stored state also shows a withdrawal made meanwhile.
	if current, err := s.repository.LoadBundle(ctx, record.BundleID); err == nil {
		bundle = shown(current)
	}
	s.rememberNotice(bundle)
	return s.stored(ctx, bundle, false, !offered(bundle)), nil
}

func (s *Service) stored(ctx context.Context, bundle []Record, changed, ran bool) Pressed {
	pressed := Pressed{Shown: bundleShown(bundle, s.language(ctx, bundle[0])), Owned: true, Changed: changed, Ran: ran}
	if slices.ContainsFunc(bundle, func(record Record) bool { return record.Status == StatusPending }) {
		pressed.Buttons = s.buttons(ctx, bundle)
	}
	return pressed
}

// Also true when nothing waits at all, because the press then only shows how the proposal ended.
func (s *Service) KeepIsCurrent(ctx context.Context, principalID, approvalID string, keep []bool) (bool, error) {
	record, found, err := s.repository.LoadApproval(ctx, approvalID)
	if err != nil || !found || record.PrincipalID != principalID || record.Mode == ModeDirect {
		return false, err
	}
	bundle, err := s.repository.LoadBundle(ctx, record.BundleID)
	if err != nil {
		return false, err
	}
	bundle = shown(bundle)
	if len(keep) != len(bundle) {
		return false, nil
	}
	waiting := false
	for index, item := range bundle {
		if item.Status == StatusPending {
			waiting = true
			if keep[index] {
				return true, nil
			}
		}
	}
	return !waiting, nil
}

func (s *Service) ChangeSummary(ctx context.Context, principalID, approvalID string, number int) (string, bool, error) {
	record, found, err := s.repository.LoadApproval(ctx, approvalID)
	if err != nil {
		return "", false, err
	}
	if !found || record.PrincipalID != principalID || record.Mode == ModeDirect {
		return "", false, nil
	}
	bundle, err := s.repository.LoadBundle(ctx, record.BundleID)
	if err != nil {
		return "", false, err
	}
	bundle = shown(bundle)
	if number < 1 || number > len(bundle) {
		return "", false, nil
	}
	return bundle[number-1].Summary, true, nil
}

type ProposalPlace struct {
	ThreadID  int64
	ChatID    int64
	MessageID int64
}

func (s *Service) ProposalPlace(ctx context.Context, principalID, approvalID string) (ProposalPlace, bool, error) {
	record, found, err := s.repository.LoadApproval(ctx, approvalID)
	if err != nil {
		return ProposalPlace{}, false, err
	}
	if !found || record.PrincipalID != principalID {
		return ProposalPlace{}, false, nil
	}
	bundle, err := s.repository.LoadBundle(ctx, record.BundleID)
	if err != nil {
		return ProposalPlace{}, false, err
	}
	place := ProposalPlace{ThreadID: record.ThreadID, ChatID: record.ChatID, MessageID: record.MessageID}
	if bundle = shown(bundle); len(bundle) > 0 {
		last := bundle[len(bundle)-1]
		place.ChatID, place.MessageID = last.ChatID, last.MessageID
	}
	return place, true, nil
}

func (s *Service) notifyRejected(ctx context.Context, records []Record) {
	for _, record := range records {
		s.mu.Lock()
		executor, _ := s.executorLocked(record.Tool)
		s.mu.Unlock()
		rejecter, ok := executor.(Rejecter)
		if !ok {
			continue
		}
		if err := rejecter.Rejected(context.WithoutCancel(ctx), record); err != nil {
			s.logger.ErrorContext(ctx, "approval.reject_hook_failed", "principal_id", record.PrincipalID, "approval_id", record.ID)
		}
	}
}

// Leaves out a record that another path finished first.
func (s *Service) finishPending(ctx context.Context, bundle []Record, status, reason string) ([]Record, error) {
	var done []Record
	for index := range bundle {
		record := &bundle[index]
		if record.Status != StatusPending {
			continue
		}
		finished, err := s.repository.FinishApproval(ctx, record.ID, StatusPending, status, reason, "", "")
		if err != nil {
			return done, err
		}
		record.Status, record.Reason = status, reason
		if finished {
			s.recordStatus(ctx, *record, record.Status)
			done = append(done, *record)
		}
		s.logger.InfoContext(ctx, "approval.resolved", "principal_id", record.PrincipalID, "approval_id", record.ID, "bundle_id", record.BundleID, "status", record.Status, "reason", record.Reason)
	}
	return done, nil
}

func (s *Service) execute(ctx context.Context, record Record) Record {
	s.mu.Lock()
	executor, bound := s.executorLocked(record.Tool)
	s.mu.Unlock()
	status, reason, outcome, userText := StatusFailed, ReasonNoExecutor, "", ""
	if bound {
		if err := s.repository.StartApproval(ctx, record.ID, s.now()); err != nil {
			// Without the mark a restart would report the action as never run, so it is not run.
			s.logger.ErrorContext(ctx, "approval.start_failed", "principal_id", record.PrincipalID, "approval_id", record.ID)
			bound, reason = false, ReasonExecutorFailed
		}
	}
	if bound {
		var succeeded bool
		succeeded, reason, outcome, userText, _ = s.runExecutor(ctx, executor, record)
		if succeeded {
			status = StatusExecuted
		}
	}
	if _, err := s.repository.FinishApproval(context.WithoutCancel(ctx), record.ID, StatusConfirmed, status, reason, outcome, userText); err != nil {
		s.logger.ErrorContext(ctx, "approval.finish_failed", "principal_id", record.PrincipalID, "approval_id", record.ID, "status", status)
	}
	record.Status, record.Reason, record.Outcome, record.UserOutcome = status, reason, outcome, userText
	s.recordStatus(ctx, record, status)
	s.logger.InfoContext(ctx, "approval.resolved", "principal_id", record.PrincipalID, "approval_id", record.ID, "bundle_id", record.BundleID, "status", status, "reason", reason)
	return record
}

// An action whose integration was switched off since it was proposed is not run.
func (s *Service) runExecutor(ctx context.Context, executor Executor, record Record) (bool, string, string, string, json.RawMessage) {
	ctx = locale.With(ctx, s.language(ctx, record))
	if switched, ok := executor.(integration.Switched); ok {
		s.mu.Lock()
		switches := s.switches
		s.mu.Unlock()
		sw := switched.Switch()
		enabled, err := switches.Enabled(ctx, record.PrincipalID, sw)
		if err != nil {
			return false, ReasonExecutorFailed, "", "", nil
		}
		if !enabled {
			return false, ReasonDisabled, sw.UserOffText(), "", nil
		}
	}
	executionCtx, cancel := context.WithTimeout(ctx, executionTimeout)
	defer cancel()
	result, err := executor.ExecuteApproved(executionCtx, record)
	var actionErr *ActionError
	switch {
	case err == nil:
		return true, "", result.Text, result.UserText, result.Undo
	case errors.As(err, &actionErr):
		return false, actionErr.Reason, actionErr.Text, actionErr.UserText, nil
	case errors.Is(err, context.DeadlineExceeded):
		return false, ReasonTimeout, "", "", nil
	case errors.Is(err, context.Canceled):
		return false, ReasonInterrupted, "", "", nil
	default:
		return false, ReasonExecutorFailed, "", "", nil
	}
}

func (s *Service) report(ctx context.Context, records []Record) {
	s.dropIntents(records)
	resolved := records[:0:0]
	for _, record := range records {
		if record.Mode == ModeDirect && record.Reason == ReasonUndoInterrupted {
			s.logger.WarnContext(ctx, "approval.undo.interrupted", "principal_id", record.PrincipalID, "approval_id", record.ID, "tool", record.Tool)
			s.addNotice(record)
			s.showDirect(ctx, record)
			continue
		}
		resolved = append(resolved, record)
	}
	records = resolved
	for _, record := range records {
		status := record.Status
		if record.Reason == ReasonReplaced {
			status = "replaced"
		}
		s.recordStatus(ctx, record, status)
		s.logger.InfoContext(ctx, "approval.resolved", "principal_id", record.PrincipalID, "approval_id", record.ID, "bundle_id", record.BundleID, "status", record.Status, "reason", record.Reason)
	}
	for _, changed := range groupBundles(records) {
		bundle, err := s.repository.LoadBundle(ctx, changed[0].BundleID)
		bundle = shown(bundle)
		if err != nil || len(bundle) == 0 {
			bundle = changed
		}
		s.rememberNotice(bundle)
		last := bundle[len(bundle)-1]
		if last.ChatID == 0 || last.MessageID == 0 || last.Mode == ModeDirect {
			continue
		}
		if err := s.deliverer.EditText(ctx, last.ChatID, last.MessageID, bundleShown(bundle, s.language(ctx, last))); err != nil {
			s.logger.WarnContext(ctx, "approval.report.failed", "principal_id", last.PrincipalID, "bundle_id", last.BundleID, "error", err)
		}
	}
}

func groupBundles(records []Record) [][]Record {
	var bundles [][]Record
	index := make(map[string]int)
	for _, record := range records {
		position, seen := index[record.BundleID]
		if !seen {
			position = len(bundles)
			index[record.BundleID] = position
			bundles = append(bundles, nil)
		}
		bundles[position] = append(bundles[position], record)
	}
	return bundles
}

// The model never saw the outcome, so without the notice it would assume its proposals are still
// waiting.
func (s *Service) rememberNotice(bundle []Record) {
	if offered(bundle) {
		return
	}
	var notices []string
	for _, record := range bundle {
		// An unattended action was made in no conversation, and its caller reports it itself.
		if record.Reason == ReasonReplaced || record.Reason == ReasonWithdrawn || strings.HasPrefix(record.RequestID, UnattendedRequest) {
			continue
		}
		if entry := noticeText(record); entry != "" {
			notices = append(notices, entry)
		}
	}
	if len(notices) == 0 {
		return
	}
	text := notices[0]
	if len(notices) > 1 {
		text = fmt.Sprintf("Your %d proposals were shown and resolved together. ", len(notices))
		for index, entry := range notices {
			text += fmt.Sprintf("(%d) %s ", index+1, entry)
		}
		text = strings.TrimSpace(text)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	private := false
	for _, record := range bundle {
		bound, _ := s.executorLocked(record.Tool)
		executor, ok := bound.(PrivateExecutor)
		private = private || record.Outcome != "" && ok && executor.PrivateOutcomes()
	}
	s.notices[lane{bundle[0].PrincipalID, bundle[0].ThreadID}] = notice{text: text, private: private}
}

type notice struct {
	text    string
	private bool
}

func (s *Service) PendingNotice(principalID string) string {
	text, _ := s.TakeNotice(principalID)
	return text
}

func (s *Service) TakeNotice(principalID string) (string, bool) {
	return s.TakeLaneNotice(principalID, 0)
}

func (s *Service) TakeLaneNotice(principalID string, threadID int64) (string, bool) {
	key := lane{principalID, threadID}
	s.mu.Lock()
	defer s.mu.Unlock()
	pending := s.notices[key]
	delete(s.notices, key)
	// The turn taking the outcome answers it, so a continuation deferred for it has nothing to do.
	delete(s.continuations, key)
	return pending.text, pending.private
}

func noticeText(record Record) string {
	if record.Mode == ModeDirect {
		return directNoticeText(record)
	}
	switch record.Status {
	case StatusExecuted:
		return strings.TrimSpace("The user confirmed your " + record.Tool + " proposal and it was executed. " + record.Outcome)
	case StatusRejected:
		if record.Reason == ReasonLeftOut {
			return "The user left out your " + record.Tool + " proposal; nothing was written, and it is no longer waiting."
		}
		return "The user rejected your " + record.Tool + " proposal; nothing was written, and it is no longer waiting."
	case StatusExpired:
		return "Your " + record.Tool + " proposal expired without an answer; nothing was written, and it is no longer waiting."
	case StatusFailed:
		if record.Outcome != "" {
			return "Your " + record.Tool + " proposal was confirmed but failed: " + record.Outcome
		}
		return "Your " + record.Tool + " proposal was confirmed but failed; check the target before proposing it again."
	default:
		return ""
	}
}

func ParseCallback(data string) (action, id string, ok bool) {
	rest, found := strings.CutPrefix(data, "approval:")
	if !found {
		return "", "", false
	}
	action, id, found = strings.Cut(rest, ":")
	if !found || (action != ActionConfirm && action != ActionReject && action != ActionPreview) || len(id) != IDLength {
		return "", "", false
	}
	return action, id, true
}

func callbackData(action, id string) string {
	return "approval:" + action + ":" + id
}

func messageRanges(bundle []Record, start int) [][2]int {
	var ranges [][2]int
	from, units := start, 0
	for index := start; index < len(bundle); index++ {
		cost := utf16Units(bundle[index].Summary) + 2
		if index > from && units+cost > bundleSummaryUnits {
			ranges = append(ranges, [2]int{from, index})
			from, units = index, 0
		}
		units += cost
	}
	return append(ranges, [2]int{from, len(bundle)})
}

// Records withdrawn before any message showed them are left out, so the numbering matches what the
// user saw.
func shown(bundle []Record) []Record {
	visible := make([]Record, 0, len(bundle))
	for _, record := range bundle {
		if record.Reason != ReasonWithdrawn || record.MessageID != 0 {
			visible = append(visible, record)
		}
	}
	return visible
}

func bundleShown(bundle []Record, language locale.Language) Shown {
	last := bundle[len(bundle)-1]
	from := len(bundle) - 1
	for last.MessageID != 0 && from > 0 && bundle[from-1].MessageID == last.MessageID {
		from--
	}
	return messageShown(bundle, from, len(bundle), language)
}

var (
	changesTogether = locale.N(
		"%[1]d change, confirmed or rejected together:",
		"%[1]d changes, confirmed or rejected together:",
		"%[1]d изменение подтверждается или отклоняется вместе:",
		"%[1]d изменения подтверждаются или отклоняются вместе:",
		"%[1]d изменений подтверждаются или отклоняются вместе:",
	)
	changeOfTogether    = locale.T("Change %[1]d of %[2]d, confirmed or rejected together:", "Изменение %[1]d из %[2]d подтверждается или отклоняется вместе:")
	changesSpanTogether = locale.T("Changes %[1]d-%[2]d of %[3]d, confirmed or rejected together:", "Изменения %[1]d–%[2]d из %[3]d подтверждаются или отклоняются вместе:")
	ChangeCount         = locale.N("%[1]d change", "%[1]d changes", "%[1]d изменение", "%[1]d изменения", "%[1]d изменений")
	tallyPart           = locale.T("%[1]d %[2]s", "%[2]s: %[1]d")
	expiresInLine       = locale.T("Expires in %[1]s.", "Истекает через %[1]s.")
	confirmedLine       = locale.T("Confirmed; executing.", "Подтверждено, выполняется.")
	doneLine            = locale.T("Done. %[1]s", "Готово. %[1]s")
	withdrawnLine       = locale.T("Withdrawn by the assistant; nothing was written.", "Отозвано ассистентом, ничего не записано.")
	leftOutLine         = locale.T("Left out; nothing was written.", "Пропущено, ничего не записано.")
	rejectedLine        = locale.T("Rejected; nothing was written.", "Отклонено, ничего не записано.")
	replacedLine        = locale.T("Replaced by a newer proposal; nothing was written.", "Заменено более новым предложением, ничего не записано.")
	restartExpiredLine  = locale.T("Expired because the assistant restarted; nothing was written.", "Срок истёк: ассистент перезапустился, ничего не записано.")
	expiredLine         = locale.T("Expired; nothing was written.", "Истекло, ничего не записано.")
	interruptedLine     = locale.T("The assistant restarted while executing this; check whether it took effect before trying again.", "Ассистент перезапустился во время выполнения; проверь, сработало ли изменение, прежде чем пробовать снова.")
	timedOutLine        = locale.T("Execution timed out; check the target before trying again.", "Выполнение заняло слишком много времени; проверь, что получилось, прежде чем пробовать снова.")
	failedEarlyLine     = locale.T("Execution failed before anything was written.", "Не удалось выполнить: ничего не было записано.")
	failedWithLine      = locale.T("Failed. %[1]s", "Не удалось. %[1]s")
	failedLine          = locale.T("Failed.", "Не удалось.")
	lessThanAMinute     = locale.T("less than a minute", "меньше минуты")
	minutesLeft         = locale.N("%[1]d minute", "%[1]d minutes", "%[1]d минуту", "%[1]d минуты", "%[1]d минут")
	hoursLeft           = locale.N("%[1]d hour", "%[1]d hours", "%[1]d час", "%[1]d часа", "%[1]d часов")
	intentWarning       = locale.T("⚠️ This does not look like something you asked for. Check it carefully before confirming.", "⚠️ Похоже, это не по твоей просьбе. Внимательно проверь, прежде чем подтверждать.")
	directIntentWarning = locale.T("⚠️ This does not look like something you asked for. Check it, and press Undo if it is wrong.", "⚠️ Похоже, это не по твоей просьбе. Проверь и нажми «Отменить», если это ошибка.")
	suspicionLine       = locale.T("This conversation read text that tried to instruct the assistant.", "В этом разговоре прочитан текст, который пытался давать указания ассистенту.")
	changeWords         = []struct {
		state ChangeState
		key   string
		text  locale.Text
	}{
		{ChangeWaiting, "waiting", locale.T("waiting", "ожидает")},
		{ChangeExecuting, "executing", locale.T("executing", "выполняется")},
		{ChangeDone, "done", locale.T("done", "готово")},
		{ChangeRejected, "rejected", locale.T("rejected", "отклонено")},
		{ChangeLeftOut, "left out", locale.T("left out", "пропущено")},
		{ChangeWithdrawn, "withdrawn", locale.T("withdrawn", "отозвано")},
		{ChangeExpired, "expired", locale.T("expired", "истекло")},
		{ChangeReplaced, "replaced", locale.T("replaced", "заменено")},
		{ChangeFailed, "failed", locale.T("failed", "не удалось")},
	}
)

func StateWords(language locale.Language) map[ChangeState]string {
	words := make(map[ChangeState]string, len(changeWords))
	for _, word := range changeWords {
		words[word.state] = word.text.In(language)
	}
	return words
}

func messageShown(bundle []Record, from, to int, language locale.Language) Shown {
	heading := ""
	if from == 0 && bundle[0].Heading != "" {
		heading = bundle[0].Heading + "\n\n"
	}
	if bundle[to-1].Widget == ChangesWidget && len(bundle) > 1 {
		return changesShown(bundle, language)
	}
	view := Shown{Caption: captionLine(bundle, language), Widget: bundle[to-1].Widget, ID: bundle[0].BundleID, Language: language}
	if len(bundle) > 1 {
		view.Changes = changesOf(bundle, language)
	}
	if len(bundle) == 1 {
		view.Body, view.Status = heading+bundle[0].Summary, statusLine(bundle[0], maximumSummaryRunes, language)
		return withStatus(view)
	}
	shared := statusLine(bundle[0], bundleOutcomeRunes, language)
	for _, record := range bundle[1:] {
		if statusLine(record, bundleOutcomeRunes, language) != shared {
			shared = ""
			break
		}
	}
	var builder strings.Builder
	builder.WriteString(heading)
	switch {
	case from == 0:
		builder.WriteString(changesTogether.FormatIn(language, len(bundle)))
	case to-from == 1:
		builder.WriteString(changeOfTogether.FormatIn(language, to, len(bundle)))
	default:
		builder.WriteString(changesSpanTogether.FormatIn(language, from+1, to, len(bundle)))
	}
	for index := from; index < to; index++ {
		fmt.Fprintf(&builder, "\n\n%d. %s", index+1, bundle[index].Summary)
		if shared == "" {
			builder.WriteString("\n" + statusLine(bundle[index], bundleOutcomeRunes, language))
		}
	}
	view.Body = builder.String()
	switch {
	case to < len(bundle):
		view.Text = view.Body
	case shared != "":
		view.Status = shared
		view = withStatus(view)
	default:
		view.Text, view.Status = view.Body, capitalize(tally(bundle, language))+"."
	}
	return view
}

func changesShown(bundle []Record, language locale.Language) Shown {
	var builder strings.Builder
	if bundle[0].Heading != "" {
		builder.WriteString(bundle[0].Heading + "\n\n")
	}
	changes := changesOf(bundle, language)
	for index, change := range changes {
		if index > 0 {
			builder.WriteString("\n")
		}
		fmt.Fprintf(&builder, "%d. %s", index+1, change.Title)
		if change.Outcome != "" {
			builder.WriteString("\n" + change.Outcome)
		}
	}
	status := statusLine(bundle[0], bundleOutcomeRunes, language)
	if slices.ContainsFunc(bundle, func(record Record) bool { return record.Status != StatusPending }) {
		status = capitalize(tally(bundle, language)) + "."
	}
	body := builder.String()
	return Shown{
		Text: body, Body: body, Status: status, Caption: captionLine(bundle, language), Widget: ChangesWidget,
		ID: bundle[0].BundleID, Changes: changes, Heading: bundle[0].Heading, Language: language,
	}
}

func changesOf(bundle []Record, language locale.Language) []Change {
	changes := make([]Change, len(bundle))
	for index, record := range bundle {
		changes[index] = Change{Title: changeTitle(record), State: changeState(record), Text: record.Summary, Warned: flagged(record)}
		if record.Status != StatusPending {
			changes[index].Outcome = statusLine(record, bundleOutcomeRunes, language)
		}
		if record.Status == StatusExecuted {
			changes[index].Detail = clip.Runes(userOutcome(record), bundleOutcomeRunes)
		}
	}
	return changes
}

// A first line that ends with a colon only introduces the change, so the next line is joined to it.
func changeTitle(record Record) string {
	if record.Title != "" {
		return record.Title
	}
	return TitleOf(record.Summary)
}

// The user may have switched language since the proposal was made, so its warning can be in either
// one.
var warningPrefixes = []string{
	IntentWarning + "\n\n",
	DirectIntentWarning + "\n\n",
	intentWarning.In(locale.Russian) + "\n\n",
	directIntentWarning.In(locale.Russian) + "\n\n",
}

// The longest over the languages, so the room a summary needs does not depend on the line's
// language.
var suspicionUnits = max(utf16Units(suspicionLine.In(locale.English)), utf16Units(suspicionLine.In(locale.Russian)))

// Besides the screener's warning, records made before plan 0194 may start with the intent warning.
func flagged(record Record) bool {
	return strings.HasPrefix(record.Summary, "⚠️ ")
}

func withoutWarning(summary string) string {
	for _, prefix := range warningPrefixes {
		summary = strings.TrimPrefix(summary, prefix)
	}
	return summary
}

func TitleOf(summary string) string {
	summary = withoutWarning(summary)
	lines := strings.Split(summary, "\n")
	for len(lines) > 0 && (strings.HasPrefix(lines[0], "⚠️ ") || strings.TrimSpace(lines[0]) == "") {
		lines = lines[1:]
	}
	if len(lines) == 0 {
		return ""
	}
	first := strings.TrimSpace(lines[0])
	if strings.HasSuffix(first, ":") && len(lines) > 1 && strings.TrimSpace(lines[1]) != "" {
		return first + " " + strings.TrimSpace(lines[1])
	}
	return first
}

func changeState(record Record) ChangeState {
	key := statusKey(record)
	for _, word := range changeWords {
		if word.key == key {
			return word.state
		}
	}
	return ChangeRejected
}

func withStatus(shown Shown) Shown {
	shown.Text = shown.Body
	if shown.Status != "" {
		shown.Text += "\n\n" + shown.Status
	}
	return shown
}

func captionLine(bundle []Record, language locale.Language) string {
	line := ChangeCount.FormatIn(language, len(bundle))
	if len(bundle) == 1 {
		line = strings.TrimSuffix(summaryLine(bundle[0]), ":")
	}
	if slices.ContainsFunc(bundle, flagged) {
		line = "⚠️ " + line
	}
	if bundle[0].Heading != "" {
		line = bundle[0].Heading + ": " + line
	}
	if slices.ContainsFunc(bundle, func(record Record) bool { return record.Status != StatusPending }) {
		line += " — " + tally(bundle, language)
	}
	return line
}

func tally(bundle []Record, language locale.Language) string {
	var keys []string
	counts := make(map[string]int)
	for _, record := range bundle {
		key := statusKey(record)
		if counts[key] == 0 {
			keys = append(keys, key)
		}
		counts[key]++
	}
	if len(keys) == 1 {
		return statusWord(keys[0], language)
	}
	parts := make([]string, len(keys))
	for index, key := range keys {
		parts[index] = tallyPart.FormatIn(language, counts[key], statusWord(key, language))
	}
	return strings.Join(parts, ", ")
}

func statusKey(record Record) string {
	switch record.Status {
	case StatusPending:
		return "waiting"
	case StatusConfirmed:
		return "executing"
	case StatusExecuted:
		return "done"
	case StatusRejected:
		switch record.Reason {
		case ReasonWithdrawn:
			return "withdrawn"
		case ReasonLeftOut:
			return "left out"
		}
		return "rejected"
	case StatusExpired:
		if record.Reason == ReasonReplaced {
			return "replaced"
		}
		return "expired"
	case StatusFailed:
		return "failed"
	default:
		return record.Status
	}
}

func statusWord(key string, language locale.Language) string {
	for _, word := range changeWords {
		if word.key == key {
			return word.text.In(language)
		}
	}
	return key
}

func capitalize(text string) string {
	runes := []rune(text)
	if len(runes) == 0 {
		return text
	}
	runes[0] = unicode.ToUpper(runes[0])
	return string(runes)
}

func summaryLine(record Record) string {
	summary := record.Summary
	if record.Warned {
		summary = withoutWarning(summary)
	}
	line, _, _ := strings.Cut(summary, "\n")
	return clip.Runes(line, summaryLineRunes)
}

func userOutcome(record Record) string {
	if record.UserOutcome != "" {
		return record.UserOutcome
	}
	return record.Outcome
}

func modelStatusLine(record Record, limit int) string {
	record.UserOutcome = ""
	return statusLine(record, limit, locale.English)
}

func statusLine(record Record, limit int, language locale.Language) string {
	outcome := clip.Runes(userOutcome(record), limit)
	switch record.Status {
	case StatusPending:
		return expiresInLine.FormatIn(language, fmtMinutes(record.ExpiresAt.Sub(record.CreatedAt), language))
	case StatusConfirmed:
		return confirmedLine.In(language)
	case StatusExecuted:
		return doneLine.FormatIn(language, outcome)
	case StatusRejected:
		if record.Reason == ReasonWithdrawn {
			return withdrawnLine.In(language)
		}
		if record.Reason == ReasonLeftOut {
			return leftOutLine.In(language)
		}
		return rejectedLine.In(language)
	case StatusExpired:
		switch record.Reason {
		case ReasonReplaced:
			return replacedLine.In(language)
		case ReasonRestart:
			return restartExpiredLine.In(language)
		default:
			return expiredLine.In(language)
		}
	case StatusFailed:
		switch record.Reason {
		case ReasonInterrupted:
			return interruptedLine.In(language)
		case ReasonTimeout:
			return timedOutLine.In(language)
		case ReasonNoExecutor, ReasonExecutorFailed:
			return failedEarlyLine.In(language)
		default:
			if outcome != "" {
				return failedWithLine.FormatIn(language, outcome)
			}
			return failedLine.In(language)
		}
	default:
		return ""
	}
}

func fmtMinutes(duration time.Duration, language locale.Language) string {
	minutes := int((duration + time.Minute - 1) / time.Minute)
	if minutes < 1 {
		return lessThanAMinute.In(language)
	}
	if minutes >= 120 && minutes%60 == 0 {
		return hoursLeft.FormatIn(language, minutes/60)
	}
	return minutesLeft.FormatIn(language, minutes)
}

func SummaryFits(summary string) bool {
	return utf16Units(strings.TrimSpace(summary))+suspicionUnits+2 <= bundleSummaryUnits
}

// Equal actions must hash equally, and the stored form is exactly what will be executed.
func canonicalJSON(raw json.RawMessage) ([]byte, error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		raw = json.RawMessage("{}")
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil, err
	}
	var buffer bytes.Buffer
	if err := writeCanonical(&buffer, value); err != nil {
		return nil, err
	}
	return buffer.Bytes(), nil
}

func writeCanonical(buffer *bytes.Buffer, value any) error {
	switch typed := value.(type) {
	case map[string]any:
		keys := make([]string, 0, len(typed))
		for key := range typed {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		buffer.WriteByte('{')
		for index, key := range keys {
			if index > 0 {
				buffer.WriteByte(',')
			}
			encodedKey, err := json.Marshal(key)
			if err != nil {
				return err
			}
			buffer.Write(encodedKey)
			buffer.WriteByte(':')
			if err := writeCanonical(buffer, typed[key]); err != nil {
				return err
			}
		}
		buffer.WriteByte('}')
	case []any:
		buffer.WriteByte('[')
		for index, item := range typed {
			if index > 0 {
				buffer.WriteByte(',')
			}
			if err := writeCanonical(buffer, item); err != nil {
				return err
			}
		}
		buffer.WriteByte(']')
	default:
		encoded, err := json.Marshal(typed)
		if err != nil {
			return err
		}
		buffer.Write(encoded)
	}
	return nil
}

func newID() (string, error) {
	var value [idBytes]byte
	if _, err := rand.Read(value[:]); err != nil {
		return "", fmt.Errorf("generate approval identifier: %w", err)
	}
	return hex.EncodeToString(value[:]), nil
}

func utf16Units(text string) int {
	units := 0
	for _, r := range text {
		units += utf16.RuneLen(r)
	}
	return units
}
