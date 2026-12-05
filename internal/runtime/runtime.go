package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/vladar107/home-ai-assistant/internal/prompt"
)

type RunRequest struct {
	PrincipalID string
	SessionID   string
	Message     string
	Images      []Image
	Tools       ToolSet
	// Memory is the principal's rendered memory, which the runtime adds to the system prompt; empty
	// leaves the prompt without it.
	Memory string
	// Jobs holds the principal's prompt sections, such as their scheduled jobs, saved routes, and
	// watches, which the runtime adds to the system prompt after memory; empty leaves it out.
	Jobs string
	// WebSearch means the principal has web access turned on, so the runtime offers its own web
	// search alongside the broker's tools.
	WebSearch bool
	// SearchCheck decides each web search of the turn before the runtime runs it; a nil check
	// refuses every search.
	SearchCheck SearchCheck
	// Kind says who is waiting on the request, which decides how it shares the runtime's capacity.
	Kind RunKind
	// Model and Effort say which model answers and how hard it reasons. Callers pass both; a
	// request with no Model runs on the runtime's default pair.
	Model  string
	Effort string
	// PromptSections replaces the fixed text of the system prompt. Only the evaluation harness sets
	// it, to try a prompt variant or judge a reply; nil means the runtime's own sections, which every
	// production request uses.
	PromptSections *prompt.Sections
	Metadata       map[string]string
}

// SystemPrompt renders the request's system prompt without memory and jobs, for the tools RunTools
// offers, from the unnamed prompt.Default when the request carries no sections; a runtime with an
// identity renders such a request named instead.
func (r RunRequest) SystemPrompt() string {
	return r.SystemPromptFrom(prompt.Default)
}

// SystemPromptFrom renders it from base when the request carries no sections of its own.
func (r RunRequest) SystemPromptFrom(base prompt.Sections) string {
	sections := base
	if r.PromptSections != nil {
		sections = *r.PromptSections
	}
	tools := r.RunTools()
	return sections.System(!tools.Empty(), tools.Guidance, r.WebSearch, tools.promptGroups()...)
}

// RunTools is the set the run offers. Only a chat turn defers tool groups: it alone resumes a chat
// session, so a session never alternates between a deferred and a flattened set. Every other kind
// runs on the flattened set.
func (r RunRequest) RunTools() ToolSet {
	if r.Kind == RunChat {
		return r.Tools
	}
	return r.Tools.Flatten()
}

// RunKind is what a request is for. A chat turn is never held up by more than the others' fair
// share; every other kind waits behind chat turns when capacity runs out.
type RunKind string

const (
	// RunBackground is work nobody watches as it runs, such as scheduled runs, checks, tab names,
	// and rewrites. It is the zero value, so a new caller never takes a chat turn's place.
	RunBackground RunKind = ""
	// RunChat is a chat turn a user is waiting on.
	RunChat RunKind = "chat"
	// RunTask is a background task a user asked for, which can run for an hour.
	RunTask RunKind = "task"
)

// SearchVerdict is what a search check decided about one query.
type SearchVerdict string

const (
	SearchAllow   SearchVerdict = "allow"
	SearchConfirm SearchVerdict = "confirm"
	SearchDeny    SearchVerdict = "deny"
)

// SearchDecision is the answer to one query. Text is what the model reads in place of results when
// the search does not run; Reason is a short word for metrics.
type SearchDecision struct {
	Verdict SearchVerdict `json:"verdict"`
	Reason  string        `json:"reason"`
	Text    string        `json:"text"`
}

// SearchCheck is called under the turn's context for each query the runtime's web search is about
// to send out.
type SearchCheck func(ctx context.Context, query string) SearchDecision

// Image is a picture the turn's message carried. It is the only non-text input a runtime accepts.
type Image struct {
	Name     string
	MimeType string
	Data     []byte
}

// ToolSet is what one turn may call: the definitions offered to the model, prompt guidance for
// them, and the executor that runs every call under the turn's principal. An empty set runs the
// turn without tools.
//
// A definition with a Group is deferred: the model is told of the group and loads it before the
// group's tools are declared, and the group's guidance arrives with the load rather than in
// Guidance. A runtime that does not support deferral, or a run kind that must not defer, runs on
// Flatten instead.
type ToolSet struct {
	Definitions []ToolDefinition
	Guidance    string
	// Groups are the groups the deferred definitions name, in provider order; each has at least one
	// offered tool.
	Groups   []ToolGroup
	Executor ToolExecutor
	// Activities maps an offered tool's name to its activity key, for showing the user what the
	// turn is doing. A runtime never sends it to the model.
	Activities map[string]string
	// OfferedBytes sizes what the set offers, by the integration it comes from or "builtin", for
	// measuring the turn's prompt weight. A runtime never sends it to the model.
	OfferedBytes map[string]OfferedBytes
}

