package conversation

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"time"

	"github.com/vladar107/home-ai-assistant/internal/attachment"
	"github.com/vladar107/home-ai-assistant/internal/locale"
	"github.com/vladar107/home-ai-assistant/internal/modelcatalog"
	"github.com/vladar107/home-ai-assistant/internal/outbox"
	"github.com/vladar107/home-ai-assistant/internal/prompt"
	agentruntime "github.com/vladar107/home-ai-assistant/internal/runtime"
	"github.com/vladar107/home-ai-assistant/internal/thread"
	"github.com/vladar107/home-ai-assistant/internal/tools"
	"github.com/vladar107/home-ai-assistant/internal/turn"
	"github.com/vladar107/home-ai-assistant/internal/turnstate"
)

var ErrBusy = errors.New("a conversation turn is already pending")

// Wraps every Enqueue failure that a retry of the same request cannot cure.
var ErrInvalidRequest = errors.New("invalid conversation request")

const (
	ErrorKindTimeout       = turn.ErrorKindTimeout
	ErrorKindRuntime       = turn.ErrorKindRuntime
	ErrorKindToolProvider  = turn.ErrorKindToolProvider
	ErrorKindAttachments   = turn.ErrorKindAttachments
	ErrorKindNotConnected  = turn.ErrorKindNotConnected
	ErrorKindProviderQuota = turn.ErrorKindProviderQuota
	ErrorKindProviderAuth  = turn.ErrorKindProviderAuth
)

func TurnErrorKinds() []string { return turn.TurnErrorKinds() }

const (
	RequestStateQueued = "queued"
	RequestStateReady  = "ready"
)

// A conversation closed as CloseTabGone comes back when the user writes in its tab again; one
// closed as CloseTabClosed returns only when resumed.
const (
	CloseTabGone   = "tab_gone"
	CloseTabClosed = "tab_closed"
)

type ClosedLane struct {
	Lane      Lane
	SessionID string
}

// The turn engine owns the type because it keeps the lanes' turn slots.
type Lane = turn.Lane

func (r Request) Lane() Lane {
	return Lane{PrincipalID: r.PrincipalID, ThreadID: r.ThreadID}
}

// Nothing in the request is the user's own words.
func (r Request) onlyForwarded() bool {
	return r.Forwarded && strings.TrimSpace(r.Message) == ""
}

type Session struct {
	ID               string
	PrincipalID      string
	RuntimeSessionID string
}

type EnqueueInput struct {
	BotUserID         int64
	TelegramUpdateID  int64
	TelegramMessageID int64
	PrincipalID       string
	// Zero for the main view.
	ThreadID    int64
	ChatID      int64
	Message     string
	Attachments []attachment.Incoming
	// A reply to an answer from a closed conversation returns to that conversation. Zero when the
	// message is not a reply.
	ReplyToMessageID int64
	// The texts, captions, and transcripts of forwarded messages, which are someone else's rather than
	// the user's instruction.
	ForwardedText string
	// Set when anything in the turn was forwarded, a file without a caption included.
	Forwarded bool
}

type Request struct {
	ID                string
	PrincipalID       string
	ThreadID          int64
	ChatID            int64
	TelegramMessageID int64
	SessionID         string
	RuntimeSessionID  string
	Message           string
	State             string
	ResponseText      string
	ErrorKind         string
	CreatedAt         time.Time
	// Zero when the request did not switch conversations.
	ResumedFrom time.Time
	// Zero when it is not a reply.
	ReplyToMessageID int64
	OpensSession     bool
	Forwarded        bool
	ForwardedText    string
	// What the conversation is about, such as JobSubject of one job, or "".
	Subject string
	// The name the subject's job or watch last went by, or the trip's title; "" when none is kept.
	SubjectName string
	// Set only when the request moved its tab to a conversation about another job, watch, or trip
	// than the tab held before.
	SubjectLabel string
	// Counts only the chunks an earlier delivery attempt already sent.
	DeliveredChunks int
}

