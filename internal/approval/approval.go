// Package approval is the core approval state machine for confirmed actions: connectors propose
// exact actions during a turn, the bot shows the turn's proposals to the same user as one bundle
// with Confirm and Reject buttons, and the core executes each confirmed proposal exactly once
// through its connector.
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
	// StatusDone and StatusUndone end a direct action: made without asking, then possibly undone.
	StatusDone   = "done"
	StatusUndone = "undone"

	ModeProposed = "proposed"
	ModeDirect   = "direct"

	ReasonReplaced       = "replaced"
	ReasonRestart        = "restart"
	ReasonInterrupted    = "interrupted"
	ReasonTimeout        = "timeout"
	ReasonNoExecutor     = "no_executor"
	ReasonExecutorFailed = "executor_failed"
	// ReasonDisabled marks an action whose integration the principal switched off before it ran.
	ReasonDisabled = "disabled"
	// ReasonLeftOut marks a rejected record the user left out of a Confirm that ran the others.
	ReasonLeftOut = "left_out"
	// ReasonWithdrawn marks a rejected record the model withdrew itself.
	ReasonWithdrawn = "withdrawn"
	// ReasonUndoRefused marks a done record whose Undo was refused for good; its outcome says why.
	ReasonUndoRefused = "undo_refused"
	// ReasonUndoing marks a done record whose Undo is running; the restart sweep turns it into
	// ReasonUndoInterrupted, which a later press may still undo.
	ReasonUndoing         = "undoing"
	ReasonUndoInterrupted = "undo_interrupted"

	ActionConfirm = "confirm"
	ActionReject  = "reject"
	ActionPreview = "preview"

	DefaultLifetime      = 10 * time.Minute
	DefaultSweepInterval = 30 * time.Second
	maximumSummaryRunes  = 3000
	intentCheckTimeout   = 3 * time.Second
	// IntentWarning and DirectIntentWarning are the English warnings a proposal made before plan
	// 0194 may start with, in the language of its user at the time it was made.
	IntentWarning       = "⚠️ This does not look like something you asked for. Check it carefully before confirming."
	DirectIntentWarning = "⚠️ This does not look like something you asked for. Check it, and press Undo if it is wrong."
	// UndoWindow is how long the owner of a direct action can undo it.
	UndoWindow       = 24 * time.Hour
	executionTimeout = 45 * time.Second
	idBytes          = 8
	// IDLength is how many characters an approval's ID has.
	IDLength = idBytes * 2

	// MaximumBundleItems is how many actions one confirmation holds.
	MaximumBundleItems = 10
	// bundleSummaryUnits is the summary budget of one bundle message; it leaves room in Telegram's
	// 4096-unit message for the header, the expiry line, and a cut outcome line per item.
	bundleSummaryUnits = 2500
	bundleOutcomeRunes = 120
	// summaryLineRunes is how much of a summary's first line names the proposal in a caption or to
	// the model.
	summaryLineRunes = 80

	// ProposedText is what a write tool answers once its call is proposed for confirmation.
	ProposedText = prompt.Proposed
)

// ErrBundleFull is returned for a proposal that no longer fits the bundle waiting for confirmation.
var ErrBundleFull = errors.New("the batch of changes waiting for the user's confirmation is full; nothing was added. Tell the user to confirm or reject it first, then propose the rest")

// ErrBundleWaiting is returned by OfferIfIdle while a bundle in the tab still waits for the user.
var ErrBundleWaiting = errors.New("a batch of changes in this tab is still waiting for the user's confirmation; nothing was offered")

// ErrSummaryTooLong is returned for a proposal whose rendering cannot fit one message. It is
// refused instead of cut, because the confirmation must show the exact action.
var ErrSummaryTooLong = errors.New("the proposal is too long to show the user in full for confirmation; nothing was added. Propose a shorter one")

// Refused reports whether the error is a proposal refusal or a failed direct action, whose text
// tells the model what happened and what to do next.
func Refused(err error) bool {
	var failed *FailedError
	return errors.Is(err, ErrBundleFull) || errors.Is(err, ErrSummaryTooLong) || errors.As(err, &failed)
}

// FailedError is a direct action that was tried and failed; its text is for the model.
type FailedError struct {
	Text string
}

func (e *FailedError) Error() string { return e.Text }

// Proposal is what a connector asks the user to confirm, or acts on at once in a clean turn: the
// exact tool call and its rendering.
type Proposal struct {
	Tool      string
	Arguments json.RawMessage
	Summary   string
	// Title names the change in a list when its summary starts with something other than the
	// change, such as where a card came from; without one the title is read from the summary.
	Title  string
	Intent Intent
	// Strict lets Act act directly only while the conversation has read no third-party content at
	// all, the household's own devices included.
	Strict bool
	// ActAfterOutside lets Act act at once after the conversation read outside content, when the
	// intent gate judges the action requested and its executor can undo it. Without it such a
	// conversation proposes, as plan 0051 requires.
	ActAfterOutside bool
}

type outsideOriginKey struct{}

