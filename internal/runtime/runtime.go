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
	Memory      string
	// Holds all of the principal's prompt sections, such as saved routes and watches, not only
	// jobs.
	Jobs      string
	WebSearch bool
	// A nil check refuses every search.
	SearchCheck SearchCheck
	Kind        RunKind
	// A request with no Model runs on the runtime's default pair.
	Model  string
	Effort string
	// Only the evaluation harness sets this, to try a prompt variant; nil means prompt.Default.
	PromptSections *prompt.Sections
	Metadata       map[string]string
}

func (r RunRequest) SystemPrompt() string {
	sections := prompt.Default
	if r.PromptSections != nil {
		sections = *r.PromptSections
	}
	tools := r.RunTools()
	return sections.System(!tools.Empty(), tools.Guidance, r.WebSearch, tools.promptGroups()...)
}

// Only a chat turn defers tool groups: it alone resumes a chat session, so a session never
// alternates between a deferred and a flattened set.
func (r RunRequest) RunTools() ToolSet {
	if r.Kind == RunChat {
		return r.Tools
	}
	return r.Tools.Flatten()
}

type RunKind string

const (
	// The zero value, so a new caller never takes a chat turn's place.
	RunBackground RunKind = ""
	RunChat       RunKind = "chat"
	RunTask       RunKind = "task"
)

type SearchVerdict string

const (
	SearchAllow   SearchVerdict = "allow"
	SearchConfirm SearchVerdict = "confirm"
	SearchDeny    SearchVerdict = "deny"
)

// Text is what the model reads in place of results when the search does not run; Reason is a short
// word for metrics.
type SearchDecision struct {
	Verdict SearchVerdict `json:"verdict"`
	Reason  string        `json:"reason"`
	Text    string        `json:"text"`
}

type SearchCheck func(ctx context.Context, query string) SearchDecision

type Image struct {
	Name     string
	MimeType string
	Data     []byte
}

// A definition with a Group is deferred: the model loads the group before its tools are declared,
// and the group's guidance arrives with the load rather than in Guidance.
type ToolSet struct {
	Definitions []ToolDefinition
	Guidance    string
	Groups      []ToolGroup
	Executor    ToolExecutor
	// Shown to the user only; a runtime never sends it to the model.
	Activities map[string]string
	// Measures the turn's prompt weight; a runtime never sends it to the model.
	OfferedBytes map[string]OfferedBytes
}

// Definitions and Guidance leave out the deferred sizes; DeferredGuidance is the guidance share of
// Deferred.
type OfferedBytes struct {
	Definitions      int
	Guidance         int
	Deferred         int
	DeferredGuidance int
}

type ToolGroup struct {
	Name     string
	Summary  string
	Guidance string
}

func (t ToolSet) Empty() bool {
	return len(t.Definitions) == 0
}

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
	// Empty declares the tool directly.
	Group string
}

type ToolDeclaration struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Parameters  json.RawMessage `json:"parameters"`
}

func (d ToolDefinition) Declaration() ToolDeclaration {
	return ToolDeclaration{Name: d.Name, Description: d.Description, Parameters: d.InputSchema}
}

// Zero when the schema is not valid JSON.
func (d ToolDeclaration) Size() int {
	encoded, err := json.Marshal(d)
	if err != nil {
		return 0
	}
	return len(encoded)
}

// Runs inside the runtime and never reaches the executor, so no provider may contribute a tool of
// that name.
const LoadToolsName = "load_tools"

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

// An error means the call could not be attempted at all.
type ToolExecutor interface {
	Execute(context.Context, ToolCall) (ToolResult, error)
}

type ToolCall struct {
	// The runtime's own name for the call, which its events carry too, so even parallel calls can
	// be matched; empty when the runtime has none.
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
	Tool string
	// Empty when the runtime has none.
	CallID string
	// Only read in memory, and never stored, logged, or exported.
	Arguments json.RawMessage
	IsError   bool
	// Sent once per finished assistant message, so a long run can be measured and bounded while it
	// is still going.
	Usage Usage
}

// load_tools runs inside the runtime and only declares tools, so it stays out of call counts, hint
// follow-through, activity labels, and traces.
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
	Response string
	// Empty when the last assistant message had no text.
	Final string
	Usage Usage
	// Empty when the runtime did not report one.
	Model  string
	Tokens TokenCounts
}

type TokenCounts struct {
	Input      int64
	Output     int64
	CacheRead  int64
	CacheWrite int64
}

// Zero values mean the runtime did not report it.
type Usage struct {
	ModelCalls   int
	PromptTokens int64
	OutputTokens int64
}

type AgentRuntime interface {
	Run(context.Context, RunRequest, EventSink) (RunResult, error)
}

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

var ErrStalled = errors.New("model produced no output")

// Carries only the category, so provider text never reaches an error, a log, or a reply.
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