type EnqueueResult struct {
	Request Request
	Created bool
	Busy    bool
	// The session the request closed by returning to an earlier one, or by starting a conversation
	// about a job or watch.
	SwitchedFrom string
	// Set when the message replied to a conversation another tab holds; nothing was queued.
	// ElsewhereThread is zero for the main view.
	Elsewhere       bool
	ElsewhereThread int64
	ElsewhereTab    string
}

// The turn does not run. ThreadID is zero for the main view, and TabName is "" when it is not
// known.
type OpenElsewhereError struct {
	ThreadID int64
	TabName  string
}

func (e *OpenElsewhereError) Error() string { return "the conversation is open in another tab" }

// An object's subject is also the destination of its messages and what the tab registry records its
// tab as serving. An agent watch is such an object; a watch of another kind has no tab.
const (
	SubjectJob     = "job"
	SubjectWatch   = thread.ObjectWatch
	SubjectTrip    = thread.ObjectTrip
	SubjectProject = thread.ObjectProject
)

// ProjectLine returns "" when the project is gone.
type ProjectLines interface {
	ProjectLine(ctx context.Context, principalID, projectID string) (string, error)
}

func JobSubject(jobID string) string { return SubjectJob + ":" + jobID }

func WatchSubject(watchID string) string { return SubjectWatch + ":" + watchID }

func SplitSubject(subject string) (kind, id string) {
	kind, id, _ = strings.Cut(subject, ":")
	return kind, id
}

func SubjectLine(label string, resumedFrom time.Time) string {
	if resumedFrom.IsZero() {
		return "About “" + label + "”:"
	}
	return "About “" + label + "”, back in the conversation from " + resumedFrom.Format("2 January 2006") + "."
}

// A project that cannot be read is only named.
func (s *Service) subjectContext(ctx context.Context, request Request) string {
	switch kind, id := SplitSubject(request.Subject); kind {
	case SubjectJob:
		return prompt.AboutJob(request.SubjectName, id)
	case SubjectWatch:
		return prompt.AboutWatch(request.SubjectName, id)
	case SubjectTrip:
		return prompt.AboutTrip(request.SubjectName, id)
	case SubjectProject:
		if s.config.Projects != nil {
			line, err := s.config.Projects.ProjectLine(ctx, request.PrincipalID, id)
			if err == nil {
				return line
			}
			s.logger.WarnContext(ctx, "conversation.subject_unread", "principal_id", request.PrincipalID, "subject_kind", kind, "error", err)
		}
		return prompt.AboutProject(request.SubjectName, id, "its items could not be read.")
	}
	return ""
}

// More are read than listed, because earlier conversations without anything the user wrote are left
// out.
const (
	ListedSessions    = 10
	sessionCandidates = 30
)

// LastActive is local time.
type SessionSummary struct {
	ID         string
	Title      string
	Active     bool
	LastActive time.Time
	// Held by another tab, so it cannot be resumed here.
	Elsewhere bool
	ThreadID  int64
	TabName   string
}

type ResumeResult struct {
	Found     bool
	Busy      bool
	Elsewhere bool
	Current   bool
	// As it was last active before the switch.
	Session SessionSummary
}

func ResumedLine(lastActive time.Time) string {
	return "Back in the conversation from " + lastActive.Format("2 January 2006") + "."
}

type SessionRecord struct {
	ID               string
	RuntimeSessionID string
	Active           bool
	LastActive       time.Time
	// True once the conversation has read Notion page content or NAS file contents.
	Private bool
	// When the conversation first read third-party content, which household tool results count as,
	// and Notion or NAS content; zero when it has not.
	ExposedAt time.Time
	PrivateAt time.Time
	ThreadID  int64
	TabName   string
}

// RequestID is empty for a reply recorded before requests were.
type ReplyOrigin struct {
	SessionID string
	RequestID string
	SentAt    time.Time
	ThreadID  int64
}

type SwitchResult struct {
	Found     bool
	Busy      bool
	Elsewhere bool
	// False when the target already was the active session.
	Switched bool
	// Its last activity is from before the switch.
	Session SessionRecord
	// "" when none was active or the target already was.
	Previous string
}

