// A turn is offered only what its principal is granted, the grant is rechecked before every call,
// and audits never hold content.
package tools

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"regexp"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/vladar107/home-ai-assistant/internal/integration"
	"github.com/vladar107/home-ai-assistant/internal/outbox"
	"github.com/vladar107/home-ai-assistant/internal/personal"
	"github.com/vladar107/home-ai-assistant/internal/prompt"
	agentruntime "github.com/vladar107/home-ai-assistant/internal/runtime"
	"github.com/vladar107/home-ai-assistant/internal/tagchars"
)

const (
	maximumCallsPerTurn = 20
	budgetCeilingFactor = 2
	maximumResultBytes  = 16 << 10
	resultBytesCeiling  = 64 << 10
	callDeadline        = 15 * time.Second
	maximumCallDeadline = 2 * time.Minute

	screenTimeout = 3 * time.Second

	screenClean   = "clean"
	screenFlagged = "flagged"
	screenFailed  = "failed"

	builtinSource = "builtin"

	maxGroupSummary = 200
)

type RiskClass string

const (
	RiskRead  RiskClass = "read"
	RiskWrite RiskClass = "write"
)

// The zero value lets no call carry the user's own saved details.
type PersonalDetailsUse string

const (
	// Share lets a write tool that always proposes put the details into what the user confirms on
	// its card.
	Share PersonalDetailsUse = "share"
	// Lookup lets a read tool search the user's own account, which already holds the details.
	Lookup PersonalDetailsUse = "lookup"
)

var (
	toolNamePattern    = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)
	accountPathPattern = regexp.MustCompile(`^[a-z][a-z0-9_]*(\.[a-z][a-z0-9_]*)*$`)
)

// Zero means the default for Timeout (callDeadline) and for MaxResultBytes.
type Definition struct {
	Name           string
	Description    string
	InputSchema    json.RawMessage
	Risk           RiskClass
	Timeout        time.Duration
	MaxResultBytes int
	// The result carries text written by someone outside the household; a call that returns, even
	// with an error, marks the principal exposed and its result untrusted.
	ThirdParty bool
	// Text from the household's own devices still marks the conversation exposed for memory, but
	// not externally exposed, so the actions that need confirmation after outside content stay
	// immediate.
	Household bool
	// The result may be sent, redacted, for injection screening; requires ThirdParty.
	Screen bool
	// The result carries Notion page content or NAS file contents, or can replay them; a successful
	// chat call marks the conversation private, so nothing it says later reaches TypeSafe.
	Private bool
	// Lets a turn that has spent its call budget still hand the rest of the work to the tool.
	OutsideBudget bool
	// The result holds only text the user confirmed, so it is framed as theirs rather than as
	// untrusted data; an error result keeps the usual framing. It excludes ThirdParty.
	Confirmed bool
	// One of the Activity keys or empty; it never reaches the model.
	Activity string
	// Nil records the tool's name alone.
	SourceLabel SourceLabel
	// A chat turn declares the tool only once the model loads this group; empty declares it always.
	DeferGroup string
	// Left out of every turn nobody is watching, read tools included.
	ChatOnly bool
	// Without it, a call that carries one of the user's own saved details is refused before the
	// tool runs.
	PersonalDetails PersonalDetailsUse
	// Dot-separated argument paths, such as anchor.account, that the personal details check leaves
	// out, since a Google account address is often the user's saved email. A tool with the
	// PersonalDetails flag is not checked, so it takes none.
	AccountPaths []string
}

const (
	ActivityWeb      = "web"
	ActivityWeather  = "weather"
	ActivityMail     = "mail"
	ActivityCalendar = "calendar"
	ActivityFiles    = "files"
	ActivityHome     = "home"
	ActivityTransit  = "transit"
	ActivityNotion   = "notion"
	ActivityGrafana  = "grafana"
	ActivityPlaces   = "places"
	ActivityImage    = "image"
	ActivityServices = "services"
)

// WriteGuidance is apart so a read-only turn can leave it out with the write tools. A provider that
// defers tools must move their guidance into the group itself, because the broker never does.
type Contribution struct {
	Guidance      string
	WriteGuidance string
	Notice        string
	Definitions   []Definition
	Groups        []Group
}