// WithOutsideOrigin marks the context of a direct action made after the conversation read outside
// content.
func WithOutsideOrigin(ctx context.Context) context.Context {
	return context.WithValue(ctx, outsideOriginKey{}, true)
}

// OutsideOrigin reports whether the executor runs a direct action made after the conversation read
// outside content, so what it stores must not become trusted instruction text.
func OutsideOrigin(ctx context.Context) bool {
	marked, _ := ctx.Value(outsideOriginKey{}).(bool)
	return marked
}

// Intent is a short description of a proposed action for the intent check, which sends it to an
// external service after redaction. It must never carry bodies, IDs, URLs or paths: only a verb,
// the kind of target, and its human-readable name. A change that renames its target also carries
// the new name, so a request that names only the new values still reads as requested.
type Intent struct {
	Verb       string
	TargetKind string
	TargetName string
	NewName    string
}

// IntentChecker judges whether a proposed action looks like something the user asked for.
type IntentChecker interface {
	// Mismatch reports true when the action does not look requested.
	Mismatch(ctx context.Context, principalID, tool string, intent Intent) (bool, error)
}

// IntentGate judges, before a direct action is made, whether it looks like something the user asked
// for. With outside set it judges the user's own recent messages only, because the conversation has
// read outside content that could have shaped the assistant's words.
type IntentGate interface {
	Judge(ctx context.Context, principalID, tool string, intent Intent, outside bool) (IntentVerdict, error)
}

// IntentVerdict is what the intent gate concluded. Judged is false when it could not judge, and
// Requested then means nothing.
type IntentVerdict struct {
	Judged    bool
	Requested bool
}

// Record is the durable approval. Arguments hold the canonical form whose hash is stored. Records
// proposed in one turn share a bundle, named by its first record's ID and ordered by position.
type Record struct {
	ID          string
	BundleID    string
	Position    int
	PrincipalID string
	Tool        string
	Arguments   json.RawMessage
	Hash        string
	Summary     string
	// Title is the proposal's own title, empty when the summary names the change.
	Title  string
	Status string
	Reason string
	// Outcome is the outcome line in English, which the model reads; UserOutcome is the same line in
	// the language of the user it was made for, empty when the executor wrote none, and then the
	// user reads Outcome.
	Outcome     string
	UserOutcome string
	// Warned reports that the intent check judged the record unrequested. Records made before plan
	// 0194 also start their summary with the warning, in the language the user had then.
	Warned    bool
	ChatID    int64
	MessageID int64
	// ThreadID is the Telegram tab of the turn that made the record, or zero for the main view.
	ThreadID   int64
	CreatedAt  time.Time
	ExpiresAt  time.Time
	StartedAt  time.Time
	FinishedAt time.Time
	// Mode tells a proposal from a direct action.
	Mode string
	// RequestID is the chat request the record was made in, which a direct action always has, or an
	// unattended action's UnattendedRequest key; a proposal made outside a chat request has none.
	RequestID string
	// Undo is the payload a done direct action's executor returned to reverse it, until UndoUntil.
	Undo      json.RawMessage
	UndoUntil time.Time
	// Heading is what a bundle offered outside a chat turn is shown under; a chat turn's bundle has
	// none.
	Heading string
	// Widget is the kind of Telegram widget the message showing the record is, which has no text;
	// a text message has none.
	Widget WidgetKind
	// Silent is set on every record of a bundle offered silently, whose messages are sent without a
	// notification.
	Silent bool
}

// WidgetKind names the view a widget message runs, which decides the data an edit of it sends.
type WidgetKind string

const (
	// NotWidget is a text message.
	NotWidget WidgetKind = ""
	// ProposalWidget shows one proposal's text with its controls.
	ProposalWidget WidgetKind = "proposal"
	// ChangesWidget lists the changes of a proposal.
	ChangesWidget WidgetKind = "changes"
)

// Outcome is the content-free result line of an executed action, such as a created page URL.
type Outcome struct {
	// Text is the English line the model reads, in act results and Undo notices.
	Text string
	// UserText is the same line in the user's language, which the status line shows when it is set.
	// It never reaches the model.
	UserText string
	// Undo is what reverses a direct action, such as a created object's ID or the values it
	// replaced. It is kept apart from the arguments, whose hash stays canonical, and an action
	// without it cannot be undone.
	Undo json.RawMessage
}

// Undoer is implemented by an executor whose direct actions can be undone. Undo reverses the action
// of a done record from the payload its execution returned in Outcome.Undo. It returns an
// *UndoRefusal when the object changed since or is gone; any other error leaves the action
// undoable, so the user can try again.
type Undoer interface {
	Undo(ctx context.Context, record Record, undo json.RawMessage) (Outcome, error)
}

// UndoRefusal refuses an Undo for good, with the reason shown to the user.
type UndoRefusal struct {
	Reason string
	// UserReason is Reason in the user's language, shown to the user when it is set.
	UserReason string
}

func (e *UndoRefusal) Error() string { return "undo refused: " + e.Reason }