type Repository interface {
	// Must be one transaction. It fills in each attachment's session from the session the request
	// joined.
	EnqueueConversation(context.Context, EnqueueInput, Session, string, []attachment.Record) (EnqueueResult, error)
	RecoverConversations(context.Context) ([]Lane, error)
	NextConversationRequest(context.Context, Lane) (Request, bool, error)
	ClaimConversationRequest(context.Context, string) (bool, error)
	SaveConversationResponse(context.Context, string, string, string) (bool, error)
	ClaimConversationDelivery(context.Context, string) (bool, error)
	ReleaseConversationDelivery(context.Context, string) error
	CancelConversationDelivery(context.Context, string) error
	MarkConversationDelivered(context.Context, string) error
	SaveConversationProgress(ctx context.Context, requestID string, chunks int) error
	CancelPendingConversation(context.Context, Lane) (bool, error)
	CancelPrincipalConversations(context.Context, string) (bool, error)
	// Also clears the lane's model choice, in the same transaction.
	ResetConversation(context.Context, Lane) (string, bool, error)
	LaneModel(context.Context, Lane) (agentruntime.ModelEffort, bool, error)
	SaveLaneModel(context.Context, Lane, agentruntime.ModelEffort) error
	ClearLaneModel(context.Context, Lane) error
	// Leaves the lane's requests as they are.
	CloseLane(ctx context.Context, lane Lane, reason string) (string, bool, error)
	// Leaves the lanes' requests and model choices as they are.
	CloseTabLanes(ctx context.Context) ([]ClosedLane, error)
	// Most recently active first.
	ConversationSessions(ctx context.Context, principalID string, limit int) ([]SessionRecord, error)
	// Does not switch while the lane has a turn pending or another tab holds the session.
	SwitchConversation(ctx context.Context, lane Lane, sessionID string) (SwitchResult, error)
	ConversationRuntimeSession(ctx context.Context, principalID, sessionID string) (string, bool, error)
	// Ascending and without repeats.
	SessionMessageIDs(ctx context.Context, principalID, sessionID string) ([]int64, error)
	RecordConversationReply(ctx context.Context, principalID, sessionID, requestID string, messageID int64) error
	ReplyOrigin(ctx context.Context, principalID string, messageID int64) (ReplyOrigin, bool, error)
	SetReplyFeedback(ctx context.Context, principalID string, messageID int64, class, emoji string) error
	DeleteReplyFeedback(ctx context.Context, principalID string, messageID int64) error
	ReplyReconsidered(ctx context.Context, principalID, key string) (bool, error)
	// Reports whether this call was the first.
	ClaimReplyReconsider(ctx context.Context, principalID, key string) (bool, error)
}

type Deliverer interface {
	// A zero message ID sends without a quote.
	SendReply(context.Context, int64, int64, string) error
	// Returns the sent message's ID and the tab it landed in.
	SendTrackedReply(context.Context, int64, int64, string) (int64, int64, error)
	SendTyping(context.Context, int64) error
	// An empty text shows Telegram's thinking placeholder.
	SendMessageDraft(ctx context.Context, chatID, draftID int64, text string, canStop bool) error
}

type History interface {
	// Returns "" when the user wrote nothing in the session.
	Title(ctx context.Context, principalID, runtimeSessionID string) (string, error)
}

type Telemetry interface {
	ContextLogger(context.Context, *slog.Logger) *slog.Logger
	StartConversationTurn(ctx context.Context, principal, safetyChecks string) (context.Context, func(string, string))
	RecordReply(ctx context.Context, principal, kind, outcome, safetyChecks string, duration time.Duration)
	RecordReplyStage(ctx context.Context, principal, stage string, duration time.Duration)
	RecordModelTurn(ctx context.Context, principal, safetyChecks string, calls int, promptTokens, outputTokens int64)
	RecordToolCallsPerTurn(ctx context.Context, principal, safetyChecks string, calls int)
	// part is "definitions", "guidance", "deferred", or "loader" for what loading groups adds;
	// source is an integration name or "builtin".
	RecordToolBytesOffered(ctx context.Context, principal, part, source string, bytes int)
	RecordHintFollowThrough(ctx context.Context, principal, result string)
	RecordConversationResume(ctx context.Context, principal, trigger string)
	// method is "typing" or "draft".
	RecordTurnIndicatorFailure(ctx context.Context, principal, method string)
	RecordReplyFeedback(ctx context.Context, principal, class string)
	RecordReconsider(ctx context.Context, principal, outcome string)
	// script is the reply's, ScriptLatin or ScriptCyrillic.
	RecordLanguageMismatch(ctx context.Context, principal, script string)
}