// Name must be unique across a turn's providers, and Summary is one line of at most maxGroupSummary
// characters. WriteGuidance is apart so a read-only turn leaves it out with the write tools.
type Group struct {
	Name          string
	Summary       string
	Guidance      string
	WriteGuidance string
}

type Call struct {
	Name      string
	Arguments json.RawMessage
}

// Text must already be free of credentials and raw provider errors. Private and External mark one
// result of a tool whose results are not always private or outside content.
type Result struct {
	Text     string
	IsError  bool
	Private  bool
	External bool
}

// A provider never receives the application, the store, or the runtime. One that also implements
// integration.Switched is used only while the principal has its integration on.
type Provider interface {
	Contribute(context.Context, string) (Contribution, error)
	Execute(context.Context, string, Call) (Result, error)
}

type ExposureRecorder interface {
	MarkExposed(principalID string)
}

type TurnExposureRecorder interface {
	MarkTurnExposed(ctx context.Context, principalID, turn string, external bool)
}

// The conversation's later actions then wait for the user's confirmation. A TurnExposureRecorder
// may also implement it.
type TurnSuspicionRecorder interface {
	MarkTurnSuspicious(ctx context.Context, principalID, turn string)
}

// What the turn's conversation says afterwards is kept from TypeSafe.
type TurnPrivacyRecorder interface {
	MarkTurnPrivate(ctx context.Context, principalID, turn string)
}

type Screener interface {
	Screen(ctx context.Context, principalID, tool, text string) (bool, error)
}

type Broker struct {
	providers []Provider
	logger    *slog.Logger
	exposure  ExposureRecorder
	turns     TurnExposureRecorder
	privacy   TurnPrivacyRecorder
	screener  Screener
	telemetry Telemetry
	outcomes  OutcomeRecorder
	switches  integration.SwitchReader
	details   personal.Reader

	guidanceOverrides map[string]string
	deferralOff       bool
}

func NewBroker(logger *slog.Logger) (*Broker, error) {
	if logger == nil {
		return nil, fmt.Errorf("tool broker logger is required")
	}
	return &Broker{logger: logger}, nil
}

// Call before turns start; a switched provider needs the switches set first.
func (b *Broker) Register(provider Provider) error {
	if provider == nil {
		return fmt.Errorf("register tool provider: provider is nil")
	}
	if switched, ok := provider.(integration.Switched); ok && b.switches == nil {
		return fmt.Errorf("register tool provider: %q is switched but the broker has no switches", switched.Switch().Integration)
	}
	b.providers = append(b.providers, provider)
	return nil
}

// Call before providers are registered.
func (b *Broker) SetSwitches(switches integration.SwitchReader) {
	b.switches = switches
}

// Call before turns start.
func (b *Broker) SetPersonalDetails(reader personal.Reader) {
	b.details = reader
}

// Call before turns start.
func (b *Broker) SetExposure(recorder ExposureRecorder) {
	b.exposure = recorder
}

// Call before turns start.
func (b *Broker) SetTurnExposure(recorder TurnExposureRecorder) {
	b.turns = recorder
}

// Call before turns start.
func (b *Broker) SetTurnPrivacy(recorder TurnPrivacyRecorder) {
	b.privacy = recorder
}

type Telemetry interface {
	StartToolCall(ctx context.Context, principal, tool string) (context.Context, func(outcome string))
	RecordToolCall(ctx context.Context, principal, tool, outcome string, duration time.Duration)
}

// Call before turns start.
func (b *Broker) SetTelemetry(telemetry Telemetry) {
	b.telemetry = telemetry
}

// It never sees a call's arguments or result.
type OutcomeRecorder interface {
	RecordToolOutcome(ctx context.Context, principal, tool, outcome string)
}

// Call before turns start.
func (b *Broker) SetOutcomes(recorder OutcomeRecorder) {
	b.outcomes = recorder
}

// Only the evaluation harness calls it, to try a guidance variant; production never does.
func (b *Broker) SetGuidanceOverrides(overrides map[string]string) {
	b.guidanceOverrides = overrides
}