// Exposure tells Act whether the calling turn may act without asking: whether it answers the user's
// own message, and whether it has read content that must not steer such an action. It reads the
// turn from the call's context, which this package cannot do itself without an import cycle.
type Exposure interface {
	// UserChatRequest returns the chat request of a call whose run answers a message the user wrote;
	// any other call reports false.
	UserChatRequest(ctx context.Context) (string, bool)
	// External reports whether the call's run or conversation has read text from outside the
	// household.
	External(ctx context.Context, principalID string) bool
	// Exposed reports whether the call's run or conversation has read any third-party content, the
	// household's own devices included.
	Exposed(ctx context.Context, principalID string) bool
	// Suspicious reports whether the call's run or conversation has read content the screener
	// flagged as instructions aimed at the assistant.
	Suspicious(ctx context.Context, principalID string) bool
}

// ChatTurns names the chat request of a call made in a chat turn, a continuation's or a
// reconsider's included, read from the call's context as Exposure does.
type ChatTurns interface {
	ChatRequest(ctx context.Context) (string, bool)
}

// ActionError marks a failed execution with a short reason word and the sentence shown to the user.
type ActionError struct {
	Reason string
	Text   string
	// UserText is Text in the user's language, shown to the user when it is set.
	UserText string
}

func (e *ActionError) Error() string { return "action failed: " + e.Reason }

// Executor is implemented by a connector for the tools it proposes. It runs only confirmed
// records and must be safe against a second call for the same record never happening.
type Executor interface {
	ActionTools() []string
	ExecuteApproved(context.Context, Record) (Outcome, error)
}

// Rejecter is implemented by an executor told when the user explicitly rejects one of its
// proposals, by rejecting the bundle or by leaving the change out of a Confirm. A proposal that
// expires or is replaced does not reach it. A failure is logged and never blocks the rejection.
type Rejecter interface {
	Rejected(context.Context, Record) error
}

// PrivateExecutor is implemented by an executor whose outcome text may retell Notion page content
// or NAS file contents, such as a table's property names in a rejected write. A notice carrying
// such an outcome makes the conversation that receives it private.
type PrivateExecutor interface {
	PrivateOutcomes() bool
}

// Previewer is implemented by an executor whose proposals can be tried once before the user
// confirms them, without any of their effects.
type Previewer interface {
	// Previewable reports whether the pending record has something to preview.
	Previewable(context.Context, Record) bool
	// Preview runs the record's proposed action once without saving anything. An error means the
	// preview was interrupted and nothing should be shown.
	Preview(context.Context, Record) (Preview, error)
}

// Preview is what one previewed proposal produced, under the name the user knows it by.
type Preview struct {
	Name string
	Text string
}