// Only labels the turn's metrics; nil or an error labels the turn "unavailable".
type SafetyChecks interface {
	JudgmentsEnabled(ctx context.Context, principalID string) (bool, error)
}

// Runs beside the turn, which neither waits for it nor learns its result.
type PhotoChecks interface {
	ScreenPhotos(ctx context.Context, principalID, requestID string, photos [][]byte)
}

// Failures are logged, never retried with the reply.
type FollowUp interface {
	AfterDelivery(ctx context.Context, principalID string, chatID int64) error
	Staged(ctx context.Context, principalID, requestID string) (bool, error)
}

// Runs apart from the lane's worker, so naming a tab does not hold back the lane's next turn.
type TabReplies interface {
	TabReplied(ctx context.Context, reply TabReply)
}

type TabReply struct {
	Lane
	ChatID    int64
	SessionID string
	Message   string
	Reply     string
}

// Lets the next turn start from the outcome instead of a guess.
type Notice interface {
	PendingNotice(principalID string) string
}

// TakeLaneNotice returns the notices kept for the lane and the principal's others, and whether the
// text may retell private content.
type LaneNotice interface {
	PrivateNotice
	TakeLaneNotice(principalID string, threadID int64) (text string, private bool)
}

// For guards that judge an action against what the user asked or agreed to in that tab.
type Exchange interface {
	RecordMessage(principalID string, threadID int64, text string)
	RecordReply(principalID string, threadID int64, text string)
	RecentExchange(principalID string, threadID int64) []turnstate.Line
}

// earlier is the conversation before message; answered reports whether a hint was asked and
// answered, whatever it named.
type ToolHinter interface {
	Hint(ctx context.Context, principalID, message string, earlier []turnstate.Line, tools []agentruntime.ToolDefinition) (name string, answered bool, err error)
}

// The turn that receives a notice retelling Notion page content or NAS file contents makes its
// conversation private.
type PrivateNotice interface {
	Notice
	TakeNotice(principalID string) (text string, private bool)
}

// These notices may carry third-party content, so the turn that receives one counts as having read
// outside content.
type OutsideNotice struct{ Notice }

type Notices []Notice

func (n Notices) PendingNotice(principalID string) string {
	text, _, _ := pendingNotice(n, Lane{PrincipalID: principalID})
	return text
}

func pendingNotice(source Notice, lane Lane) (text string, outside, private bool) {
	switch source := source.(type) {
	case Notices:
		var pending []string
		for _, notice := range source {
			if text, fromOutside, fromPrivate := pendingNotice(notice, lane); text != "" {
				pending = append(pending, text)
				outside = outside || fromOutside
				private = private || fromPrivate
			}
		}
		return strings.Join(pending, "\n\n"), outside, private
	case OutsideNotice:
		text, private := noticeFrom(source.Notice, lane)
		return text, text != "", private
	default:
		text, private := noticeFrom(source, lane)
		return text, false, private
	}
}

func noticeFrom(source Notice, lane Lane) (string, bool) {
	switch source := source.(type) {
	case LaneNotice:
		text, private := source.TakeLaneNotice(lane.PrincipalID, lane.ThreadID)
		return text, private && text != ""
	case PrivateNotice:
		text, private := source.TakeNotice(lane.PrincipalID)
		return text, private && text != ""
	}
	return source.PendingNotice(lane.PrincipalID), false
}

// A report's text may retell outside content, so a turn given any of it counts as having read it.
type Reports interface {
	// Returns reports no earlier turn was told of, the last day's when the turn opens a
	// conversation, and in full the one the message replied to. outside and private describe the
	// reports' own text.
	TurnReports(ctx context.Context, principalID string, turn ReportTurn) (text string, outside, private bool)
}