// Only the evaluation harness calls it, to compare the two; production never does.
func (b *Broker) SetDeferral(enabled bool) {
	b.deferralOff = !enabled
}

// Call before turns start.
func (b *Broker) SetScreener(screener Screener) {
	b.screener = screener
}

func (b *Broker) ToolsFor(ctx context.Context, principalID string) (agentruntime.ToolSet, error) {
	return b.toolsFor(ctx, principalID, false)
}

// For a turn nobody is watching: a write tool is neither offered nor callable unless the run's
// scope names it among its writes.
func (b *Broker) ReadOnlyToolsFor(ctx context.Context, principalID string) (agentruntime.ToolSet, error) {
	return b.toolsFor(ctx, principalID, true)
}

func (b *Broker) toolsFor(ctx context.Context, principalID string, readOnly bool) (agentruntime.ToolSet, error) {
	if principalID == "" {
		return agentruntime.ToolSet{}, fmt.Errorf("tool broker requires a principal")
	}
	log := CallLogFrom(ctx)
	if log == nil {
		log = &CallLog{}
	}
	scope := scopeFrom(ctx)
	ctx = scope.bind(ctx)
	executor := &turnExecutor{broker: b, principalID: principalID, turn: TurnFrom(ctx), run: RunFrom(ctx), log: log, budget: callBudgetFrom(ctx), scope: scope, bindings: make(map[string]toolBinding)}
	var guidance []string
	var definitions []agentruntime.ToolDefinition
	var groups []agentruntime.ToolGroup
	groupNames := make(map[string]bool)
	activities := make(map[string]string)
	sizes := make(map[string]agentruntime.OfferedBytes)
	for _, provider := range b.providers {
		off, sw, err := b.switchedOff(ctx, provider, principalID)
		if err != nil {
			return agentruntime.ToolSet{}, fmt.Errorf("read integration switch: %w", err)
		}
		if off {
			continue
		}
		source := cmp.Or(sw.Integration, builtinSource)
		size := sizes[source]
		contribution, err := provider.Contribute(ctx, principalID)
		if err != nil {
			return agentruntime.ToolSet{}, fmt.Errorf("collect tool contribution: %w", err)
		}
		described, err := validateGroups(contribution.Groups, groupNames)
		if err != nil {
			return agentruntime.ToolSet{}, err
		}
		deferred := make(map[string]bool)
		offered := 0
		override, overridden := "", false
		for _, definition := range contribution.Definitions {
			if err := validateDefinition(definition); err != nil {
				return agentruntime.ToolSet{}, err
			}
			if definition.DeferGroup != "" && !described[definition.DeferGroup] {
				return agentruntime.ToolSet{}, fmt.Errorf("tool %q names a group its provider does not describe", definition.Name)
			}
			if readOnly && definition.ChatOnly {
				continue
			}
			if (readOnly && definition.Risk != RiskRead && !scope.writes(definition.Name)) || !scope.offers(definition.Name) {
				continue
			}
			offered++
			if text, ok := b.guidanceOverrides[definition.Name]; ok && !overridden {
				override, overridden = text, true
			}
			if _, exists := executor.bindings[definition.Name]; exists {
				return agentruntime.ToolSet{}, fmt.Errorf("tool %q is contributed twice", definition.Name)
			}
			executor.bindings[definition.Name] = toolBinding{provider: provider, deadline: definition.Timeout, resultBytes: definition.MaxResultBytes, thirdParty: definition.ThirdParty, household: definition.Household, screen: definition.Screen, private: definition.Private, outsideBudget: definition.OutsideBudget, confirmed: definition.Confirmed, write: definition.Risk == RiskWrite, label: definition.SourceLabel, personalDetails: definition.PersonalDetails, accountPaths: definition.AccountPaths}
			if definition.OutsideBudget && executor.handoff == "" {
				executor.handoff = definition.Name
			}
			definitions = append(definitions, agentruntime.ToolDefinition{
				Name:        definition.Name,
				Description: definition.Description,
				InputSchema: definition.InputSchema,
				Group:       definition.DeferGroup,
			})
			if definition.DeferGroup != "" {
				deferred[definition.DeferGroup] = true
				size.Deferred += definitionBytes(definition)
			} else {
				size.Definitions += definitionBytes(definition)
			}
			if definition.Activity != "" {
				activities[definition.Name] = definition.Activity
			}
		}
		for _, group := range contribution.Groups {
			if !deferred[group.Name] {
				continue
			}
			text := strings.TrimSpace(group.Guidance)
			if write := strings.TrimSpace(group.WriteGuidance); write != "" && !readOnly {
				text = strings.TrimSpace(text + "\n" + write)
			}
			if overridden {
				text = ""
			}
			groups = append(groups, agentruntime.ToolGroup{Name: group.Name, Summary: strings.TrimSpace(group.Summary), Guidance: text})
			size.Deferred += len(text)
			size.DeferredGuidance += len(text)
		}
		if overridden {
			if text := strings.TrimSpace(override); text != "" {
				guidance = append(guidance, text)
				size.Guidance += len(text)
			}
			if offered > 0 {
				sizes[source] = size
			}
			continue
		}
		if text := strings.TrimSpace(contribution.Notice); text != "" && !readOnly && scope == nil {
			guidance = append(guidance, text)
			size.Guidance += len(text)
			sizes[source] = size
		}
		if text := strings.TrimSpace(contribution.Guidance); text != "" && offered > 0 {
			guidance = append(guidance, text)
			size.Guidance += len(text)
		}
		if text := strings.TrimSpace(contribution.WriteGuidance); text != "" && offered > 0 && !readOnly {
			guidance = append(guidance, text)
			size.Guidance += len(text)
		}
		if offered > 0 {
			sizes[source] = size
		}
	}
	if len(definitions) == 0 {
		return agentruntime.ToolSet{}, nil
	}
	set := agentruntime.ToolSet{
		Definitions:  definitions,
		Guidance:     strings.Join(guidance, "\n"),
		Groups:       groups,
		Executor:     executor,
		Activities:   activities,
		OfferedBytes: sizes,
	}
	if b.deferralOff {
		return set.Flatten(), nil
	}
	return set, nil
}

