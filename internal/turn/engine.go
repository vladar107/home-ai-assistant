package turn

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/vladar107/home-ai-assistant/internal/prompt"
	agentruntime "github.com/vladar107/home-ai-assistant/internal/runtime"
	"github.com/vladar107/home-ai-assistant/internal/tools"
)

type Engine struct {
	runtime   agentruntime.AgentRuntime
	gate      ConnectionGate
	tools     ToolProvider
	config    Config
	logger    *slog.Logger
	telemetry Telemetry

	mu sync.Mutex
	// Pi locks auth.json from 1.0.0 on, so only a lane's own turns need to take turns; other lanes
	// run beside each other.
	slots map[Lane]chan struct{}

	pendingMu     sync.Mutex
	pending       map[string]chan struct{}
	pendingClosed bool
	pendingWG     sync.WaitGroup
}

func (e *Engine) TurnTimeout() time.Duration { return e.config.TurnTimeout }

// Nil when turns carry no time line.
func (e *Engine) Location() *time.Location { return e.config.Location }

func New(config Config, runtime agentruntime.AgentRuntime, gate ConnectionGate, toolProvider ToolProvider, logger *slog.Logger, telemetry Telemetry) (*Engine, error) {
	if config.TurnTimeout <= 0 {
		return nil, fmt.Errorf("turn timeout must be positive")
	}
	if runtime == nil {
		return nil, fmt.Errorf("turn runtime is required")
	}
	if gate == nil {
		return nil, fmt.Errorf("turn connection gate is required")
	}
	if toolProvider == nil {
		return nil, fmt.Errorf("turn tool provider is required")
	}
	if logger == nil {
		return nil, fmt.Errorf("turn logger is required")
	}
	if telemetry == nil {
		return nil, fmt.Errorf("turn telemetry is required")
	}
	if config.Now == nil {
		config.Now = time.Now
	}
	if config.ScheduledTurnTimeout <= 0 {
		config.ScheduledTurnTimeout = config.TurnTimeout
	}
	return &Engine{
		runtime:   visibleText{runtime},
		gate:      gate,
		tools:     toolProvider,
		config:    config,
		logger:    logger,
		telemetry: telemetry,
		slots:     make(map[Lane]chan struct{}),
		pending:   make(map[string]chan struct{}),
	}, nil
}

func (e *Engine) Ready(ctx context.Context, principalID string) (bool, error) {
	return e.gate.Ready(ctx, principalID)
}

func (e *Engine) Tools(ctx context.Context, principalID string) (agentruntime.ToolSet, error) {
	return e.tools.ToolsFor(ctx, principalID)
}

type Switches struct {
	WebSearch bool
	Memory    string
}

// An error fails the turn instead of guessing either way.
func (e *Engine) Switches(ctx context.Context, principalID string) (Switches, error) {
	var switches Switches
	var err error
	switches.WebSearch, err = e.webSearchEnabled(ctx, principalID)
	if err == nil {
		switches.Memory, err = e.memoryText(ctx, principalID)
	}
	return switches, err
}

type Parts struct {
	Message string
	// Set when anything in the turn was forwarded, a file without a caption included.
	Forwarded     bool
	ForwardedText string
	Hint          string
	HintGroup     string
	Notice        string
	Subject       string
	Attachments   string
	// A BCP-47 tag, or empty when unknown.
	Language string
	// For a message that is not the user's own words, whose language must not change the
	// conversation's.
	LanguageHeld bool
}

func (e *Engine) Compose(ctx context.Context, principalID string, parts Parts) string {
	message := parts.Message
	switch {
	case parts.Forwarded && strings.TrimSpace(message) == "":
		message = prompt.Prepend(prompt.Forwarded, parts.ForwardedText)
	case parts.Forwarded:
		message = strings.TrimRight(message+"\n\n"+prompt.Prepend(prompt.ForwardedAlong, parts.ForwardedText), "\n")
	}
	message = prompt.Prepend(prompt.ToolHint(parts.Hint, parts.HintGroup), message)
	message = prompt.Prepend(prompt.Notice(parts.Notice), message)
	message = e.withUser(principalID, withPlace(e.placeLines(ctx, principalID), e.withCollections(ctx, principalID, message)))
	message = prompt.Prepend(parts.Subject, message)
	switch {
	case e.config.NoConversationLanguage:
	case parts.LanguageHeld:
		message = prompt.Prepend(prompt.ConversationLanguageHeld(parts.Language), message)
	default:
		message = prompt.Prepend(prompt.ConversationLanguage(parts.Language), message)
	}
	message = e.withTime(message)
	if parts.Attachments == "" {
		return message
	}
	if strings.TrimSpace(message) == "" {
		return parts.Attachments
	}
	return strings.TrimRight(message, "\n") + "\n\n" + parts.Attachments
}

