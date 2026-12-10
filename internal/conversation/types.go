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

// ErrInvalidRequest wraps every Enqueue failure caused by the request itself, which a retry of the
// same request cannot cure.
var ErrInvalidRequest = errors.New("invalid conversation request")

// Error kinds a failed turn reports to telemetry, as the turn engine defines them.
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

// Reasons a tab's conversation closes without the user starting another one. A conversation closed
// as CloseTabGone comes back when the user writes in its tab again; one closed as CloseTabClosed
// returns only when resumed.
const (
	CloseTabGone   = "tab_gone"
	CloseTabClosed = "tab_closed"
)

// ClosedLane is a tab's lane and the conversation that was closed in it.
type ClosedLane struct {
	Lane      Lane
	SessionID string
}

// Lane is one conversation place of a principal: a Telegram tab, or the chat's main view at thread
// zero. The turn engine owns the type because it keeps the lanes' turn slots.
type Lane = turn.Lane

func (r Request) Lane() Lane {
	return Lane{PrincipalID: r.PrincipalID, ThreadID: r.ThreadID}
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
	// ThreadID is the tab the message was sent in, or zero for the main view.
	ThreadID    int64
	ChatID      int64
	Message     string
	Attachments []attachment.Incoming
	// ReplyToMessageID is the message the user replied to; a reply to an answer from a closed
	// conversation returns to that conversation. Zero when the message is not a reply.
	ReplyToMessageID int64
	// Forwarded marks a message the user forwarded, whose text, caption, or transcript is someone
	// else's rather than the user's instruction.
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
	// ResumedFrom is when the conversation this request returned to was last active; zero when the
	// request did not switch conversations.
	ResumedFrom time.Time
	// ReplyToMessageID is the message the request replied to; zero when it is not a reply.
	ReplyToMessageID int64
	// OpensSession is true for the first request of its conversation.
	OpensSession bool
	// Forwarded marks a request whose message the user forwarded from someone else.
	Forwarded bool
	// Subject is what the request's conversation is about, such as JobSubject of one job, or "".
	Subject string
	// SubjectName is the name the subject's job or watch last went by, or the trip's title, or ""
	// when none is kept.
	SubjectName string
	// SubjectLabel names the job, watch, or trip when the request moved its tab to a conversation
	// about another one than the tab held before; "" otherwise.
	SubjectLabel string
	// DeliveredChunks is how many of the reply's chunks an earlier delivery attempt already sent.
	DeliveredChunks int
}

type EnqueueResult struct {
	Request Request
	Created bool
	Busy    bool
	// SwitchedFrom is the session the request closed by returning to an earlier one, or by
	// starting a conversation about a job or watch, if any.
	SwitchedFrom string
	// Elsewhere is set when the message replied to a conversation another tab holds; nothing was
	// queued. ElsewhereThread is that tab, zero for the main view, and ElsewhereTab its name when
	// the registry knows it.
	Elsewhere       bool
	ElsewhereThread int64
	ElsewhereTab    string
}

// OpenElsewhereError refuses a reply to a conversation another tab holds; the turn does not run.
// ThreadID is that tab, zero for the main view, and TabName its name, or "" when it is not known.
type OpenElsewhereError struct {
	ThreadID int64
	TabName  string
}

func (e *OpenElsewhereError) Error() string { return "the conversation is open in another tab" }

// The kinds of subject a conversation can be about: one scheduled job, reminders included, one
// watch, or one object with a tab of its own, such as a trip or a project. A subject is its kind
// and the job's, watch's, or object's ID. An object's subject is also the destination of its
// messages and what the tab registry records its tab as serving; an agent watch is such an object,
// and a watch of another kind has the same kind of subject without a tab.
const (
	SubjectJob     = "job"
	SubjectWatch   = thread.ObjectWatch
	SubjectTrip    = thread.ObjectTrip
	SubjectProject = thread.ObjectProject
)