func definitionBytes(definition Definition) int {
	return agentruntime.ToolDefinition{Name: definition.Name, Description: definition.Description, InputSchema: definition.InputSchema}.Declaration().Size()
}

func (b *Broker) switchedOff(ctx context.Context, provider Provider, principalID string) (bool, integration.Switch, error) {
	switched, ok := provider.(integration.Switched)
	if !ok {
		return false, integration.Switch{}, nil
	}
	sw := switched.Switch()
	enabled, err := b.switches.Enabled(ctx, principalID, sw)
	if err != nil {
		return false, sw, err
	}
	return !enabled, sw, nil
}

func validateGroups(groups []Group, taken map[string]bool) (map[string]bool, error) {
	described := make(map[string]bool, len(groups))
	for _, group := range groups {
		if !toolNamePattern.MatchString(group.Name) {
			return nil, fmt.Errorf("tool group has an invalid name")
		}
		if taken[group.Name] {
			return nil, fmt.Errorf("tool group %q is contributed twice", group.Name)
		}
		summary := strings.TrimSpace(group.Summary)
		if summary == "" {
			return nil, fmt.Errorf("tool group %q has no summary", group.Name)
		}
		// The summary is printed as one line of the system prompt.
		if strings.ContainsAny(summary, "\r\n") || utf8.RuneCountInString(summary) > maxGroupSummary {
			return nil, fmt.Errorf("tool group %q summary is not one short line", group.Name)
		}
		taken[group.Name] = true
		described[group.Name] = true
	}
	return described, nil
}