type ReportSources []Reports

func (r ReportSources) TurnReports(ctx context.Context, principalID string, turn ReportTurn) (string, bool, bool) {
	var texts []string
	outside, private := false, false
	for _, source := range r {
		text, fromOutside, fromPrivate := source.TurnReports(ctx, principalID, turn)
		if text == "" {
			continue
		}
		texts = append(texts, text)
		outside = outside || fromOutside
		private = private || fromPrivate
	}
	return strings.Join(texts, "\n\n"), outside, private
}

type ReportTurn struct {
	OpensSession     bool
	ReplyToMessageID int64
}

// nil leaves a deployment without attachment support.
type Attachments interface {
	Stage(principalID, requestID string, files []attachment.Incoming) ([]attachment.Record, error)
	// For bytes staged for a request the store did not record.
	Discard(records []attachment.Record)
	Turn(ctx context.Context, principalID, requestID string) (attachment.Turn, error)
	CloseSession(ctx context.Context, principalID, sessionID string) error
	Purge(ctx context.Context) error
}

// The runtime's own record keeps the photos a turn carried.
type Transcripts interface {
	ForgetImages(ctx context.Context, principalID, runtimeSessionID string) error
}

type Cards interface {
	Card(principalID, turn string) (outbox.Card, bool, error)
	MarkSent(principalID, turn string, captioned bool) error
	Remove(principalID, turn string)
	Discard(principalID string)
	Sweep(before time.Time) error
}

type PhotoDeliverer interface {
	SendPhoto(ctx context.Context, chatID, replyTo int64, png []byte, caption string) error
	CaptionFits(caption string) bool
}

type Memory interface {
	LearnsFromFeedback(ctx context.Context, principalID string) (bool, error)
}

type Config struct {
	Engine *turn.Engine
	// nil leaves turns and deliveries in English.
	Languages locale.Preferences
	// Overrides Languages when the request's conversation holds a language; nil leaves the
	// interface language.
	Conversations locale.Conversations
	ChatModel     agentruntime.ModelEffort
	// With ChatModel, this is what a choice may name while the catalog cannot be read.
	TaskModel agentruntime.ModelEffort
	// nil trusts every stored choice.
	Models modelcatalog.Reader
	// nil links no reply to its turn's trace.
	Traces   turn.MessageRecorder
	FollowUp FollowUp
	Notice   Notice
	// nil leaves job reports out of chat turns.
	Reports     Reports
	Recent      Exchange
	Attachments Attachments
	// Loses a conversation's photos wherever Attachments loses its files; nil leaves them in the
	// runtime's history.
	Transcripts Transcripts
	ToolHint    ToolHinter
	// nil labels every turn "unavailable".
	SafetyChecks SafetyChecks
	// nil checks no forwarded photo.
	PhotoChecks PhotoChecks
	// nil leaves replies text only.
	Cards  Cards
	Photos PhotoDeliverer
	// Decides whether a reconsider turn may propose a lesson; nil leaves that step out.
	Memory Memory
	// nil records nothing. The engine marks a turn's web searches itself.
	Exposure Exposure
	// nil means time.Now.
	Now func() time.Time
	// Zero means 4s.
	TypingInterval time.Duration
	// Zero means 8s.
	DraftDelay time.Duration
	// Zero means 20s.
	DraftInterval time.Duration
	// Retries are without bound; zero means 5s, and NewService refuses a negative one.
	DeliveryRetryDelay time.Duration
	// nil lists conversations without titles.
	History History
	// nil sends emoji-only replies as text.
	Reactions Reactions
	// nil leaves tabs with their first name.
	TabReplies TabReplies
	// nil names the project only.
	Projects ProjectLines
}

// Called under the turn's context; true means the reply may go unsent.
type Reactions interface {
	ReplyAsReaction(ctx context.Context, principalID, emoji string) (bool, error)
}

type Exposure interface {
	tools.TurnExposureRecorder
	tools.TurnPrivacyRecorder
	External(ctx context.Context, principalID string) bool
	Private(ctx context.Context, principalID, requestID string) bool
}