type Repository interface {
	// CreateApproval stores a pending record. A record whose bundle is its own starts a new bundle
	// after expiring every pending record of the principal with ReasonReplaced, and those are
	// returned; any other record joins its bundle.
	CreateApproval(context.Context, Record) ([]Record, error)
	// CreateApprovals stores the records of one bundle as CreateApproval does, all or none.
	CreateApprovals(context.Context, []Record) ([]Record, error)
	LoadApproval(context.Context, string) (Record, bool, error)
	// LoadBundle returns a bundle's records in position order.
	LoadBundle(ctx context.Context, bundleID string) ([]Record, error)
	// PendingApprovals returns the principal's pending records of one tab in position order.
	PendingApprovals(ctx context.Context, principalID string, threadID int64) ([]Record, error)
	// ConfirmBundle moves the pending, unexpired records of the principal's bundle to confirmed,
	// reporting whether any moved.
	ConfirmBundle(ctx context.Context, bundleID, principalID string, now time.Time) (bool, error)
	// StartApproval marks a confirmed record as executing, so a restart can tell it from one that
	// never ran.
	StartApproval(ctx context.Context, id string, now time.Time) error
	// FinishApproval moves a record to a terminal status with a reason, the English outcome and the
	// outcome in the user's language.
	FinishApproval(ctx context.Context, id, from, status, reason, outcome, userOutcome string) (bool, error)
	// ConfirmChosen confirms the kept records of the principal's bundle and rejects the other
	// pending ones with ReasonLeftOut, in one transaction, only while a kept record is still
	// pending and unexpired. It returns the IDs of both sets, and changes nothing and returns none
	// when no kept record waits.
	ConfirmChosen(ctx context.Context, bundleID, principalID string, kept []string, now time.Time) (confirmed, leftOut []string, err error)
	// SetApprovalMessage records the chat, message and widget kind of the records without a reply
	// row. It marks records whose message failed as not delivered yet, with a zero message ID; a sent
	// message is recorded with SetApprovalShownMessage.
	SetApprovalMessage(ctx context.Context, ids []string, chatID, messageID int64, widget WidgetKind) error
	// SetApprovalShownMessage records the chat, the message that shows the principal's records and
	// the kind of widget it is, none for text, and in the same transaction records the message as a
	// reply of the chat request in that request's conversation. A request it does not know, such as
	// an unattended run's or none, records no reply.
	SetApprovalShownMessage(ctx context.Context, principalID, requestID string, ids []string, chatID, messageID int64, widget WidgetKind) error
	// MarkApprovalWarned marks a pending record, or a done direct one, as one the intent check
	// judged unrequested, leaving its summary as it is.
	MarkApprovalWarned(ctx context.Context, id string) error
	// ExpireApprovals moves every pending record past its expiry, or every pending and confirmed
	// record when all is set, to expired, or to failed for a confirmed record that had started,
	// returning the changed records. With all set it also marks a done record whose Undo was running
	// with ReasonUndoInterrupted, leaving it done.
	ExpireApprovals(ctx context.Context, now time.Time, all bool) ([]Record, error)
	// UndeliveredApprovals returns pending records whose chat is known but whose message never
	// reached Telegram.
	UndeliveredApprovals(context.Context) ([]Record, error)
	// CreateDirectApproval stores a direct record already confirmed and started, leaving every
	// bundle alone.
	CreateDirectApproval(context.Context, Record) error
	// FinishDirectApproval moves a confirmed direct record to done or failed, keeping the undo
	// payload of a done one until undoUntil.
	FinishDirectApproval(ctx context.Context, id, status, reason, outcome, userOutcome string, undo json.RawMessage, undoUntil time.Time) (bool, error)
	// DirectApprovals returns the direct records of a chat request in the order they were made.
	DirectApprovals(ctx context.Context, principalID, requestID string) ([]Record, error)
	// UnsentDirectApprovals returns the principal's done and undone direct records of one tab that
	// no message shows yet and that are still inside their undo window, in the order they were made,
	// leaving out unattended ones.
	UnsentDirectApprovals(ctx context.Context, principalID string, threadID int64, now time.Time) ([]Record, error)
	// ShownDirectApprovals returns the principal's direct records that the message shows, in order.
	ShownDirectApprovals(ctx context.Context, principalID string, chatID, messageID int64) ([]Record, error)
	// FindDirectApproval returns the first direct record of the chat request with the same tool and
	// arguments.
	FindDirectApproval(ctx context.Context, principalID, tool, hash, requestID string) (Record, bool, error)
	// ClaimUndo marks the principal's done, undoable direct record with ReasonUndoing if its undo
	// deadline is after now, reporting whether it did, so only one press undoes it.
	ClaimUndo(ctx context.Context, id, principalID string, now time.Time) (bool, error)
	// CompleteUndo moves a claimed record to undone with the outcome of its Undo.
	CompleteUndo(ctx context.Context, id, outcome, userOutcome string) error
	// ReleaseUndo returns a claimed record to plain done with a reason and outcome. A spent one loses
	// its undo payload, so it cannot be pressed again.
	ReleaseUndo(ctx context.Context, id, reason, outcome, userOutcome string, spent bool) error
}

// Deliverer sends and updates the proposal messages in the user's chat.
type Deliverer interface {
	// SendText sends a message without buttons, for the parts of a bundle before the last, without a
	// notification when silent.
	SendText(ctx context.Context, chatID int64, text string, silent bool) (int64, error)
	// SendProposal sends the message with the buttons, or a widget standing for them when the
	// buttons ask for one and it can, and reports the kind of widget it sent, none for text.
	SendProposal(ctx context.Context, chatID int64, shown Shown, buttons Buttons) (int64, WidgetKind, error)
	// EditText replaces what a message shows and removes its buttons.
	EditText(ctx context.Context, chatID, messageID int64, shown Shown) error
	// EditProposal replaces what the message with the buttons shows, keeping the given buttons.
	EditProposal(ctx context.Context, chatID, messageID int64, shown Shown, buttons Buttons) error
	// SendPreview posts a preview's output as a reply to the proposal message.
	SendPreview(ctx context.Context, chatID, replyTo int64, text string) error
	// SendDirectActions posts a turn's "Done" message with one Undo button per row.
	SendDirectActions(ctx context.Context, chatID int64, actions DirectActions) (int64, error)
	// EditDirectActions replaces the text and the Undo buttons of a "Done" message.
	EditDirectActions(ctx context.Context, chatID, messageID int64, actions DirectActions) error
}

// Shown is what a proposal message shows. A text message shows Text. A widget shows Body, which is
// Text without any status line ending it, with Status apart from it and Caption, a single line,
// under it.
type Shown struct {
	Text string
	Body string
	// Status is where the proposal stands: its own status line, the line its items share, or how
	// many of them ended which way.
	Status string
	// Caption names what is proposed, and what became of it once anything is resolved.
	Caption string
	// Widget is the kind of widget the message is, as its record says.
	Widget WidgetKind
	// ID is the approval ID that the taps of a widget name, the one of the buttons' data.
	ID string
	// Changes lists the changes of a proposal of several, in the order the user sees them.
	Changes []Change
	// Heading is what an offered proposal is shown under; a chat turn's proposal has none.
	Heading string
	// Language is the language of the user the proposal is for, which a widget draws its labels in.
	Language locale.Language
	// Silent asks for the message to be sent without a notification, as its bundle was offered.
	Silent bool
}