// ProjectLines gives the line a conversation about a project starts from, with what the project
// holds now, or "" when the project is gone.
type ProjectLines interface {
	ProjectLine(ctx context.Context, principalID, projectID string) (string, error)
}

func JobSubject(jobID string) string { return SubjectJob + ":" + jobID }

func WatchSubject(watchID string) string { return SubjectWatch + ":" + watchID }

// SplitSubject returns a subject's kind and ID.
func SplitSubject(subject string) (kind, id string) {
	kind, id, _ = strings.Cut(subject, ":")
	return kind, id
}

// SubjectLine opens the first answer in a conversation about another job, watch, or trip than the
// tab held before, together with the return to an earlier conversation when both apply.
func SubjectLine(label string, resumedFrom time.Time) string {
	if resumedFrom.IsZero() {
		return "About “" + label + "”:"
	}
	return "About “" + label + "”, back in the conversation from " + resumedFrom.Format("2 January 2006") + "."
}

// subjectContext is the line every turn of a conversation about a job, watch, trip, or project
// starts from. A project's line reads what the project holds now; one that cannot be read names it
// only.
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

// ListedSessions is how many conversations /sessions shows. More are read, because earlier
// conversations without anything the user wrote are left out.
const (
	ListedSessions    = 10
	sessionCandidates = 30
)

// SessionSummary is one conversation as the user sees it in the list; LastActive is local time.
type SessionSummary struct {
	ID         string
	Title      string
	Active     bool
	LastActive time.Time
	// Elsewhere is true for a conversation another tab holds; it cannot be resumed here.
	Elsewhere bool
	// ThreadID is the tab the conversation is active in, or was last active in.
	ThreadID int64
	// TabName is the name of that tab, or "" when it is not known.
	TabName string
}

type ResumeResult struct {
	Found bool
	Busy  bool
	// Elsewhere is true when another tab holds the chosen conversation.
	Elsewhere bool
	// Current is true when the chosen conversation already was the active one.
	Current bool
	// Session is the conversation now active, as it was last active before the switch.
	Session SessionSummary
}

// ResumedLine opens the first answer after a reply returned to an earlier conversation.
func ResumedLine(lastActive time.Time) string {
	return "Back in the conversation from " + lastActive.Format("2 January 2006") + "."
}

// SessionRecord is one of a principal's conversations as the store knows it.
type SessionRecord struct {
	ID               string
	RuntimeSessionID string
	Active           bool
	LastActive       time.Time
	// Private is true once the conversation has read Notion page content or NAS file contents.
	Private bool
	// ExposedAt and PrivateAt are when the conversation first read third-party content, which
	// household tool results count as, and Notion or NAS content; zero when it has not.
	ExposedAt time.Time
	PrivateAt time.Time
	// ThreadID is the tab the conversation was last active in.
	ThreadID int64
	// TabName is the name the tab registry knows that tab by, or "".
	TabName string
}

// ReplyOrigin is where a delivered reply came from: its session and request, when it was sent, and
// the tab it was sent to. RequestID is empty for a reply recorded before requests were.
type ReplyOrigin struct {
	SessionID string
	RequestID string
	SentAt    time.Time
	ThreadID  int64
}

type SwitchResult struct {
	Found bool
	Busy  bool
	// Elsewhere is true when the target is the active conversation of another tab.
	Elsewhere bool
	// Switched is false when the target already was the active session.
	Switched bool
	// Session is the conversation now active, with its last activity from before the switch.
	Session SessionRecord
	// Previous is the session the switch closed, or "" when none was active or the target already was.
	Previous string
}