// OfferedBytes is the size of the tool definitions and guidance one source puts into a turn.
// Deferred is the size of its deferred definitions and their groups' guidance, which Definitions and
// Guidance leave out; DeferredGuidance is the guidance share of Deferred.
type OfferedBytes struct {
	Definitions      int
	Guidance         int
	Deferred         int
	DeferredGuidance int
}

// ToolGroup is a group of deferred tools. Summary is one line naming what the user would ask for;
// Guidance is what the model reads when it loads the group.
type ToolGroup struct {
	Name     string
	Summary  string
	Guidance string
}

func (t ToolSet) Empty() bool {
	return len(t.Definitions) == 0
}

// Flatten returns the set with nothing deferred: every definition declared directly, each group's
// guidance joined into Guidance as the broker joins guidance, and the deferred bytes counted back
// into definitions and guidance.
func (t ToolSet) Flatten() ToolSet {
	flat := t
	flat.Groups = nil
	flat.Definitions = slices.Clone(t.Definitions)
	for i := range flat.Definitions {
		flat.Definitions[i].Group = ""
	}
	guidance := make([]string, 0, 1+len(t.Groups))
	if t.Guidance != "" {
		guidance = append(guidance, t.Guidance)
	}
	for _, group := range t.Groups {
		if group.Guidance != "" {
			guidance = append(guidance, group.Guidance)
		}
	}
	flat.Guidance = strings.Join(guidance, "\n")
	if t.OfferedBytes != nil {
		flat.OfferedBytes = make(map[string]OfferedBytes, len(t.OfferedBytes))
		for source, size := range t.OfferedBytes {
			size.Definitions += size.Deferred - size.DeferredGuidance
			size.Guidance += size.DeferredGuidance
			size.Deferred, size.DeferredGuidance = 0, 0
			flat.OfferedBytes[source] = size
		}
	}
	return flat
}

type ToolDefinition struct {
	Name        string
	Description string
	InputSchema json.RawMessage
	// Group names the ToolGroup a deferred definition belongs to; empty declares it directly.
	Group string
}

// ToolDeclaration is a tool as a runtime declares it to the model, which is also how the offered
// size counts it.
type ToolDeclaration struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Parameters  json.RawMessage `json:"parameters"`
}

func (d ToolDefinition) Declaration() ToolDeclaration {
	return ToolDeclaration{Name: d.Name, Description: d.Description, Parameters: d.InputSchema}
}

// Size is the length of the encoded declaration, or zero when its schema is not valid JSON.
func (d ToolDeclaration) Size() int {
	encoded, err := json.Marshal(d)
	if err != nil {
		return 0
	}
	return len(encoded)
}

// LoadToolsName is the tool a chat turn with groups offers for loading them. It runs inside the
// runtime and never reaches the executor, so no provider may contribute a tool of that name.
const LoadToolsName = "load_tools"

// GroupLoader is the load_tools definition for the set's groups; ok is false for a set without
// any.
func (t ToolSet) GroupLoader() (definition ToolDefinition, ok bool) {
	if len(t.Groups) == 0 {
		return ToolDefinition{}, false
	}
	names := make([]string, 0, len(t.Groups))
	for _, group := range t.Groups {
		names = append(names, group.Name)
	}
	// Maps of strings always encode; their keys come out sorted, so the schema is stable.
	schema, _ := json.Marshal(map[string]any{
		"type": "object",
		"properties": map[string]any{
			"group": map[string]any{"type": "string", "enum": names, "description": prompt.LoadToolsGroupDescription},
		},
		"required":             []string{"group"},
		"additionalProperties": false,
	})
	return ToolDefinition{Name: LoadToolsName, Description: prompt.LoadToolsDescription, InputSchema: schema}, true
}