// ChangeState is the short code of where one change of a proposal stands, which a widget maps to
// words.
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

// Change is one change of a proposal of several as a list shows it.
type Change struct {
	// Title is the first line of the summary after any intent warning, joined with the next line
	// when it ends with a colon.
	Title string
	State ChangeState
	// Warned reports that the change's summary starts with a warning, such as the screener's.
	Warned bool
	// Outcome is what became of a change that is no longer waiting.
	Outcome string
	// Detail is the outcome line of a done change without the word that says it is done.
	Detail string
	// Text is the change's whole summary.
	Text string
}

// ProposalChangedText answers a Confirm that names changes the proposal no longer has, in English;
// ProposalChanged is the same answer in the user's language.
const ProposalChangedText = "This proposal changed; look at it again."

var ProposalChanged = locale.T("This proposal changed; look at it again.", "Это предложение изменилось; посмотри его ещё раз.")

// DirectActions is a turn's "Done" message: its text and the Undo buttons of the actions that can
// still be undone, in order.
type DirectActions struct {
	Text string
	Undo []UndoButton
}

// UndoButton is one Undo button; Data is UndoCallback of its record's ID.
type UndoButton struct {
	Label string
	Data  string
}

// Buttons is the callback data of a bundle's buttons; an empty Preview leaves that button out.
// Widget asks for the buttons as the controls of a widget, which the deliverer sends as buttons
// instead when it cannot.
type Buttons struct {
	Confirm string
	Reject  string
	Preview string
	Widget  bool
	// Language is the language of the user the buttons are for.
	Language locale.Language
	// Kind asks for the whole proposal as one widget of that kind, with its changes in what is
	// shown. A deliverer that cannot send it sends nothing and returns message ID 0.
	Kind WidgetKind
}

// WidgetPreference reports whether a principal chose to have proposals sent as a widget.
type WidgetPreference interface {
	Enabled(ctx context.Context, principalID string) (bool, error)
}

type Config struct {
	Lifetime      time.Duration
	SweepInterval time.Duration
	// Now is the clock of proposal creation, expiry, and confirmation; nil means time.Now.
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
	// proposing serializes each principal's proposals, so parallel tool calls in one turn join the
	// same bundle. Bundles never span principals, so one principal's slow send holds no one else up.
	proposing map[string]*sync.Mutex
	executors map[string]Executor
	checker   IntentChecker
	gate      IntentGate
	exposure  Exposure
	telemetry Telemetry
	switches  integration.SwitchReader
	widgets   WidgetPreference
	languages locale.Preferences
	// conversations gives a record a chat request made the language of that request's conversation,
	// and turns names the chat request a proposal is made in.
	conversations locale.Conversations
	turns         ChatTurns
	intents       map[string]Intent
	// notices holds what became of resolved proposals per tab, so the outcome reaches the
	// conversation that made them.
	notices map[lane]notice
	// continuations holds, per tab, the turn a Confirm could not queue because another turn was in
	// flight; it runs after that turn is delivered if the outcome is still unanswered.
	continuations map[lane]func(context.Context)
	cancel        context.CancelFunc
	done          chan struct{}
	// runCtx is the context previews run in while the service is started.
	runCtx context.Context
	// previewing holds the bundles with a preview running, and pressed the answer given to each
	// Preview press, so a press Telegram delivers again starts nothing new.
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
		notices:       make(map[lane]notice),
		continuations: make(map[lane]func(context.Context)),
		intents:       make(map[string]Intent),
		proposing:     make(map[string]*sync.Mutex),
		previewing:    make(map[string]bool),
		pressed:       make(map[string]previewAnswer),
	}, nil
}

// Telemetry records the approval lifecycle.
type Telemetry interface {
	RecordApproval(ctx context.Context, principal, tool, status string, warned bool)
}

// SetTelemetry sets where the approval lifecycle is recorded, at wiring time before proposals.
func (s *Service) SetTelemetry(telemetry Telemetry) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.telemetry = telemetry
}

// recordStatus counts one lifecycle step. The intent check's verdict is read from the stored record
// so it survives a restart.
func (s *Service) recordStatus(ctx context.Context, record Record, status string) {
	s.mu.Lock()
	telemetry := s.telemetry
	s.mu.Unlock()
	if telemetry == nil {
		return
	}
	telemetry.RecordApproval(ctx, record.PrincipalID, record.Tool, status, record.Warned)
}

// SetIntentChecker enables the intent check on proposals delivered from now on.
func (s *Service) SetIntentChecker(checker IntentChecker) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.checker = checker
}

// SetIntentGate enables the intent gate on direct actions made from now on.
func (s *Service) SetIntentGate(gate IntentGate) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.gate = gate
}

// SetExposure enables direct actions, which are told apart from proposals by the exposure of the
// calling turn. Without it Act always proposes.
func (s *Service) SetExposure(exposure Exposure) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.exposure = exposure
}

// SetSwitches sets where the principals' integration switches are read, at wiring time before
// executors are registered.
func (s *Service) SetSwitches(switches integration.SwitchReader) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.switches = switches
}