type Repository interface {
	// EnqueueConversation records the request and its attachments in one transaction, filling in
	// each attachment's session from the session the request joined.
	EnqueueConversation(context.Context, EnqueueInput, Session, string, []attachment.Record) (EnqueueResult, error)
	RecoverConversations(context.Context) ([]Lane, error)
	NextConversationRequest(context.Context, Lane) (Request, bool, error)
	ClaimConversationRequest(context.Context, string) (bool, error)
	SaveConversationResponse(context.Context, string, string, string) (bool, error)
	ClaimConversationDelivery(context.Context, string) (bool, error)
	ReleaseConversationDelivery(context.Context, string) error
	CancelConversationDelivery(context.Context, string) error
	MarkConversationDelivered(context.Context, string) error
	// SaveConversationProgress records how many of a delivering reply's chunks are in the chat.
	SaveConversationProgress(ctx context.Context, requestID string, chunks int) error
	CancelPendingConversation(context.Context, Lane) (bool, error)
	// CancelPrincipalConversations cancels the pending turns of every lane of the principal.
	CancelPrincipalConversations(context.Context, string) (bool, error)
	// ResetConversation closes the lane's active session and returns its ID.
	// It also clears the lane's model choice, in the same transaction.
	ResetConversation(context.Context, Lane) (string, bool, error)
	// LaneModel returns the lane's own model choice, and false when it has none.
	LaneModel(context.Context, Lane) (agentruntime.ModelEffort, bool, error)
	// SaveLaneModel replaces the lane's model choice.
	SaveLaneModel(context.Context, Lane, agentruntime.ModelEffort) error
	// ClearLaneModel removes the lane's model choice, so it runs on the chat default.
	ClearLaneModel(context.Context, Lane) error
	// CloseLane closes the lane's active session with CloseTabGone or CloseTabClosed and returns
	// its ID. It leaves the lane's requests as they are.
	CloseLane(ctx context.Context, lane Lane, reason string) (string, bool, error)
	// CloseTabLanes closes the active session of every principal's tab with CloseTabGone and returns
	// the lanes and sessions it closed. It leaves the lanes' requests and model choices as they are.
	CloseTabLanes(ctx context.Context) ([]ClosedLane, error)
	// ConversationSessions lists the principal's conversations, most recently active first.
	ConversationSessions(ctx context.Context, principalID string, limit int) ([]SessionRecord, error)
	// SwitchConversation makes the principal's own session the lane's active one unless the lane has
	// a turn pending or another tab holds it, closing the lane's previously active session as switched.
	SwitchConversation(ctx context.Context, lane Lane, sessionID string) (SwitchResult, error)
	// ConversationRuntimeSession returns the runtime session of one of the principal's
	// conversations.
	ConversationRuntimeSession(ctx context.Context, principalID, sessionID string) (string, bool, error)
	// SessionMessageIDs returns the Telegram message IDs of the session's requests and recorded
	// replies, ascending and without repeats.
	SessionMessageIDs(ctx context.Context, principalID, sessionID string) ([]int64, error)
	// RecordConversationReply remembers which session and request a delivered Telegram message belongs to.
	RecordConversationReply(ctx context.Context, principalID, sessionID, requestID string, messageID int64) error
	// ReplyOrigin returns where a recorded reply came from.
	ReplyOrigin(ctx context.Context, principalID string, messageID int64) (ReplyOrigin, bool, error)
	SetReplyFeedback(ctx context.Context, principalID string, messageID int64, class, emoji string) error
	DeleteReplyFeedback(ctx context.Context, principalID string, messageID int64) error
	// ReplyReconsidered reports whether a reconsider turn was already started for the key.
	ReplyReconsidered(ctx context.Context, principalID, key string) (bool, error)
	// ClaimReplyReconsider records that a reconsider turn was started for the key and reports
	// whether this call was the first.
	ClaimReplyReconsider(ctx context.Context, principalID, key string) (bool, error)
}

type Deliverer interface {
	// SendReply quotes the request message with the given ID; a zero ID sends without a quote.
	SendReply(context.Context, int64, int64, string) error
	// SendTrackedReply is SendReply returning the sent message's ID and the tab it landed in.
	SendTrackedReply(context.Context, int64, int64, string) (int64, int64, error)
	SendTyping(context.Context, int64) error
	// SendMessageDraft shows an ephemeral draft; an empty text shows Telegram's thinking placeholder.
	SendMessageDraft(ctx context.Context, chatID, draftID int64, text string, canStop bool) error
}