func validateDefinition(definition Definition) error {
	if !toolNamePattern.MatchString(definition.Name) {
		return fmt.Errorf("tool definition has an invalid name")
	}
	if definition.Name == agentruntime.LoadToolsName {
		return fmt.Errorf("tool %q is reserved for loading tool groups", definition.Name)
	}
	if strings.TrimSpace(definition.Description) == "" {
		return fmt.Errorf("tool %q has no description", definition.Name)
	}
	if definition.Risk != RiskRead && definition.Risk != RiskWrite {
		return fmt.Errorf("tool %q has an invalid risk class", definition.Name)
	}
	if definition.Timeout < 0 || definition.Timeout > maximumCallDeadline {
		return fmt.Errorf("tool %q has an invalid timeout", definition.Name)
	}
	if definition.MaxResultBytes < 0 || definition.MaxResultBytes > resultBytesCeiling {
		return fmt.Errorf("tool %q has an invalid result cap", definition.Name)
	}
	if definition.Screen && !definition.ThirdParty {
		return fmt.Errorf("tool %q is screened but not marked third-party", definition.Name)
	}
	if definition.Household && !definition.ThirdParty {
		return fmt.Errorf("tool %q is marked household but not third-party", definition.Name)
	}
	if definition.Confirmed && definition.ThirdParty {
		return fmt.Errorf("tool %q is marked confirmed but third-party", definition.Name)
	}
	switch definition.PersonalDetails {
	case "":
	case Share:
		if definition.Risk != RiskWrite {
			return fmt.Errorf("tool %q shares personal details but is not a write tool", definition.Name)
		}
	case Lookup:
		if definition.Risk != RiskRead {
			return fmt.Errorf("tool %q looks up personal details but is not a read tool", definition.Name)
		}
	default:
		return fmt.Errorf("tool %q has an invalid personal details use", definition.Name)
	}
	if len(definition.AccountPaths) > 0 && definition.PersonalDetails != "" {
		return fmt.Errorf("tool %q names account paths but is not checked for personal details", definition.Name)
	}
	for _, path := range definition.AccountPaths {
		if !accountPathPattern.MatchString(path) {
			return fmt.Errorf("tool %q has an invalid account path", definition.Name)
		}
	}
	var schema map[string]json.RawMessage
	if err := json.Unmarshal(definition.InputSchema, &schema); err != nil || schema == nil {
		return fmt.Errorf("tool %q input schema must be a JSON object", definition.Name)
	}
	return nil
}

type toolBinding struct {
	provider        Provider
	deadline        time.Duration
	resultBytes     int
	thirdParty      bool
	household       bool
	screen          bool
	private         bool
	outsideBudget   bool
	confirmed       bool
	write           bool
	label           SourceLabel
	personalDetails PersonalDetailsUse
	accountPaths    []string
}

// The turn key and run record are kept here rather than trusted to arrive on the contexts the
// runtime calls with.
type turnExecutor struct {
	broker      *Broker
	principalID string
	turn        string
	run         *Run
	log         *CallLog
	bindings    map[string]toolBinding
	budget      int32
	scope       *Scope
	// A tool outside the budget that the exhausted-budget result points to.
	handoff string
	// calls are charged to the budget; attempts also count failed calls, against the hard ceiling.
	calls    atomic.Int32
	attempts atomic.Int32
}

var _ agentruntime.ToolExecutor = (*turnExecutor)(nil)

func (e *turnExecutor) Execute(ctx context.Context, call agentruntime.ToolCall) (agentruntime.ToolResult, error) {
	// The runtime calls back on a context of its own, which never carries the run's.
	ctx = e.scope.bind(ctx)
	started := time.Now()
	tool := "unknown"
	if _, bound := e.bindings[call.Name]; bound {
		tool = call.Name
	}
	spanCtx := ctx
	finishSpan := func(string) {}
	if e.broker.telemetry != nil {
		spanCtx, finishSpan = e.broker.telemetry.StartToolCall(ctx, e.principalID, tool)
	}
	outcome, screened, result, label := e.execute(spanCtx, call)
	finishSpan(outcome)
	// The label stays in the call log, which only the turn's record reads: it can be private, so it
	// is kept off the span, the metrics, and the log line below.
	e.log.record(call.ID, outcome, label)
	if binding, bound := e.bindings[call.Name]; bound && binding.write && result.IsError && e.run != nil {
		e.run.MarkWriteFailed()
	}
	if e.broker.telemetry != nil {
		e.broker.telemetry.RecordToolCall(ctx, e.principalID, tool, outcome, time.Since(started))
	}
	if e.broker.outcomes != nil {
		e.broker.outcomes.RecordToolOutcome(context.WithoutCancel(ctx), e.principalID, tool, outcome)
	}
	attrs := []any{
		"principal_id", e.principalID,
		"tool", loggableToolName(call.Name),
		"outcome", outcome,
		"duration_ms", time.Since(started).Milliseconds(),
		"result_bytes", len(result.Text),
	}
	if screened != "" {
		attrs = append(attrs, "screened", screened)
	}
	e.broker.logger.InfoContext(ctx, "tools.call.completed", attrs...)
	return result, nil
}