// SetWidgets sets where the principals' choice of proposal widgets is read; without it every
// proposal is sent with buttons.
func (s *Service) SetWidgets(widgets WidgetPreference) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.widgets = widgets
}

// SetLanguages sets where the principals' interface languages are read, at wiring time. Without it
// every proposal is shown in the language of the context it is rendered in, English when it has none.
func (s *Service) SetLanguages(languages locale.Preferences) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.languages = languages
}

// SetConversations sets where the language of each conversation is read, and which chat request a
// proposal is made in, at wiring time. Without them every record but a direct action is shown in
// its principal's interface language.
func (s *Service) SetConversations(conversations locale.Conversations, turns ChatTurns) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.conversations, s.turns = conversations, turns
}

// language is the language a record is shown in, read from the store whatever work asks, so a
// background edit writes the language the record was made in. A record a chat request made follows
// the conversation of that request, even once it is closed; any other follows its principal's
// choice. A language that cannot be read leaves the context's.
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

// wantsWidget reports whether the principal's proposals go out as a widget; a choice that cannot
// be read sends them with buttons.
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

// RegisterExecutor binds a connector to the tools it can execute once confirmed. An executor that
// implements integration.Switched runs only while the principal has its integration on, so it
// needs the switches set first.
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
	return nil
}

// Start expires everything left unresolved by a previous process and begins the expiry sweep.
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

// Propose records an exact action for the principal. It joins the bundle of this turn's
// undelivered proposals, or starts a new bundle that replaces any pending one.
func (s *Service) Propose(ctx context.Context, principalID string, proposal Proposal) (Record, error) {
	records, err := s.ProposeAll(ctx, principalID, []Proposal{proposal})
	if err != nil {
		return Record{}, err
	}
	return records[0], nil
}

// ProposeAll records several actions that only make sense together, like Propose, but whole or not
// at all: a batch that does not fit the turn's bundle, or one of whose summaries is too long,
// records none of them.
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
		_, executable := s.executors[proposal.Tool]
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

// checkRoom refuses a batch that the bundle it would join cannot hold, before any of it is stored.
// A proposal identical to one already pending in that bundle takes no room, as store returns the
// pending one instead.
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

// store joins the record to the turn's bundle or starts a new one, returning the records it
// replaced. An identical proposal already in the bundle is returned instead of a new record. In a
// conversation the screener flagged, the summary ends with a line that says so.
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

// joinable reports whether the pending records are one bundle that this turn is still building:
// made by a chat turn, not yet sent, and young enough that a turn whose reply never went out does not pass its
// proposals, or a deadline about to lapse, to a later turn.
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

// lane is one Telegram tab of a principal; thread zero is the chat's main view.
type lane struct {
	principalID string
	threadID    int64
}

// AfterDelivery sends the "Done" messages of the unshown direct actions, then the undelivered
// bundle, of the context's tab to the chat once the turn's reply is out, and then starts a
// continuation deferred while that turn was in flight.
func (s *Service) AfterDelivery(ctx context.Context, principalID string, chatID int64) error {
	err := s.afterDelivery(ctx, principalID, chatID)
	s.runDeferredContinuation(ctx, lane{principalID, thread.From(ctx)})
	return err
}

// Staged reports whether a turn's reply will be followed by a card: a bundle of the context's tab
// not sent yet, or a direct action of the chat request that a "Done" message shows. A failed direct
// action is shown nowhere, so it does not count.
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

// DeferContinuation keeps the turn that should continue a confirmed request until the tab's
// in-flight turn is delivered, unless a turn takes the outcome first. A later deferral replaces an
// earlier one, since one notice holds every outcome not yet reported.
func (s *Service) DeferContinuation(principalID string, threadID int64, continuation func(context.Context)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.continuations[lane{principalID, threadID}] = continuation
}

// runDeferredContinuation starts the deferred continuation; a turn that took the outcome as its
// notice has already dropped it.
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

// checkIntents runs the intent check on every item of the bundle at once.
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

// checkIntent marks a proposal that does not look requested as warned, which telemetry counts; the
// user is shown no warning. The intent is used once, so a proposal resent after a failed delivery is
// not judged again.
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

// markWarned records that the intent check judged the record unrequested, and reports whether it
// was stored.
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

// send delivers the records of the bundle that no message shows yet, in as many messages as their
// summaries need. Only the last message has the buttons, and each record is in exactly one message.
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

// undeliverable remembers the chat of records whose message failed, so the sweep can retry them
// until the proposal expires.
func (s *Service) undeliverable(ctx context.Context, records []Record, chatID int64, err error) {
	_ = s.repository.SetApprovalMessage(ctx, recordIDs(records), chatID, 0, NotWidget)
	s.logger.WarnContext(ctx, "approval.proposal.undeliverable", "principal_id", records[0].PrincipalID, "bundle_id", records[0].BundleID, "error", err)
}