// History reads what Pi recorded of a principal's conversations.
type History interface {
	// Title is the first thing the user wrote in the session, shortened, or "" when there is none.
	Title(ctx context.Context, principalID, runtimeSessionID string) (string, error)
}

type Telemetry interface {
	ContextLogger(context.Context, *slog.Logger) *slog.Logger
	StartConversationTurn(ctx context.Context, principal, safetyChecks string) (context.Context, func(string, string))
	RecordReply(ctx context.Context, principal, kind, outcome, safetyChecks string, duration time.Duration)
	RecordReplyStage(ctx context.Context, principal, stage string, duration time.Duration)
	RecordModelTurn(ctx context.Context, principal, safetyChecks string, calls int, promptTokens, outputTokens int64)
	RecordToolCallsPerTurn(ctx context.Context, principal, safetyChecks string, calls int)
	// RecordToolBytesOffered records the bytes of one part of a chat turn's offered tools, "definitions",
	// "guidance", "deferred", or "loader" for what loading groups adds, for one source, an
	// integration name or "builtin".
	RecordToolBytesOffered(ctx context.Context, principal, part, source string, bytes int)
	RecordHintFollowThrough(ctx context.Context, principal, result string)
	// RecordConversationResume counts a return to an earlier conversation by what triggered it.
	RecordConversationResume(ctx context.Context, principal, trigger string)
	// RecordTurnIndicatorFailure counts a failed Telegram typing or draft call; method is "typing" or "draft".
	RecordTurnIndicatorFailure(ctx context.Context, principal, method string)
	// RecordReplyFeedback counts a user's reaction to a reply by class.
	RecordReplyFeedback(ctx context.Context, principal, class string)
	// RecordReconsider counts a negative reaction's reconsider turn: "started" or "busy".
	RecordReconsider(ctx context.Context, principal, outcome string)
	// RecordLanguageMismatch counts a chat reply written plainly in another script than its
	// conversation's language; script is ScriptLatin or ScriptCyrillic, the reply's.
	RecordLanguageMismatch(ctx context.Context, principal, script string)
}

// SafetyChecks reports whether a principal has opted in to the safety checks, for labelling the
// turn's metrics; nil or an error labels the turn "unavailable".
type SafetyChecks interface {
	JudgmentsEnabled(ctx context.Context, principalID string) (bool, error)
}

// FollowUp runs after a turn's reply has been delivered, for work that must follow the reply
// such as a pending confirmation request; failures are logged, never retried with the reply.
type FollowUp interface {
	AfterDelivery(ctx context.Context, principalID string, chatID int64) error
	// Staged reports whether the chat request left a card that follows its reply.
	Staged(ctx context.Context, principalID, requestID string) (bool, error)
}

// TabReplies hears of each plain reply delivered in a tab, apart from the lane's worker, so a tab
// can be named after its conversation without holding back the lane's next turn.
type TabReplies interface {
	TabReplied(ctx context.Context, reply TabReply)
}

// TabReply is one exchange of a conversation in a tab: the user's message and the reply to it.
type TabReply struct {
	Lane
	ChatID    int64
	SessionID string
	Message   string
	Reply     string
}

// Notice reports what happened to the principal outside a turn, such as the resolution of a
// confirmation the model asked for, so the next turn starts from the outcome instead of a guess.
type Notice interface {
	PendingNotice(principalID string) string
}

// LaneNotice is a notice source that keeps some notices for the tab they concern, such as the
// outcome of a proposal pressed there; TakeLaneNotice returns those of the lane and the
// principal's others, and whether the text may retell private content.
type LaneNotice interface {
	PrivateNotice
	TakeLaneNotice(principalID string, threadID int64) (text string, private bool)
}