// A call that ends in an error gives its slot back, so a mistyped place or a failing service does
// not cost the rest of the turn; the ceiling, failed calls included, still bounds a looping model.
func (e *turnExecutor) execute(ctx context.Context, call agentruntime.ToolCall) (string, string, agentruntime.ToolResult, string) {
	binding, known := e.bindings[call.Name]
	charged := !binding.outsideBudget
	if charged && (e.attempts.Add(1) > budgetCeilingFactor*e.budget || e.calls.Add(1) > e.budget) {
		e.log.refused()
		return "budget_exhausted", "", agentruntime.ToolResult{Text: prompt.ToolBudgetExhausted(e.handoff), IsError: true}, ""
	}
	outcome, screened, result, label := e.perform(ctx, call, binding, known)
	if charged && result.IsError {
		e.calls.Add(-1)
	}
	return outcome, screened, result, label
}

func (e *turnExecutor) CallLog() *CallLog {
	return e.log
}

func (e *turnExecutor) perform(ctx context.Context, call agentruntime.ToolCall, binding toolBinding, known bool) (string, string, agentruntime.ToolResult, string) {
	if !known {
		return "unknown_tool", "", agentruntime.ToolResult{Text: prompt.ToolUnavailable, IsError: true}, ""
	}
	// The switch and the grant are rechecked so an integration switched off or a connection removed
	// during the turn fails closed.
	off, sw, err := e.broker.switchedOff(ctx, binding.provider, e.principalID)
	if err != nil {
		return "grant_check_failed", "", agentruntime.ToolResult{Text: prompt.ToolUnavailableNow, IsError: true}, ""
	}
	if off {
		return "switched_off", "", agentruntime.ToolResult{Text: sw.OffText(), IsError: true}, ""
	}
	contribution, err := binding.provider.Contribute(ctx, e.principalID)
	if err != nil {
		return "grant_check_failed", "", agentruntime.ToolResult{Text: prompt.ToolUnavailableNow, IsError: true}, ""
	}
	if !granted(contribution, call.Name) {
		return "not_granted", "", agentruntime.ToolResult{Text: prompt.ToolUnavailableNow, IsError: true}, ""
	}
	saved := e.savedDetails(ctx, binding)
	if outcome, text := e.checkPersonalDetails(ctx, call, binding, saved); outcome != "" {
		return outcome, "", agentruntime.ToolResult{Text: text, IsError: true}, ""
	}
	outcome, screened, result, provided := e.call(ctx, call, binding)
	label := ""
	if binding.label != nil {
		label = withoutPersonalDetails(CleanLabel(binding.label(call.Arguments, provided)), saved)
	}
	return outcome, screened, result, label
}

type savedDetails struct {
	read    bool
	details personal.Details
	err     error
}

func (e *turnExecutor) savedDetails(ctx context.Context, binding toolBinding) savedDetails {
	if e.broker.details == nil || (binding.personalDetails != "" && binding.label == nil) {
		return savedDetails{}
	}
	details, err := e.broker.details.PersonalDetails(ctx, e.principalID)
	return savedDetails{read: true, details: details, err: err}
}

// Labels are stored in turn traces and a lookup tool may name the user's own email. A label that
// cannot be checked is dropped.
func withoutPersonalDetails(label string, saved savedDetails) string {
	if label == "" || !saved.read {
		return label
	}
	if saved.err != nil {
		return ""
	}
	matches := saved.details.Find(label)
	if len(matches) == 0 {
		return label
	}
	var out strings.Builder
	last := 0
	for _, match := range matches {
		if match.Start < last {
			last = max(last, match.End)
			continue
		}
		out.WriteString(label[last:match.Start])
		out.WriteString("⟦my-" + string(match.Kind) + "⟧")
		last = match.End
	}
	out.WriteString(label[last:])
	return out.String()
}