type Run struct {
	PrincipalID string
	SessionID   string
	// Names the run, so what its tools stage goes out with its reply.
	Turn      string
	Message   string
	Images    []agentruntime.Image
	Tools     agentruntime.ToolSet
	Memory    string
	WebSearch bool
	Kind      agentruntime.RunKind
	// Both empty leaves the runtime's default.
	Model  string
	Effort string
	Run    *tools.Run
	Sink   agentruntime.EventSink
}

type Result struct {
	agentruntime.RunResult
	Calls  int
	Called map[string]bool
}

// The result is filled in even when the run failed.
func (e *Engine) Run(ctx context.Context, run Run) (Result, error) {
	started := e.config.Now()
	counting := e.newCountingSink(run.PrincipalID, run.Turn, run.Run)
	var sink agentruntime.EventSink = counting
	if run.Sink != nil {
		sink = sinks{counting, run.Sink}
	}
	request := agentruntime.RunRequest{
		PrincipalID: run.PrincipalID,
		SessionID:   run.SessionID,
		Message:     run.Message,
		Images:      run.Images,
		Tools:       run.Tools,
		Memory:      run.Memory,
		WebSearch:   run.WebSearch,
		SearchCheck: e.searchCheck(run.PrincipalID, run.WebSearch, true),
		Jobs:        sectionsText(ctx, e.config.Sections, run.PrincipalID),
		Kind:        run.Kind,
		Model:       run.Model,
		Effort:      run.Effort,
	}
	result, err := e.runtime.Run(ctx, request, sink)
	e.saveTraceLater(ctx, tracedRun{
		principalID: run.PrincipalID, key: run.Turn, kind: TraceChat, model: run.Model, effort: run.Effort, started: started,
		result: result, executor: run.Tools.Executor, run: run.Run, recorder: counting.trace,
	})
	calls, called := counting.snapshot()
	return Result{RunResult: result, Calls: calls, Called: called}, err
}

func (e *Engine) MemoryNotes(principalID, turn string) []string {
	if e.config.Memory == nil {
		return nil
	}
	return e.config.Memory.TakeNotes(principalID, turn)
}

// The user must not depend on the model mentioning its memory writes.
func WithMemoryNotes(reply string, notes []string) string {
	if len(notes) == 0 {
		return reply
	}
	return strings.TrimRight(reply, "\n") + "\n\n" + strings.Join(notes, "\n")
}

func (e *Engine) TryAcquire(lane Lane) (release func(), ok bool) {
	slot := e.slot(lane)
	select {
	case slot <- struct{}{}:
		return func() { <-slot }, true
	default:
		return nil, false
	}
}