// Exchange remembers the raw text of each user message a chat turn runs and of the plain replies
// delivered to them in each tab, for guards that judge an action against what the user asked or
// agreed to there.
type Exchange interface {
	RecordMessage(principalID string, threadID int64, text string)
	RecordReply(principalID string, threadID int64, text string)
	RecentExchange(principalID string, threadID int64) []turnstate.Line
}

// ToolHinter names the offered tool a message most likely needs, or "" when none clearly fits.
// earlier is the conversation before message; answered reports whether a hint was asked and
// answered, whatever it named.
type ToolHinter interface {
	Hint(ctx context.Context, principalID, message string, earlier []turnstate.Line, tools []agentruntime.ToolDefinition) (name string, answered bool, err error)
}

// PrivateNotice is a notice source that knows whether what it returns may retell Notion page
// content or NAS file contents; the turn that receives such a notice makes its conversation
// private.
type PrivateNotice interface {
	Notice
	// TakeNotice is PendingNotice that also reports whether the text may retell private content.
	TakeNotice(principalID string) (text string, private bool)
}

// OutsideNotice is a source whose notices retell reports that may carry third-party content, such
// as a scheduled run's or a background task's; the turn that receives one counts as having read
// outside content.
type OutsideNotice struct{ Notice }

// Notices joins several sources of notices into one, in order.
type Notices []Notice

func (n Notices) PendingNotice(principalID string) string {
	text, _, _ := pendingNotice(n, Lane{PrincipalID: principalID})
	return text
}

// pendingNotice returns the lane's notice text, whether any part of it came from an OutsideNotice,
// and whether any part of it may retell private content.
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

// Reports tells a chat turn about the reports the principal's scheduled jobs sent. A report's text
// may retell outside content, so a turn given any of it counts as having read it.
type Reports interface {
	// TurnReports returns the reports the turn should know of: those no earlier turn was told of,
	// the last day's when the turn opens a conversation, and in full the one the turn's message
	// replied to. outside reports whether the text carries any report's own text, and private
	// whether any of that may retell private content.
	TurnReports(ctx context.Context, principalID string, turn ReportTurn) (text string, outside, private bool)
}

// ReportSources joins several sources of reports into one, in order.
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

// ReportTurn is what Reports needs to know of the turn it informs.
type ReportTurn struct {
	OpensSession     bool
	ReplyToMessageID int64
}

// Attachments keeps the photos and files a principal sent, for as long as the session lives; nil
// leaves a deployment without attachment support.
type Attachments interface {
	// Stage writes the bytes of one request's files and returns the rows describing them.
	Stage(principalID, requestID string, files []attachment.Incoming) ([]attachment.Record, error)
	// Discard removes bytes that were staged for a request the store did not record.
	Discard(records []attachment.Record)
	// Turn returns the images one request carried and the text describing all of its files.
	Turn(ctx context.Context, principalID, requestID string) (attachment.Turn, error)
	CloseSession(ctx context.Context, principalID, sessionID string) error
	Purge(ctx context.Context) error
}

// Transcripts is the runtime's own record of a conversation, which keeps the photos a turn carried.
type Transcripts interface {
	// ForgetImages removes the photos from a runtime session's history and keeps its text.
	ForgetImages(ctx context.Context, principalID, runtimeSessionID string) error
}

// Cards holds the image a turn's tool staged to go out with its reply, keyed by the turn.
type Cards interface {
	Card(principalID, turn string) (outbox.Card, bool, error)
	MarkSent(principalID, turn string, captioned bool) error
	Remove(principalID, turn string)
	// Discard removes everything the principal has staged.
	Discard(principalID string)
	// Sweep removes whatever was staged before the given time.
	Sweep(before time.Time) error
}

// PhotoDeliverer sends a card as a photo, quoting like Deliverer.SendReply, with an optional
// caption; CaptionFits reports whether a reply chunk can be that caption.
type PhotoDeliverer interface {
	SendPhoto(ctx context.Context, chatID, replyTo int64, png []byte, caption string) error
	CaptionFits(caption string) bool
}