func (e *turnExecutor) call(ctx context.Context, call agentruntime.ToolCall, binding toolBinding) (string, string, agentruntime.ToolResult, Result) {
	deadline := binding.deadline
	if deadline <= 0 {
		deadline = callDeadline
	}
	callCtx := WithTurn(ctx, e.turn)
	if e.run != nil {
		callCtx = WithRun(callCtx, e.run)
	}
	callCtx = WithCallLog(callCtx, e.log)
	callCtx, cancel := context.WithTimeout(callCtx, deadline)
	defer cancel()
	// The run is marked before the outside call runs, so a write the model makes in parallel with
	// it is not taken as clean while the outside text is on its way.
	if binding.thirdParty && !binding.household && e.run != nil {
		e.run.MarkExternal("")
	}
	result, err := binding.provider.Execute(callCtx, e.principalID, Call{Name: call.Name, Arguments: call.Arguments})
	result.Text = tagchars.Strip(result.Text)
	switch {
	case err != nil && errors.Is(callCtx.Err(), context.DeadlineExceeded) && ctx.Err() == nil:
		return "timeout", "", agentruntime.ToolResult{Text: prompt.ToolTimedOut, IsError: true}, Result{}
	case err != nil:
		return "failed", "", agentruntime.ToolResult{Text: prompt.ToolFailed, IsError: true}, Result{}
	case len(result.Text) > resultLimit(binding):
		return "oversized", "", agentruntime.ToolResult{Text: prompt.ToolOversized, IsError: true}, result
	case result.IsError:
		// A private tool's error can still quote what it read, such as a Notion table's property
		// names and options, and a third-party tool's error can quote the outside service.
		e.markPrivate(ctx, binding, result)
		text := result.Text
		if binding.thirdParty || result.External {
			e.markExposed(ctx, binding, result)
			text = prompt.ToolResultUntrusted + text
		}
		return "tool_error", "", agentruntime.ToolResult{Text: text, IsError: true}, result
	default:
		if binding.thirdParty || result.External {
			e.markExposed(ctx, binding, result)
		}
		e.markPrivate(ctx, binding, result)
		text := prompt.ToolResultUntrusted
		if binding.confirmed {
			text = prompt.ToolResultConfirmed
		}
		screened := ""
		if binding.screen && e.broker.screener != nil {
			screened = e.screen(ctx, call.Name, result.Text)
			if screened == screenFlagged {
				text += prompt.ToolResultScreened
				e.markSuspicious(ctx)
			}
		}
		return "success", screened, agentruntime.ToolResult{Text: text + result.Text}, result
	}
}

func (e *turnExecutor) markExposed(ctx context.Context, binding toolBinding, result Result) {
	_, chat := outbox.ChatRequest(e.turn)
	if chat && e.broker.exposure != nil {
		e.broker.exposure.MarkExposed(e.principalID)
	}
	external := !binding.household || result.External
	if external && e.run != nil {
		e.run.MarkExternal(result.Text)
	}
	if e.broker.turns != nil {
		e.broker.turns.MarkTurnExposed(ctx, e.principalID, e.turn, external)
	}
}

func (e *turnExecutor) markSuspicious(ctx context.Context) {
	if e.run != nil {
		e.run.MarkSuspicious()
	}
	if recorder, ok := e.broker.turns.(TurnSuspicionRecorder); ok {
		recorder.MarkTurnSuspicious(ctx, e.principalID, e.turn)
	}
}

// The run is marked too, because its report carries what the call read into a later chat turn.
func (e *turnExecutor) markPrivate(ctx context.Context, binding toolBinding, result Result) {
	if !binding.private && !result.Private {
		return
	}
	if e.broker.privacy != nil {
		e.broker.privacy.MarkTurnPrivate(ctx, e.principalID, e.turn)
	}
	if e.run != nil {
		e.run.MarkPrivate()
	}
}