// LoaderBytes is what deferral adds to a turn in the production wording: the group list in the
// system prompt and the load_tools definition. A set without groups adds nothing.
func (t ToolSet) LoaderBytes() int {
	loader, ok := t.GroupLoader()
	if !ok {
		return 0
	}
	return len(prompt.Default.GroupBlock(t.promptGroups())) + loader.Declaration().Size()
}

func (t ToolSet) promptGroups() []prompt.ToolGroup {
	if len(t.Groups) == 0 {
		return nil
	}
	groups := make([]prompt.ToolGroup, 0, len(t.Groups))
	for _, group := range t.Groups {
		groups = append(groups, prompt.ToolGroup{Name: group.Name, Summary: group.Summary})
	}
	return groups
}

// ToolExecutor runs the calls a model makes during one turn. The result is what the model may
// read; an error means the call could not be attempted at all.
type ToolExecutor interface {
	Execute(context.Context, ToolCall) (ToolResult, error)
}

type ToolCall struct {
	// ID is the runtime's own name for the call, which its events carry too, so what the executor
	// learns of a call is matched to it even among parallel calls; empty when the runtime has none.
	ID        string
	Name      string
	Arguments json.RawMessage
}

type ToolResult struct {
	Text    string
	IsError bool
}

type Event struct {
	Type string
	Text string
	// Tool names the tool of a "tool_call" event, whose Text names it too, and of a "tool_result"
	// event, whose Text is the result the model read.
	Tool string
	// CallID matches a "tool_result" event to its "tool_call" event, and both to the executor's
	// call; empty when the runtime has none.
	CallID string
	// Arguments are a "tool_call" event's arguments as the model wrote them. They are only read in
	// memory, such as to name what a call looked at, and never stored, logged, or exported.
	Arguments json.RawMessage
	// IsError marks the "tool_result" event of a call that failed.
	IsError bool
	// Usage is set on a "model_call" event, sent once per finished assistant message, so a long
	// run can be measured and bounded while it is still going.
	Usage Usage
}

// LoadsTools reports a "tool_call" or "tool_result" event of load_tools. Such a call runs inside
// the runtime and only declares tools, so it is no lookup: it stays out of call counts, hint
// follow-through, activity labels and traces.
func (e Event) LoadsTools() bool {
	switch e.Type {
	case "tool_call":
		return e.Text == LoadToolsName || e.Tool == LoadToolsName
	case "tool_result":
		return e.Tool == LoadToolsName
	}
	return false
}

type EventSink interface {
	Emit(context.Context, Event) error
}

type RunResult struct {
	// Response joins the text of every assistant message in the turn.
	Response string
	// Final is the text of the last assistant message alone, empty when that message had none.
	Final string
	Usage Usage
	// Model is the id of the model that wrote the turn's last assistant message, empty when the
	// runtime did not report one.
	Model string
	// Tokens adds up what every assistant message of the turn reported.
	Tokens TokenCounts
}

// TokenCounts splits a turn's tokens the way the provider bills them.
type TokenCounts struct {
	Input      int64
	Output     int64
	CacheRead  int64
	CacheWrite int64
}

// Usage is what the model reported for one turn; zero values mean the runtime did not report it.
type Usage struct {
	ModelCalls   int
	PromptTokens int64
	OutputTokens int64
}

type AgentRuntime interface {
	Run(context.Context, RunRequest, EventSink) (RunResult, error)
}

// ProfileDirectoryName returns the per-principal directory name for runtime profiles.
// Principal IDs are free-form configuration, so only a conservative subset may name a directory.
func ProfileDirectoryName(principalID string) (string, error) {
	if !profileDirectoryPattern.MatchString(principalID) {
		return "", fmt.Errorf("principal ID cannot name a runtime profile directory")
	}
	return principalID, nil
}

var profileDirectoryPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

type FailureCategory string

const (
	FailureQuota FailureCategory = "provider_quota"
	FailureAuth  FailureCategory = "provider_auth"
)

// ErrStalled means the runtime heard nothing from the model for too long and gave up on the turn.
var ErrStalled = errors.New("model produced no output")

// ProviderError carries only the category so provider text never reaches an error, a log, or a reply.
type ProviderError struct {
	Category FailureCategory
}

func (e *ProviderError) Error() string {
	switch e.Category {
	case FailureQuota:
		return "model provider reported that the subscription usage limit was reached"
	case FailureAuth:
		return "model provider rejected the subscription credentials"
	default:
		return "model provider reported a failure"
	}
}