// sendChanges offers a proposal of several changes to the deliverer as one message with its changes
// in what it shows, when the principal wants widgets, and reports whether a message was sent. A
// deliverer that sends none leaves the proposal to go out as text.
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

// recordShown records the message that shows some of the records, credited to the request of the
// newest of them, which is the last: a direct group comes in creation order, and a bundle in
// position order, since a record that joins a bundle takes the next position but the first
// record's creation time.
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

// Pressed is what a button press did.
type Pressed struct {
	// Shown is what the proposal message should show now.
	Shown Shown
	// Owned is false for a press on another principal's proposal, which is ignored.
	Owned bool
	// Ran reports that this press confirmed a chat turn's bundle and ran its actions, so the model
	// has an outcome to continue from; a bundle offered outside a chat turn has no conversation to
	// continue.
	Ran bool
	// Buttons is the callback data of the controls the message keeps while anything in Shown still
	// waits; PressKept fills it.
	Buttons Buttons
	// Changed reports a Confirm that named changes the proposal no longer has, which resolved
	// nothing; Shown is the proposal as stored.
	Changed bool
}

// Press handles a Confirm or Reject press by the pressing principal.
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

// PressKept handles a Confirm that names which changes are kept: one flag per change as the user
// sees them, by position. The kept changes that still wait run in order and the pending ones left
// out end rejected with ReasonLeftOut. A Confirm that names another number of changes, or keeps
// none that waits, resolves nothing and is reported as Changed. Either way Shown is the proposal's
// stored state.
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
	// The changes are confirmed in the store, so they ran above whatever follows; the stored state
	// shows a withdrawal made meanwhile, and the bundle as it was left stands in when it cannot be
	// read.
	if current, err := s.repository.LoadBundle(ctx, record.BundleID); err == nil {
		bundle = shown(current)
	}
	s.rememberNotice(bundle)
	return s.stored(ctx, bundle, false, !offered(bundle)), nil
}

// stored is the answer to a press that names changes: the bundle as stored, with the buttons its
// message keeps while anything still waits.
func (s *Service) stored(ctx context.Context, bundle []Record, changed, ran bool) Pressed {
	pressed := Pressed{Shown: bundleShown(bundle, s.language(ctx, bundle[0])), Owned: true, Changed: changed, Ran: ran}
	if slices.ContainsFunc(bundle, func(record Record) bool { return record.Status == StatusPending }) {
		pressed.Buttons = s.buttons(ctx, bundle)
	}
	return pressed
}

// KeepIsCurrent reports, without changing anything, whether a Confirm that names which changes are
// kept still matches the principal's proposal: it names as many changes as the proposal shows, and
// keeps one that still waits, or nothing waits at all and the press only shows how the proposal
// ended.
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

// ChangeSummary returns the full summary of the change with the given number, counted from one as
// the user sees the proposal, whatever became of it. It reports false for another principal's
// proposal and for a number the proposal does not have.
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

// ProposalPlace is where a proposal's actions are shown: its tab, and the message that carries them.
type ProposalPlace struct {
	ThreadID  int64
	ChatID    int64
	MessageID int64
}

// ProposalPlace returns where the principal's proposal is shown and reports whether the proposal is
// the principal's, for a press that names neither a tab nor a message it can be trusted on.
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

// notifyRejected tells the executors that implement Rejecter about records the user rejected.
func (s *Service) notifyRejected(ctx context.Context, records []Record) {
	for _, record := range records {
		s.mu.Lock()
		executor := s.executors[record.Tool]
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

// finishPending moves the bundle's pending records to a terminal status, in place, and returns the
// ones this call finished, which leaves out a record another path finished first.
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
	executor, bound := s.executors[record.Tool]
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

// runExecutor runs a started record's action, returning whether it succeeded, the failure reason,
// the outcome line, the same line in the user's language when the executor wrote one, and the undo
// payload of a success. An action whose integration the principal has switched off since it was
// proposed is not run. The executor runs in the language the record is shown in, so the line it
// writes for the user is in it.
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

// report records records resolved without a press and edits each of their bundles' messages.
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

// groupBundles splits records into bundles, keeping their order.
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

// rememberNotice keeps what became of a resolved bundle until the principal's next turn, so the
// model answers from the outcome it never saw instead of assuming its proposals are still waiting.
// Only the latest resolution is kept, and proposals the model itself replaced need no notice.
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
		executor, ok := s.executors[record.Tool].(PrivateExecutor)
		private = private || record.Outcome != "" && ok && executor.PrivateOutcomes()
	}
	s.notices[lane{bundle[0].PrincipalID, bundle[0].ThreadID}] = notice{text: text, private: private}
}

type notice struct {
	text    string
	private bool
}

// PendingNotice takes the unreported proposal resolution of the principal's main view, if there is
// one.
func (s *Service) PendingNotice(principalID string) string {
	text, _ := s.TakeNotice(principalID)
	return text
}

// TakeNotice is PendingNotice that also reports whether an outcome in it may retell private
// content.
func (s *Service) TakeNotice(principalID string) (string, bool) {
	return s.TakeLaneNotice(principalID, 0)
}