// Fails open: a screening error leaves the result as it is.
func (e *turnExecutor) screen(ctx context.Context, tool, text string) string {
	screenCtx, cancel := context.WithTimeout(ctx, screenTimeout)
	defer cancel()
	flagged, err := e.broker.screener.Screen(screenCtx, e.principalID, tool, text)
	switch {
	case err != nil:
		if ctx.Err() == nil {
			e.broker.logger.WarnContext(ctx, "tools.screen.failed", "principal_id", e.principalID, "tool", loggableToolName(tool))
		}
		return screenFailed
	case flagged:
		return screenFlagged
	default:
		return screenClean
	}
}

// Fails closed when the details cannot be read, and logs neither the arguments nor the details. The
// arguments are already resolved from placeholders, so a token for a saved value is caught as the
// value.
func (e *turnExecutor) checkPersonalDetails(ctx context.Context, call agentruntime.ToolCall, binding toolBinding, saved savedDetails) (string, string) {
	if binding.personalDetails != "" || !saved.read {
		return "", ""
	}
	if saved.err != nil {
		e.broker.logger.WarnContext(ctx, "tools.personal_details.read_failed", "principal_id", e.principalID, "tool", loggableToolName(call.Name), "error", saved.err)
		return "personal_details_unchecked", prompt.ToolPersonalDetailsUnchecked
	}
	for _, text := range argumentTexts(call.Arguments, binding.accountPaths) {
		if saved.details.Contains(text) {
			return "personal_details_refused", prompt.ToolPersonalDetailsRefused
		}
	}
	return "", ""
}

type argumentFrame struct {
	object, wantKey bool
	key             string
}

// The values are also matched joined by line breaks, so an address split over several arguments is
// caught. Arguments that do not decode are returned whole as well.
func argumentTexts(arguments json.RawMessage, accountPaths []string) []string {
	decoder := json.NewDecoder(bytes.NewReader(arguments))
	decoder.UseNumber()
	var stack []argumentFrame
	var texts, values []string
	path := func() string {
		segments := make([]string, 0, len(stack))
		for _, frame := range stack {
			if frame.object {
				segments = append(segments, frame.key)
			} else {
				segments = append(segments, "*")
			}
		}
		return strings.Join(segments, ".")
	}
	exempt := func() bool {
		current := path()
		for _, account := range accountPaths {
			if current == account || strings.HasPrefix(current, account+".") {
				return true
			}
		}
		return false
	}
	valueRead := func() {
		if last := len(stack) - 1; last >= 0 && stack[last].object {
			stack[last].wantKey = true
		}
	}
	for {
		token, err := decoder.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return append(texts, string(arguments))
		}
		if last := len(stack) - 1; last >= 0 && stack[last].wantKey {
			if key, ok := token.(string); ok {
				stack[last].key, stack[last].wantKey = key, false
				if !exempt() {
					texts = append(texts, key)
				}
				continue
			}
		}
		var text string
		switch value := token.(type) {
		case json.Delim:
			switch value {
			case '{':
				stack = append(stack, argumentFrame{object: true, wantKey: true})
			case '[':
				stack = append(stack, argumentFrame{})
			default:
				stack = stack[:len(stack)-1]
				valueRead()
			}
			continue
		case string:
			text = value
		case json.Number:
			text = value.String()
		default:
			valueRead()
			continue
		}
		if !exempt() {
			texts = append(texts, text)
			values = append(values, text)
		}
		valueRead()
	}
	if len(values) > 1 {
		texts = append(texts, strings.Join(values, "\n"))
	}
	return texts
}

func granted(contribution Contribution, name string) bool {
	for _, definition := range contribution.Definitions {
		if definition.Name == name {
			return true
		}
	}
	return false
}

// Keeps arbitrary model-chosen names out of logs.
func loggableToolName(name string) string {
	if toolNamePattern.MatchString(name) {
		return name
	}
	return "invalid"
}

func resultLimit(binding toolBinding) int {
	if binding.resultBytes > 0 {
		return binding.resultBytes
	}
	return maximumResultBytes
}