// Memory is what the coordinator asks of the principal's memory; the engine reads the rest.
type Memory interface {
	// LearnsFromFeedback reports whether the turn a 👎 starts may propose an instruction.
	LearnsFromFeedback(ctx context.Context, principalID string) (bool, error)
}

type Config struct {
	// Engine runs the model turns; the coordinator owns the lanes around them.
	Engine *turn.Engine
	// Languages gives each request's turn and delivery the principal's interface language; nil
	// leaves them in English.
	Languages locale.Preferences
	// Conversations gives them the language of the request's conversation instead, when it holds
	// one; nil leaves the interface language.
	Conversations locale.Conversations
	// ChatModel is the model and effort a chat turn runs on when its lane has no choice of its own.
	ChatModel agentruntime.ModelEffort
	// TaskModel is the task default; with ChatModel it is what a choice may name while the
	// catalog cannot be read.
	TaskModel agentruntime.ModelEffort
	// Models is the catalog a lane's choice is checked against; nil trusts every stored choice.
	Models modelcatalog.Reader
	// Traces links each delivered reply to its turn's trace; nil links nothing.
	Traces   turn.MessageRecorder
	FollowUp FollowUp
	Notice   Notice
	// Reports tells each chat turn about the scheduled job reports it should know of; nil leaves
	// them out.
	Reports     Reports
	Recent      Exchange
	Attachments Attachments
	// Transcripts loses a conversation's photos wherever Attachments loses its files; nil leaves
	// them in the runtime's history.
	Transcripts Transcripts
	ToolHint    ToolHinter
	// SafetyChecks labels the turn's metrics; nil labels every turn "unavailable".
	SafetyChecks SafetyChecks
	// Cards and Photos attach a staged card to a successful reply; nil leaves replies text only.
	Cards  Cards
	Photos PhotoDeliverer
	// Memory decides whether a reconsider turn may propose a lesson; nil leaves that step out.
	Memory Memory
	// Exposure records a turn that carried an outside notice, a forwarded message, or a file as
	// having read text from outside the household, and answers what a conversation has read; nil
	// records nothing. The engine marks a turn's web searches itself.
	Exposure Exposure
	// Now is the clock a turn's elapsed time on its draft is read from; nil means time.Now.
	Now func() time.Time
	// TypingInterval is how often typing is resent while a chat turn waits or runs; zero means 4s.
	TypingInterval time.Duration
	// DraftDelay is how long a chat turn runs before it shows a draft; zero means 8s.
	DraftDelay time.Duration
	// DraftInterval is how often a shown draft is refreshed; zero means 20s.
	DraftInterval time.Duration
	// DeliveryRetryDelay is how long a lane waits before it retries a failed load, delivery, or
	// stored response, each without bound; zero means 5s, and NewService refuses a negative one.
	DeliveryRetryDelay time.Duration
	// History titles the conversations /sessions lists; nil lists them without titles.
	History History
	// Reactions turns a chat turn's emoji-only reply into a reaction on the user's message; nil
	// sends such replies as text.
	Reactions Reactions
	// TabReplies hears of each plain reply delivered in a tab, so the tab can be named after its
	// conversation; nil leaves tabs with their first name.
	TabReplies TabReplies
	// Projects gives the line a turn about a project starts from; nil names the project only.
	Projects ProjectLines
}

// Reactions answers a chat turn with a reaction instead of its emoji-only reply. ReplyAsReaction
// is called under the turn's context with the reply's first emoji, and reports whether the reply
// may go unsent.
type Reactions interface {
	ReplyAsReaction(ctx context.Context, principalID, emoji string) (bool, error)
}

// Exposure records which turns read third-party content or private content and answers whether a
// call's conversation or run has read text from outside the household, and whether a chat
// request's conversation has read private content.
type Exposure interface {
	tools.TurnExposureRecorder
	tools.TurnPrivacyRecorder
	External(ctx context.Context, principalID string) bool
	Private(ctx context.Context, principalID, requestID string) bool
}