// TakeLaneNotice is TakeNotice for the proposals made in one tab.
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

// ParseCallback splits proposal button data into its action and approval ID.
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

// messageRanges splits the records from start on into the messages that carry them: runs of
// records whose summaries fit the per-message budget, each record whole in one message.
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

// shown leaves out the records withdrawn before any message showed them, so a bundle is numbered
// and rendered as the user saw it, or will see it.
func shown(bundle []Record) []Record {
	visible := make([]Record, 0, len(bundle))
	for _, record := range bundle {
		if record.Reason != ReasonWithdrawn || record.MessageID != 0 {
			visible = append(visible, record)
		}
	}
	return visible
}

// bundleShown renders the message that carries the bundle's buttons, which is the last one.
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

// StateWords returns the word that says where a change in each state stands, in a language, which a
// widget draws.
func StateWords(language locale.Language) map[ChangeState]string {
	words := make(map[ChangeState]string, len(changeWords))
	for _, word := range changeWords {
		words[word.state] = word.text.In(language)
	}
	return words
}

// messageShown renders the records from to to of a bundle: a single proposal as itself, and more as
// a numbered list with each item's result under it, or one shared result at the end of the last
// message when they all ended the same way.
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

// changesShown renders a proposal of several changes as the list a changes widget draws: the
// numbered titles, each with what became of it, and under them where the proposal stands.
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

// changeTitle is the record's own title, or else the first line of its summary after any warning,
// joined with the next line when the first ends with a colon, so a title that only introduces the
// change still says what it is.
func changeTitle(record Record) string {
	if record.Title != "" {
		return record.Title
	}
	return TitleOf(record.Summary)
}

// warningPrefixes are the intent warnings in every language, each followed by the blank line that
// separates it from the summary. A proposal is read after the user may have switched language, so
// the warning it starts with can be either.
var warningPrefixes = []string{
	IntentWarning + "\n\n",
	DirectIntentWarning + "\n\n",
	intentWarning.In(locale.Russian) + "\n\n",
	directIntentWarning.In(locale.Russian) + "\n\n",
}

// suspicionUnits is the longest suspicion line in UTF-16 units over the languages, which the room a
// summary needs is checked against whatever language the line is written in.
var suspicionUnits = max(utf16Units(suspicionLine.In(locale.English)), utf16Units(suspicionLine.In(locale.Russian)))

// flagged reports whether a record's summary starts with a warning, such as the screener's for
// flagged text or the intent warning of a record made before plan 0194, which a list marks.
func flagged(record Record) bool {
	return strings.HasPrefix(record.Summary, "⚠️ ")
}

// withoutWarning drops the intent warning a summary starts with, in either language.
func withoutWarning(summary string) string {
	for _, prefix := range warningPrefixes {
		summary = strings.TrimPrefix(summary, prefix)
	}
	return summary
}

// TitleOf reads the title of a change from its summary: the first line after any leading lines that
// start with a warning's mark, joined with the next line when it ends with a colon.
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

// withStatus ends the text with the status, which a widget shows apart from the body.
func withStatus(shown Shown) Shown {
	shown.Text = shown.Body
	if shown.Status != "" {
		shown.Text += "\n\n" + shown.Status
	}
	return shown
}

// captionLine names what a bundle proposes in one line: a single proposal by the first line of its
// summary and more by their number, under the heading of an offered bundle and marked when any of
// their summaries starts with a warning. Once anything is resolved it adds what became of them.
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

// tally says what became of a bundle's records in a few words: the one word they share, or how
// many ended each way, in the order the bundle first shows each.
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

// statusKey is the English word for where a record stands, which says the state and is the key of
// its word in every language.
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

// statusWord writes a status key in a language; a status that has no word is written as stored.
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

// summaryLine is the first line of a record's summary after any intent warning, cut to
// summaryLineRunes.
func summaryLine(record Record) string {
	summary := record.Summary
	if record.Warned {
		summary = withoutWarning(summary)
	}
	line, _, _ := strings.Cut(summary, "\n")
	return clip.Runes(line, summaryLineRunes)
}

// userOutcome is the outcome line the user reads: the one in their language when the executor wrote
// it, otherwise the English one.
func userOutcome(record Record) string {
	if record.UserOutcome != "" {
		return record.UserOutcome
	}
	return record.Outcome
}

// modelStatusLine is statusLine as the model reads it: in English, from the English outcome.
func modelStatusLine(record Record, limit int) string {
	record.UserOutcome = ""
	return statusLine(record, limit, locale.English)
}

// statusLine says where a record stands, in the user's language, with its outcome cut to limit
// runes.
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

// SummaryFits reports whether a proposal's summary fits one bundle message with the suspicion line,
// so it can be shown whole.
func SummaryFits(summary string) bool {
	return utf16Units(strings.TrimSpace(summary))+suspicionUnits+2 <= bundleSummaryUnits
}

// canonicalJSON re-encodes arguments with sorted object keys and no insignificant whitespace so
// equal actions hash equally and the stored form is exactly what will be executed.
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