func (e *Engine) Acquire(ctx context.Context, lane Lane) (release func(), err error) {
	slot := e.slot(lane)
	select {
	case slot <- struct{}{}:
		return func() { <-slot }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (e *Engine) slot(lane Lane) chan struct{} {
	e.mu.Lock()
	defer e.mu.Unlock()
	slot, exists := e.slots[lane]
	if !exists {
		slot = make(chan struct{}, 1)
		e.slots[lane] = slot
	}
	return slot
}

// An error fails the turn instead of guessing either way.
func (e *Engine) webSearchEnabled(ctx context.Context, principalID string) (bool, error) {
	if e.config.WebSearch == nil {
		return false, nil
	}
	return e.config.WebSearch.WebSearchEnabled(ctx, principalID)
}

func (e *Engine) searchCheck(principalID string, webSearch, interactive bool) agentruntime.SearchCheck {
	if !webSearch || e.config.SearchChecks == nil {
		return nil
	}
	return func(ctx context.Context, query string) agentruntime.SearchDecision {
		return e.config.SearchChecks.Check(ctx, principalID, query, interactive)
	}
}

// An error fails the turn instead of running it without what the user asked it to remember.
func (e *Engine) memoryText(ctx context.Context, principalID string) (string, error) {
	if e.config.Memory == nil {
		return "", nil
	}
	return e.config.Memory.Render(ctx, principalID)
}

func sectionsText(ctx context.Context, sections []Section, principalID string) string {
	var texts []string
	for _, section := range sections {
		if text := section.PromptSection(ctx, principalID); text != "" {
			texts = append(texts, text)
		}
	}
	return strings.Join(texts, "\n\n")
}

func FailureReply(ctx context.Context, err error) (string, string) {
	if errors.Is(err, agentruntime.ErrStalled) {
		return StalledReply.Format(ctx), ErrorKindTimeout
	}
	var providerErr *agentruntime.ProviderError
	if errors.As(err, &providerErr) {
		switch providerErr.Category {
		case agentruntime.FailureQuota:
			return QuotaReply.Format(ctx), ErrorKindProviderQuota
		case agentruntime.FailureAuth:
			return ReconnectReply.Format(ctx), ErrorKindProviderAuth
		}
	}
	return UnavailableReply.Format(ctx), ErrorKindRuntime
}

// Runs inside the runtime rather than through the broker, so its calls get no broker audit line and
// the turn's sink records them.
const WebSearchTool = "web_search"

// The broker cannot mark exposure for a tool that runs inside the runtime. The mark waits for the
// result, so the search check of a call in flight never sees that call's own exposure.
type countingSink struct {
	principalID string
	turn        string
	logger      *slog.Logger
	telemetry   Telemetry
	exposure    tools.TurnExposureRecorder
	run         *tools.Run
	trace       *traceRecorder

	mu     sync.Mutex
	calls  int
	called map[string]bool
}

func (e *Engine) newCountingSink(principalID, turn string, run *tools.Run) *countingSink {
	return &countingSink{principalID: principalID, turn: turn, logger: e.logger, telemetry: e.telemetry, exposure: e.config.Exposure, run: run,
		trace: &traceRecorder{now: e.config.Now}, called: make(map[string]bool)}
}

func (c *countingSink) Emit(ctx context.Context, event agentruntime.Event) error {
	if event.LoadsTools() {
		return nil
	}
	if event.Type == "tool_result" {
		c.trace.end(event)
	}
	// A search that ended without any text read nothing from outside.
	if event.Type == "tool_result" && event.Tool == WebSearchTool && event.Text != "" {
		if c.run != nil {
			c.run.MarkExternal(event.Text)
		}
		if c.exposure != nil {
			c.exposure.MarkTurnExposed(ctx, c.principalID, c.turn, true)
		}
		return nil
	}
	if event.Type != "tool_call" {
		return nil
	}
	c.trace.start(event)
	c.mu.Lock()
	c.calls++
	c.called[event.Text] = true
	c.mu.Unlock()
	if event.Text == WebSearchTool {
		c.telemetry.ContextLogger(ctx, c.logger).InfoContext(ctx, "conversation.web_search.called", "principal_id", c.principalID, "tool", WebSearchTool)
	}
	return nil
}

func (c *countingSink) snapshot() (int, map[string]bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	called := make(map[string]bool, len(c.called))
	for name := range c.called {
		called[name] = true
	}
	return c.calls, called
}

func NewID() (string, error) {
	var value [16]byte
	if _, err := rand.Read(value[:]); err != nil {
		return "", fmt.Errorf("generate conversation identifier: %w", err)
	}
	value[6] = value[6]&0x0f | 0x40
	value[8] = value[8]&0x3f | 0x80
	encoded := hex.EncodeToString(value[:])
	return encoded[:8] + "-" + encoded[8:12] + "-" + encoded[12:16] + "-" + encoded[16:20] + "-" + encoded[20:], nil
}

// A failed lookup leaves the line out rather than failing the turn.
func (e *Engine) locationLine(ctx context.Context, principalID string) string {
	if e.config.Locations == nil {
		return ""
	}
	line, err := e.config.Locations.TurnLine(ctx, principalID)
	if err != nil {
		e.telemetry.ContextLogger(ctx, e.logger).WarnContext(ctx, "conversation.location.failed", "principal_id", principalID, "error", err)
		return ""
	}
	return line
}

// A failed lookup leaves the line out rather than failing the turn.
func (e *Engine) tripLine(ctx context.Context, principalID string) string {
	if e.config.Trips == nil {
		return ""
	}
	line, err := e.config.Trips.TurnLine(ctx, principalID)
	if err != nil {
		e.telemetry.ContextLogger(ctx, e.logger).WarnContext(ctx, "conversation.trip.failed", "principal_id", principalID, "error", err)
		return ""
	}
	return line
}

// A failed lookup leaves the line out rather than failing the turn.
func (e *Engine) withCollections(ctx context.Context, principalID, message string) string {
	if e.config.Collections == nil {
		return message
	}
	line, err := e.config.Collections.TurnLine(ctx, principalID)
	if err != nil {
		e.telemetry.ContextLogger(ctx, e.logger).WarnContext(ctx, "conversation.collections.failed", "principal_id", principalID, "error", err)
		return message
	}
	return prompt.Prepend(prompt.Collections(line), message)
}

func (e *Engine) placeLines(ctx context.Context, principalID string) string {
	var lines []string
	for _, line := range []string{e.locationLine(ctx, principalID), e.tripLine(ctx, principalID)} {
		if line != "" {
			lines = append(lines, line)
		}
	}
	return strings.Join(lines, " ")
}
