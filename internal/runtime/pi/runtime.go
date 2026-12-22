package pi

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/vladar107/home-ai-assistant/internal/modelcatalog"
	"github.com/vladar107/home-ai-assistant/internal/prompt"
	agentruntime "github.com/vladar107/home-ai-assistant/internal/runtime"
)

const (
	maximumEventBytes    = 4 << 20
	maximumResponseBytes = 256 << 10
	processStopGrace     = 2 * time.Second
	versionTimeout       = 30 * time.Second
	// defaultStallTimeout is how long a turn may hear nothing from Pi before it counts as stalled.
	// Pi's own retry events count as activity, so its backoff does not trip it.
	defaultStallTimeout = 45 * time.Second
	turnDirectoryPrefix = "turn-"
	systemPromptFile    = "system-prompt.md"
)

// lockdownFlags keep Pi from loading anything of its own beside what the command line names.
var lockdownFlags = []string{
	"--no-extensions",
	"--no-mcp",
	"--no-skills",
	"--no-prompt-templates",
	"--no-themes",
	"--no-context-files",
	"--no-approve",
}

type Config struct {
	Binary     string
	NodeBinary string
	Provider   string
	// Model is the default pair, for runs whose request names none.
	Model           agentruntime.ModelEffort
	ExpectedVersion string
	ProfilesDir     string
	// WebSearchExtension is the entry file of the vendored search extension; empty disables web
	// search.
	WebSearchExtension string
	// StallTimeout overrides the silence that marks a turn as stalled; zero keeps the default.
	StallTimeout time.Duration
	// StopGrace is how long a stop waits after closing Pi's input before it interrupts Pi; zero
	// means 2s, and New refuses a negative one. The waits after the interrupt and after the kill
	// keep their own margins.
	StopGrace time.Duration
	// Logger receives the per-call warning about Pi's own retries; nil discards it.
	Logger *slog.Logger
}

type Runtime struct {
	binary             string
	argsPrefix         []string
	environment        []string
	provider           string
	model              agentruntime.ModelEffort
	profilesDir        string
	webSearchExtension string
	logger             *slog.Logger
	telemetry          Telemetry
	stallTimeout       time.Duration
	stopGrace          time.Duration
	processes          *processLimiter

	gatesMu sync.Mutex
	gates   map[string]*sessionGate
}

// Telemetry receives one record per assistant message, timed from its message_start, and one span
// per model call, which also covers calls that never finish.
type Telemetry interface {
	RecordModelCall(ctx context.Context, principal, provider, model, effort, stopReason string, duration time.Duration)
	RecordModelTokens(ctx context.Context, principal, provider, model, effort, kind string, tools, firstCall bool, input, output, cacheRead, cacheWrite int64)
	// StartModelCall returns the call's span context, a function that records one Pi retry by
	// category, and one that ends the call with its outcome.
	StartModelCall(ctx context.Context, principal string) (context.Context, func(string), func(string))
	ContextLogger(ctx context.Context, logger *slog.Logger) *slog.Logger
	// RecordModelStall counts a turn that went silent, by outcome: retried_ok, retried_failed, or
	// not_retried.
	RecordModelStall(ctx context.Context, principal, outcome string)
	// RecordModelProcesses changes the count of Pi processes of a kind, chat, task, or background,
	// in a state, running or waiting for a slot.
	RecordModelProcesses(ctx context.Context, kind, state string, delta int64)
	// RecordToolGroupLoad counts one load_tools call by the group it named: one of the turn's
	// groups, or "unknown".
	RecordToolGroupLoad(ctx context.Context, principal, group string)
}

// SetTelemetry must be called before the first turn.
func (r *Runtime) SetTelemetry(telemetry Telemetry) {
	r.telemetry = telemetry
}

var _ agentruntime.AgentRuntime = (*Runtime)(nil)

func New(ctx context.Context, cfg Config) (*Runtime, error) {
	binary, err := exec.LookPath(cfg.Binary)
	if err != nil {
		return nil, fmt.Errorf("find Pi executable: configured binary is unavailable")
	}
	profilesDir, err := filepath.Abs(cfg.ProfilesDir)
	if err != nil {
		return nil, fmt.Errorf("resolve Pi profiles directory: %w", err)
	}
	if err := preparePrivateDirectory(profilesDir, "profiles"); err != nil {
		return nil, err
	}
	var argsPrefix []string
	if cfg.NodeBinary != "" {
		nodeBinary, err := exec.LookPath(cfg.NodeBinary)
		if err != nil {
			return nil, fmt.Errorf("find Node executable: configured binary is unavailable")
		}
		entrypoint, err := filepath.EvalSymlinks(binary)
		if err != nil {
			return nil, fmt.Errorf("resolve Pi executable: %w", err)
		}
		binary = nodeBinary
		argsPrefix = []string{entrypoint}
	}
	environment, err := restrictedEnvironment(binary)
	if err != nil {
		return nil, err
	}
	if cfg.WebSearchExtension != "" {
		info, err := os.Stat(cfg.WebSearchExtension)
		if err != nil || !info.Mode().IsRegular() {
			return nil, fmt.Errorf("find Pi web search extension: configured file is unavailable")
		}
	}

	// Node loads Pi's whole module graph even for --version, which took over 5 seconds on the NAS.
	checkCtx, cancel := context.WithTimeout(ctx, versionTimeout)
	defer cancel()
	versionArgs := append(append([]string(nil), argsPrefix...), "--version")
	versionCommand := exec.CommandContext(checkCtx, binary, versionArgs...)
	versionCommand.Env = environment
	output, err := versionCommand.Output()
	if err != nil {
		if errors.Is(checkCtx.Err(), context.DeadlineExceeded) {
			return nil, fmt.Errorf("check Pi version: no answer within %s", versionTimeout)
		}
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return nil, fmt.Errorf("check Pi version: executable exited with %d: %s", exitErr.ExitCode(), firstLine(exitErr.Stderr))
		}
		return nil, fmt.Errorf("check Pi version: executable did not report a version")
	}
	if version := strings.TrimSpace(string(output)); version != cfg.ExpectedVersion {
		return nil, fmt.Errorf("check Pi version: got %q, want %q", version, cfg.ExpectedVersion)
	}

	logger := cfg.Logger
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	removeStaleTurnDirectories(profilesDir, logger)
	stallTimeout := cfg.StallTimeout
	if stallTimeout <= 0 {
		stallTimeout = defaultStallTimeout
	}
	if cfg.StopGrace < 0 {
		return nil, fmt.Errorf("Pi stop grace must not be negative")
	}
	stopGrace := cfg.StopGrace
	if stopGrace == 0 {
		stopGrace = processStopGrace
	}

	r := &Runtime{
		binary:             binary,
		argsPrefix:         argsPrefix,
		environment:        environment,
		provider:           cfg.Provider,
		model:              cfg.Model,
		profilesDir:        profilesDir,
		webSearchExtension: cfg.WebSearchExtension,
		logger:             logger,
		stallTimeout:       stallTimeout,
		stopGrace:          stopGrace,
		processes:          newProcessLimiter(maximumProcesses, processCaps),
		gates:              map[string]*sessionGate{},
	}
	r.processes.report = func(kind, state string, delta int64) {
		if r.telemetry != nil {
			r.telemetry.RecordModelProcesses(context.Background(), kind, state, delta)
		}
	}
	return r, nil
}

// removeStaleTurnDirectories deletes the per-turn bridge and prompt directories a killed process
// left behind. It runs before the runtime exists, when no turn can be using one.
func removeStaleTurnDirectories(profilesDir string, logger *slog.Logger) {
	for _, pattern := range []string{"bridge-*", turnDirectoryPrefix + "*"} {
		directories, err := filepath.Glob(filepath.Join(profilesDir, "*", pattern))
		if err != nil {
			continue
		}
		for _, directory := range directories {
			if err := os.RemoveAll(directory); err != nil {
				logger.Warn("pi.bridge.cleanup_failed", "error", err)
			}
		}
	}
}

func (r *Runtime) Run(ctx context.Context, request agentruntime.RunRequest, sink agentruntime.EventSink) (agentruntime.RunResult, error) {
	if request.PrincipalID == "" || request.SessionID == "" ||
		(strings.TrimSpace(request.Message) == "" && len(request.Images) == 0) {
		return agentruntime.RunResult{}, fmt.Errorf("Pi runtime request is incomplete")
	}
	if !request.Tools.Empty() && request.Tools.Executor == nil {
		return agentruntime.RunResult{}, fmt.Errorf("Pi runtime tools require an executor")
	}
	if request.WebSearch && r.webSearchExtension == "" {
		return agentruntime.RunResult{}, fmt.Errorf("Pi runtime web search requires the extension to be configured")
	}
	if request.Effort != "" && !agentruntime.ValidEffort(request.Effort) {
		return agentruntime.RunResult{}, fmt.Errorf("Pi runtime effort %q is not a known level", request.Effort)
	}
	if sink == nil {
		return agentruntime.RunResult{}, fmt.Errorf("Pi runtime event sink is required")
	}
	request.Tools = request.RunTools()
	agentDir, sessionDir, workDir, err := r.principalDirectories(request.PrincipalID)
	if err != nil {
		return agentruntime.RunResult{}, err
	}
	unlock, err := r.lockSession(ctx, request.PrincipalID, sessionDir, request.SessionID)
	if err != nil {
		return agentruntime.RunResult{}, err
	}
	defer unlock()
	// The wait for a slot comes before the process starts, so it never counts as a stall.
	release, err := r.processes.acquire(ctx, request.Kind)
	if err != nil {
		return agentruntime.RunResult{}, err
	}
	defer release()
	turnDir, err := os.MkdirTemp(agentDir, turnDirectoryPrefix)
	if err != nil {
		return agentruntime.RunResult{}, fmt.Errorf("create Pi turn directory: %w", err)
	}
	defer os.RemoveAll(turnDir)
	promptPath, err := writeSystemPrompt(turnDir, prompt.WithSections(request.SystemPrompt(), request.Memory, request.Jobs))
	if err != nil {
		return agentruntime.RunResult{}, err
	}

	args := append(append([]string(nil), r.argsPrefix...),
		"--mode", "rpc",
		"--provider", r.provider,
		"--session-id", request.SessionID,
		"--session-dir", sessionDir,
		"--system-prompt", promptPath,
	)
	environment := append(append([]string(nil), r.environment...), "PI_CODING_AGENT_DIR="+agentDir)
	toolsEnabled := !request.Tools.Empty() || request.WebSearch
	if !toolsEnabled {
		args = append(args, "--no-tools")
	} else {
		// Built-in tools stay off; only the application's bridge and the vendored search extension
		// register tools.
		args = append(args, "--no-builtin-tools")
	}
	if !request.Tools.Empty() || request.WebSearch {
		turnBridge, err := startBridge(ctx, agentDir, request.Tools, request.SearchCheck)
		if err != nil {
			return agentruntime.RunResult{}, err
		}
		defer turnBridge.close()
		if !request.Tools.Empty() {
			args = append(args, "--extension", turnBridge.extension)
		}
		environment = append(environment, turnBridge.environment()...)
	}
	if request.WebSearch {
		args = append(args, "--extension", r.webSearchExtension)
	}
	args = append(args, lockdownFlags...)
	chosen := r.model
	if request.Model != "" {
		chosen = agentruntime.ModelEffort{Model: request.Model, Effort: request.Effort}
		if chosen.Effort == "" {
			chosen.Effort = agentruntime.DefaultEffort
		}
	}
	// Pi restores a resumed session's last model and level unless the command line names both.
	if chosen.Model != "" {
		args = append(args, "--model", chosen.Model)
	}
	if chosen.Effort != "" {
		args = append(args, "--thinking", chosen.Effort)
	}

	snapshot, err := snapshotSession(sessionDir, request.SessionID)
	if err != nil {
		return agentruntime.RunResult{}, err
	}
	result, err := r.attempt(ctx, request, sink, args, environment, workDir, toolsEnabled, chosen.Effort)
	var stall *stallError
	if !errors.As(err, &stall) {
		return result, err
	}
	logger := r.logger
	if r.telemetry != nil {
		logger = r.telemetry.ContextLogger(ctx, logger)
	}
	if restoreErr := snapshot.restore(sessionDir, request.SessionID); restoreErr != nil {
		r.recordStall(ctx, request.PrincipalID, "not_retried")
		logger.Warn("pi.turn.stalled", "principal_id", request.PrincipalID, "retried", false, "restore_error", restoreErr)
		return agentruntime.RunResult{}, err
	}
	logger.Warn("pi.turn.stalled", "principal_id", request.PrincipalID, "retried", true)
	result, err = r.attempt(ctx, request, sink, args, environment, workDir, toolsEnabled, chosen.Effort)
	if err != nil {
		r.recordStall(ctx, request.PrincipalID, "retried_failed")
		return agentruntime.RunResult{}, err
	}
	r.recordStall(ctx, request.PrincipalID, "retried_ok")
	return result, nil
}

func (r *Runtime) recordStall(ctx context.Context, principal, outcome string) {
	if r.telemetry != nil {
		r.telemetry.RecordModelStall(ctx, principal, outcome)
	}
}

// stallError reports a turn that heard nothing from Pi before it did anything a second run would
// repeat: no tool call started and no text reached the sink.
type stallError struct{}

func (e *stallError) Error() string {
	return "Pi runtime produced no output"
}

func (e *stallError) Unwrap() error {
	return agentruntime.ErrStalled
}

// writeSystemPrompt keeps the prompt, which carries the principal's memory and jobs, off Pi's
// command line, where any user of the host could read it. Pi reads --system-prompt as a file when
// the path exists.
func writeSystemPrompt(turnDir, prompt string) (string, error) {
	path := filepath.Join(turnDir, systemPromptFile)
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", fmt.Errorf("create Pi system prompt: %w", err)
	}
	if _, err := file.WriteString(prompt); err != nil {
		_ = file.Close()
		return "", fmt.Errorf("write Pi system prompt: %w", err)
	}
	if err := file.Close(); err != nil {
		return "", fmt.Errorf("write Pi system prompt: %w", err)
	}
	return path, nil
}

// piProcess is a running Pi in RPC mode.
type piProcess struct {
	cmd        *exec.Cmd
	stdin      io.WriteCloser
	stdout     *os.File
	stderr     *tailBuffer
	events     chan rpcEvent
	scanErrors chan error
	waitResult chan error
	done       chan struct{}
}

// startProcess starts Pi and the reading of its events, each at most limit bytes long. The caller
// ends the process with stopProcess and then calls release.
func (r *Runtime) startProcess(ctx context.Context, args, environment []string, workDir string, limit int) (*piProcess, error) {
	cmd := exec.CommandContext(ctx, r.binary, args...)
	cmd.Dir = workDir
	cmd.Env = environment
	stderr := &tailBuffer{limit: stderrTailBytes}
	cmd.Stderr = stderr
	cmd.WaitDelay = processStopGrace
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		// SIGTERM lets Pi finish saving a refreshed sign-in before it exits; SIGINT ends it at once
		// and can lose a refresh token the provider already replaced.
		err := cmd.Process.Signal(syscall.SIGTERM)
		if errors.Is(err, os.ErrProcessDone) {
			return nil
		}
		return err
	}

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("open Pi input: %w", err)
	}
	// Wait closes the reader of a StdoutPipe as soon as the process exits, which can cut off output
	// that was not read yet and fails the read; owning the pipe lets the reader end at EOF.
	stdout, stdoutWriter, err := os.Pipe()
	if err != nil {
		return nil, fmt.Errorf("open Pi output: %w", err)
	}
	cmd.Stdout = stdoutWriter
	err = cmd.Start()
	_ = stdoutWriter.Close()
	if err != nil {
		_ = stdout.Close()
		return nil, fmt.Errorf("start Pi runtime: executable could not be started")
	}

	process := &piProcess{
		cmd: cmd, stdin: stdin, stdout: stdout, stderr: stderr,
		events: make(chan rpcEvent, 64), scanErrors: make(chan error, 1),
		waitResult: make(chan error, 1), done: make(chan struct{}),
	}
	go scanEvents(stdout, limit, process.events, process.scanErrors, process.done)
	go func() {
		process.waitResult <- cmd.Wait()
	}()
	return process, nil
}

// release ends the reading of events.
func (p *piProcess) release() {
	close(p.done)
	_ = p.stdout.Close()
}

// attempt runs one Pi process for the turn.
func (r *Runtime) attempt(ctx context.Context, request agentruntime.RunRequest, sink agentruntime.EventSink, args, environment []string, workDir string, toolsEnabled bool, effort string) (agentruntime.RunResult, error) {
	process, err := r.startProcess(ctx, args, environment, workDir, eventLimit(request.Images))
	if err != nil {
		return agentruntime.RunResult{}, err
	}
	defer process.release()
	cmd, stdin, stderr := process.cmd, process.stdin, process.stderr
	events, scanErrors, waitResult := process.events, process.scanErrors, process.waitResult

	state := &turnState{toolsEnabled: toolsEnabled, sink: sink, telemetry: r.telemetry, logger: r.logger, principal: request.PrincipalID, effort: effort, kind: processKind(request.Kind), tools: !request.Tools.Empty(), groups: groupNames(request.Tools.Groups), agentDir: filepath.Dir(workDir), provider: r.provider}
	// The answer is the catalog the picker and the model checks offer, which Pi's own cache file
	// can lack. Pi gives it while it prepares the prompt, so it arrives before the run settles.
	if err := json.NewEncoder(stdin).Encode(map[string]string{"type": "get_available_models"}); err != nil {
		r.stopProcess(cmd, stdin, waitResult)
		return agentruntime.RunResult{}, fmt.Errorf("send Pi model list request: request could not be written")
	}
	prompt := map[string]any{
		"id":      request.SessionID,
		"type":    "prompt",
		"message": request.Message,
	}
	if images := promptImages(request.Images); len(images) > 0 {
		prompt["images"] = images
	}
	if err := json.NewEncoder(stdin).Encode(prompt); err != nil {
		r.stopProcess(cmd, stdin, waitResult)
		return agentruntime.RunResult{}, fmt.Errorf("send Pi prompt: request could not be written")
	}
	state.openModelCall(ctx)
	defer func() {
		state.closeModelCall(unfinishedOutcome(ctx))
	}()

	silence := time.NewTimer(r.stallTimeout)
	defer silence.Stop()
	stallNoted := false
	for {
		select {
		case event, ok := <-events:
			silence.Reset(r.stallTimeout)
			if !ok {
				exited, waitErr := r.stopProcess(cmd, stdin, waitResult)
				// The scanner reports why it stopped before it closes the stream, and this case
				// can win the select over that report.
				select {
				case err := <-scanErrors:
					if err != nil {
						return agentruntime.RunResult{}, fmt.Errorf("read Pi output: invalid event stream")
					}
				default:
				}
				return agentruntime.RunResult{}, r.exitedEarly(ctx, request.PrincipalID, "read Pi output: event stream ended early", waitErr, exited, stderr)
			}
			state.trackModelCall(ctx, event)
			if category, actionable := providerFailure(event); actionable {
				if event.Type == "message_end" && event.Message != nil && event.Message.Role == "assistant" {
					state.recordAssistantMessage(ctx, event.Message)
				}
				// Pi may be waiting between its own retries; abort_retry ends the turn now.
				_ = json.NewEncoder(stdin).Encode(map[string]string{"type": "abort_retry"})
				r.stopProcess(cmd, stdin, waitResult)
				return agentruntime.RunResult{}, &agentruntime.ProviderError{Category: category}
			}
			settled, err := state.consume(ctx, event)
			if err != nil {
				r.stopProcess(cmd, stdin, waitResult)
				return agentruntime.RunResult{}, err
			}
			if settled {
				r.stopProcess(cmd, stdin, waitResult)
				if !state.promptAcknowledged {
					return agentruntime.RunResult{}, fmt.Errorf("Pi runtime did not acknowledge the prompt")
				}
				result := strings.TrimSpace(state.response.String())
				if result == "" {
					return agentruntime.RunResult{}, fmt.Errorf("Pi runtime returned an empty response")
				}
				return agentruntime.RunResult{Response: result, Final: strings.TrimSpace(state.message.String()), Usage: state.usage, Model: state.model, Tokens: state.tokens}, nil
			}
		case err := <-scanErrors:
			exited, waitErr := r.stopProcess(cmd, stdin, waitResult)
			if err != nil {
				return agentruntime.RunResult{}, fmt.Errorf("read Pi output: invalid event stream")
			}
			return agentruntime.RunResult{}, r.exitedEarly(ctx, request.PrincipalID, "read Pi output: event stream ended early", waitErr, exited, stderr)
		case waitErr := <-waitResult:
			_ = stdin.Close()
			return agentruntime.RunResult{}, r.exitedEarly(ctx, request.PrincipalID, "Pi runtime exited before completing the turn", waitErr, true, stderr)
		case <-silence.C:
			if state.toolStarted || state.response.Len() > 0 {
				// A second run would repeat a tool call or text the user already has, and a long
				// silence after a tool call may still be the model working, so the turn waits for
				// its own deadline as before.
				if !stallNoted {
					stallNoted = true
					r.recordStall(ctx, request.PrincipalID, "not_retried")
					logger := r.logger
					if r.telemetry != nil {
						logger = r.telemetry.ContextLogger(ctx, logger)
					}
					logger.Warn("pi.turn.stalled", "principal_id", request.PrincipalID, "retried", false)
				}
				continue
			}
			state.closeModelCall("stalled")
			r.stopProcess(cmd, stdin, waitResult)
			return agentruntime.RunResult{}, &stallError{}
		case <-ctx.Done():
			r.stopProcess(cmd, stdin, waitResult)
			return agentruntime.RunResult{}, ctx.Err()
		}
	}
}

// promptImages renders the turn's pictures as Pi's ImageContent blocks, the only non-text input
// its RPC prompt accepts.
func promptImages(images []agentruntime.Image) []map[string]string {
	if len(images) == 0 {
		return nil
	}
	encoded := make([]map[string]string, 0, len(images))
	for _, image := range images {
		if len(image.Data) == 0 {
			continue
		}
		mimeType := image.MimeType
		if mimeType == "" {
			mimeType = "image/jpeg"
		}
		encoded = append(encoded, map[string]string{
			"type":     "image",
			"data":     base64.StdEncoding.EncodeToString(image.Data),
			"mimeType": mimeType,
		})
	}
	return encoded
}

// principalDirectories resolves the principal's own agent directory. Pi reads auth.json only from
// there, so a directory that is missing or shared means the subscription is not connected for this
// principal rather than that the runtime is broken.
//
// The working directory must stay the same across turns: Pi resumes a session by id only among
// the sessions recorded for the current working directory, and creates a new session otherwise.
func (r *Runtime) principalDirectories(principalID string) (string, string, string, error) {
	name, err := agentruntime.ProfileDirectoryName(principalID)
	if err != nil {
		return "", "", "", err
	}
	agentDir := filepath.Join(r.profilesDir, name)
	info, err := os.Lstat(agentDir)
	if err != nil || !isRealDirectory(info) {
		return "", "", "", &agentruntime.ProviderError{Category: agentruntime.FailureAuth}
	}
	sessionDir := filepath.Join(agentDir, "sessions")
	if err := preparePrivateDirectory(sessionDir, "session"); err != nil {
		return "", "", "", err
	}
	workDir := filepath.Join(agentDir, "workspace")
	if err := preparePrivateDirectory(workDir, "workspace"); err != nil {
		return "", "", "", err
	}
	return agentDir, sessionDir, workDir, nil
}

// SessionDirectory is where Pi keeps the principal's session files, for reading their history. It
// is not created here, so a principal who never had a turn has none.
func (r *Runtime) SessionDirectory(principalID string) (string, error) {
	name, err := agentruntime.ProfileDirectoryName(principalID)
	if err != nil {
		return "", err
	}
	return filepath.Join(r.profilesDir, name, "sessions"), nil
}

func restrictedEnvironment(binary string) ([]string, error) {
	homeDir, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(homeDir) == "" || strings.ContainsAny(homeDir, "\r\n") {
		return nil, fmt.Errorf("resolve Pi authentication directory")
	}
	return []string{
		"HOME=" + homeDir,
		"PATH=" + filepath.Dir(binary),
	}, nil
}

type rpcEvent struct {
	Type                  string                 `json:"type"`
	Command               string                 `json:"command"`
	Success               bool                   `json:"success"`
	ErrorMessage          string                 `json:"errorMessage"`
	ToolName              string                 `json:"toolName"`
	ToolCallID            string                 `json:"toolCallId"`
	Args                  json.RawMessage        `json:"args"`
	IsError               bool                   `json:"isError"`
	Result                *rpcToolResult         `json:"result"`
	Attempt               int                    `json:"attempt"`
	WillRetry             bool                   `json:"willRetry"`
	Data                  json.RawMessage        `json:"data"`
	Message               *rpcMessage            `json:"message"`
	AssistantMessageEvent *assistantMessageEvent `json:"assistantMessageEvent"`
}

type rpcToolResult struct {
	Content []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"content"`
}

// text joins the text parts of a tool result.
func (r *rpcToolResult) text() string {
	if r == nil {
		return ""
	}
	var parts []string
	for _, part := range r.Content {
		if part.Type == "text" {
			parts = append(parts, part.Text)
		}
	}
	return strings.Join(parts, "\n")
}

type rpcMessage struct {
	Role         string    `json:"role"`
	Provider     string    `json:"provider"`
	Model        string    `json:"model"`
	StopReason   string    `json:"stopReason"`
	ErrorMessage string    `json:"errorMessage"`
	Usage        *rpcUsage `json:"usage"`
}

type rpcUsage struct {
	Input      int64 `json:"input"`
	Output     int64 `json:"output"`
	CacheRead  int64 `json:"cacheRead"`
	CacheWrite int64 `json:"cacheWrite"`
}

type assistantMessageEvent struct {
	Type  string `json:"type"`
	Delta string `json:"delta"`
}

var failureCategories = []struct {
	substring string
	category  agentruntime.FailureCategory
}{
	{"usage limit", agentruntime.FailureQuota},
	{"quota", agentruntime.FailureQuota},
	{"billing", agentruntime.FailureQuota},
	{"unauthorized", agentruntime.FailureAuth},
	{"authentication", agentruntime.FailureAuth},
	{"invalid_grant", agentruntime.FailureAuth},
	{"token expired", agentruntime.FailureAuth},
	{"refresh token", agentruntime.FailureAuth},
	{"not logged in", agentruntime.FailureAuth},
	{"no credentials", agentruntime.FailureAuth},
	{"no api key", agentruntime.FailureAuth},
}

// providerFailure reports the actionable category of a failed turn; anything else is left to Pi's own retry.
func providerFailure(event rpcEvent) (agentruntime.FailureCategory, bool) {
	var text string
	switch event.Type {
	case "message_end":
		if event.Message == nil || event.Message.StopReason != "error" {
			return "", false
		}
		text = event.Message.ErrorMessage
	case "auto_retry_start":
		text = event.ErrorMessage
	default:
		return "", false
	}
	return actionableFailure(text)
}

func actionableFailure(text string) (agentruntime.FailureCategory, bool) {
	lowered := strings.ToLower(text)
	for _, candidate := range failureCategories {
		if strings.Contains(lowered, candidate.substring) {
			return candidate.category, true
		}
	}
	return "", false
}

// Pi reports a retry only by its error text, so its category is a coarse reading of that text.
var retryCategories = []struct{ substring, category string }{
	{"server_busy", "busy"},
	{"servers are currently busy", "busy"},
	{"at capacity", "busy"},
	{"high demand", "busy"},
	{"too quickly", "rate_limit"},
	{"rate limit", "rate_limit"},
	{"rate_limit", "rate_limit"},
	{"too many requests", "rate_limit"},
	{"429", "rate_limit"},
	{"overloaded", "overloaded"},
	{"529", "overloaded"},
	{"503", "overloaded"},
	{"service unavailable", "overloaded"},
	{"temporarily unavailable", "overloaded"},
	{"timed out", "timeout"},
	{"timeout", "timeout"},
	{"500", "server_error"},
	{"502", "server_error"},
	{"504", "server_error"},
	{"520", "server_error"},
	{"524", "server_error"},
	{"525", "server_error"},
	{"server error", "server_error"},
	{"internal error", "server_error"},
	{"network", "network"},
	{"connection", "network"},
	{"fetch failed", "network"},
	{"socket", "network"},
	{"econnreset", "network"},
	{"econnrefused", "network"},
	{"etimedout", "network"},
	{"epipe", "network"},
	{"stream disconnected", "network"},
	{"cut short", "network"},
	{"ended the response", "network"},
}

func retryCategory(text string) string {
	if category, actionable := actionableFailure(text); actionable {
		return string(category)
	}
	lowered := strings.ToLower(text)
	for _, candidate := range retryCategories {
		if strings.Contains(lowered, candidate.substring) {
			return candidate.category
		}
	}
	return "other"
}

// unfinishedOutcome reads the context first: once the deadline passes Pi is interrupted, and its
// abort events, exit, or closed stream can arrive before ctx.Done is selected.
func unfinishedOutcome(ctx context.Context) string {
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return "timeout"
	case errors.Is(ctx.Err(), context.Canceled):
		return "cancelled"
	}
	return "failed"
}

// eventLimit is the longest event a turn may emit. Pi repeats the prompt's images, which it may
// re-encode, in the events that carry the user's message.
func eventLimit(images []agentruntime.Image) int {
	limit := maximumEventBytes
	for _, image := range images {
		limit += 2 * base64.StdEncoding.EncodedLen(len(image.Data))
	}
	return limit
}

func scanEvents(reader io.Reader, limit int, events chan<- rpcEvent, scanErrors chan<- error, done <-chan struct{}) {
	defer close(events)
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 64*1024), limit)
	for scanner.Scan() {
		var event rpcEvent
		if err := json.Unmarshal(scanner.Bytes(), &event); err != nil {
			scanErrors <- err
			return
		}
		// Run stops reading after a rejected event; a plain send would block forever.
		select {
		case events <- event:
		case <-done:
			return
		}
	}
	scanErrors <- scanner.Err()
}

// turnState accumulates one turn's reply. A turn with tools may span several assistant messages
// around tool calls; their texts are joined by a blank line.
type turnState struct {
	toolsEnabled       bool
	sink               agentruntime.EventSink
	response           strings.Builder
	message            strings.Builder
	promptAcknowledged bool
	toolStarted        bool
	separatorPending   bool
	telemetry          Telemetry
	logger             *slog.Logger
	principal          string
	effort             string
	kind               string
	tools              bool
	model              string
	tokens             agentruntime.TokenCounts
	messageStarted     time.Time
	usage              agentruntime.Usage
	modelCall          *modelCall
	completedCalls     int
	// groups are the turn's deferred tool groups by name.
	groups map[string]bool
	// agentDir is the principal's Pi profile, where the models Pi offers are saved.
	agentDir string
	provider string
}

func groupNames(groups []agentruntime.ToolGroup) map[string]bool {
	names := make(map[string]bool, len(groups))
	for _, group := range groups {
		names[group.Name] = true
	}
	return names
}

// recordGroupLoad counts a load_tools call by the group it names, keeping the label to the turn's
// groups.
func (s *turnState) recordGroupLoad(ctx context.Context, arguments json.RawMessage) {
	if s.telemetry == nil {
		return
	}
	var load struct {
		Group string `json:"group"`
	}
	group := "unknown"
	if json.Unmarshal(arguments, &load) == nil && s.groups[load.Group] {
		group = load.Group
	}
	s.telemetry.RecordToolGroupLoad(ctx, s.principal, group)
}

// modelCall lasts from the moment control passes to the model until its outcome is known: an
// assistant message that succeeded, a failure Pi will not retry, or the end of the turn. Pi's own
// retries and their backoff stay inside the call. turn_start precedes every assistant request,
// after the prompt and after each tool batch.
type modelCall struct {
	ctx      context.Context
	retried  func(string)
	end      func(string)
	retries  int
	category string
	// failed holds an errored message's outcome until agent_end says whether Pi retries it.
	failed bool
}

func (s *turnState) openModelCall(ctx context.Context) {
	if s.modelCall != nil {
		return
	}
	call := &modelCall{ctx: ctx, retried: func(string) {}, end: func(string) {}}
	if s.telemetry != nil {
		call.ctx, call.retried, call.end = s.telemetry.StartModelCall(ctx, s.principal)
	}
	s.modelCall = call
}

func (s *turnState) closeModelCall(outcome string) {
	call := s.modelCall
	if call == nil {
		return
	}
	s.modelCall = nil
	call.end(outcome)
	if call.retries == 0 {
		return
	}
	logger := s.logger
	if s.telemetry != nil {
		logger = s.telemetry.ContextLogger(call.ctx, logger)
	}
	logger.Warn("pi.model_call.retried",
		"principal_id", s.principal,
		"category", call.category,
		"retries", call.retries,
		"outcome", outcome,
	)
}

// saveOfferedModels records the provider's models from Pi's answer to get_available_models. A
// failed answer or save keeps the previous list and never fails the turn.
func (s *turnState) saveOfferedModels(event rpcEvent) {
	if !event.Success || s.agentDir == "" {
		s.logger.Warn("pi.models.unavailable", "principal_id", s.principal)
		return
	}
	offered, err := offeredModels(event, s.provider)
	if err != nil {
		s.logger.Warn("pi.models.unreadable", "principal_id", s.principal)
		return
	}
	if len(offered) == 0 {
		return
	}
	if err := modelcatalog.SaveOffered(s.agentDir, s.provider, offered); err != nil {
		s.logger.Warn("pi.models.save_failed", "principal_id", s.principal, "error", err)
	}
}

func (s *turnState) trackModelCall(ctx context.Context, event rpcEvent) {
	switch event.Type {
	case "turn_start":
		s.openModelCall(ctx)
	case "agent_end":
		if s.modelCall == nil || !s.modelCall.failed {
			return
		}
		if event.WillRetry {
			s.modelCall.failed = false
			return
		}
		s.closeModelCall(unfinishedOutcome(ctx))
	case "auto_retry_start":
		s.openModelCall(ctx)
		category := retryCategory(event.ErrorMessage)
		s.modelCall.retried(category)
		s.modelCall.retries = max(s.modelCall.retries+1, event.Attempt)
		s.modelCall.category = category
	case "auto_retry_end":
		if !event.Success {
			s.closeModelCall(unfinishedOutcome(ctx))
		}
	}
}

func (s *turnState) consume(ctx context.Context, event rpcEvent) (bool, error) {
	switch event.Type {
	case "response":
		if event.Command == "get_available_models" {
			s.saveOfferedModels(event)
		}
		if event.Command == "prompt" {
			if !event.Success {
				return false, fmt.Errorf("Pi runtime rejected the prompt")
			}
			var data struct {
				Disposition string `json:"disposition"`
			}
			_ = json.Unmarshal(event.Data, &data)
			if data.Disposition != "" && data.Disposition != "started" {
				return false, fmt.Errorf("Pi runtime did not start a run for the prompt")
			}
			s.promptAcknowledged = true
		}
	case "message_start":
		if event.Message != nil && event.Message.Role == "assistant" && s.response.Len() > 0 {
			s.separatorPending = true
		}
		if event.Message != nil && event.Message.Role == "assistant" {
			s.messageStarted = time.Now()
			s.message.Reset()
		}
	case "message_end":
		if event.Message != nil && event.Message.Role == "assistant" {
			s.recordAssistantMessage(ctx, event.Message)
			if err := s.sink.Emit(ctx, agentruntime.Event{Type: "model_call", Usage: messageUsage(event.Message)}); err != nil {
				return false, fmt.Errorf("emit Pi runtime event: %w", err)
			}
		}
	case "message_update":
		if event.AssistantMessageEvent == nil {
			return false, nil
		}
		switch event.AssistantMessageEvent.Type {
		case "text_delta":
			return false, s.appendText(ctx, event.AssistantMessageEvent.Delta)
		case "toolcall_start", "toolcall_delta", "toolcall_end":
			if !s.toolsEnabled {
				return false, fmt.Errorf("Pi runtime emitted a tool event while tools are disabled")
			}
		}
	case "tool_execution_start":
		if !s.toolsEnabled {
			return false, fmt.Errorf("Pi runtime emitted a tool event while tools are disabled")
		}
		// A group load has no effect outside the session, which a retry rewinds, so it alone does
		// not stop a stalled turn from being retried.
		if event.ToolName == agentruntime.LoadToolsName {
			s.recordGroupLoad(ctx, event.Args)
		} else {
			s.toolStarted = true
		}
		if err := s.sink.Emit(ctx, agentruntime.Event{Type: "tool_call", Text: event.ToolName, Tool: event.ToolName, CallID: event.ToolCallID, Arguments: event.Args}); err != nil {
			return false, fmt.Errorf("emit Pi runtime event: %w", err)
		}
	case "tool_execution_update", "tool_execution_end":
		if !s.toolsEnabled {
			return false, fmt.Errorf("Pi runtime emitted a tool event while tools are disabled")
		}
		if event.Type == "tool_execution_end" {
			if err := s.sink.Emit(ctx, agentruntime.Event{Type: "tool_result", Tool: event.ToolName, Text: event.Result.text(), CallID: event.ToolCallID, IsError: event.IsError}); err != nil {
				return false, fmt.Errorf("emit Pi runtime event: %w", err)
			}
		}
	case "agent_settled":
		return true, nil
	case "extension_error":
		return false, fmt.Errorf("Pi runtime reported an extension error")
	}
	return false, nil
}

func (s *turnState) recordAssistantMessage(ctx context.Context, message *rpcMessage) {
	started := s.messageStarted
	s.messageStarted = time.Time{}
	s.usage.ModelCalls++
	// Pi reports its own run failures as an assistant message that no turn_start preceded.
	s.openModelCall(ctx)
	if message.StopReason == "error" || message.StopReason == "aborted" {
		s.modelCall.failed = true
	} else {
		s.closeModelCall("completed")
	}
	if s.telemetry != nil && !started.IsZero() {
		s.telemetry.RecordModelCall(ctx, s.principal, message.Provider, message.Model, s.effort, message.StopReason, time.Since(started))
	}
	if message.Model != "" {
		s.model = message.Model
	}
	usage := message.Usage
	if usage == nil {
		return
	}
	s.tokens.Input += usage.Input
	s.tokens.Output += usage.Output
	s.tokens.CacheRead += usage.CacheRead
	s.tokens.CacheWrite += usage.CacheWrite
	s.usage.PromptTokens += usage.Input + usage.CacheRead + usage.CacheWrite
	s.usage.OutputTokens += usage.Output
	if s.telemetry != nil {
		s.telemetry.RecordModelTokens(ctx, s.principal, message.Provider, message.Model, s.effort, s.kind, s.tools, s.completedCalls == 0, usage.Input, usage.Output, usage.CacheRead, usage.CacheWrite)
	}
	if message.StopReason != "error" && message.StopReason != "aborted" {
		s.completedCalls++
	}
}

// messageUsage is one assistant message's share of a turn's usage.
func messageUsage(message *rpcMessage) agentruntime.Usage {
	usage := agentruntime.Usage{ModelCalls: 1}
	if message.Usage != nil {
		usage.PromptTokens = message.Usage.Input + message.Usage.CacheRead + message.Usage.CacheWrite
		usage.OutputTokens = message.Usage.Output
	}
	return usage
}

func (s *turnState) appendText(ctx context.Context, delta string) error {
	if s.separatorPending {
		s.separatorPending = false
		s.response.WriteString("\n\n")
	}
	if s.response.Len()+len(delta) > maximumResponseBytes {
		return fmt.Errorf("Pi runtime response exceeded the size limit")
	}
	s.response.WriteString(delta)
	s.message.WriteString(delta)
	if err := s.sink.Emit(ctx, agentruntime.Event{Type: "text_delta", Text: delta}); err != nil {
		return fmt.Errorf("emit Pi runtime event: %w", err)
	}
	return nil
}

// sessionSnapshot records the size of each of a session's files before a turn, so a stalled turn
// can be undone: Pi appends the user's message to the file during the turn, and its RPC has no
// command that removes it.
type sessionSnapshot map[string]int64

func sessionFiles(sessionDir, sessionID string) ([]string, error) {
	return filepath.Glob(filepath.Join(sessionDir, "*_"+sessionID+".jsonl"))
}

// DeleteSession removes a session's files once no turn holds it, for a one-off run that is never
// resumed.
func (r *Runtime) DeleteSession(ctx context.Context, principalID, sessionID string) error {
	sessionDir, err := r.SessionDirectory(principalID)
	if err != nil {
		return err
	}
	unlock, err := r.lockSession(ctx, principalID, sessionDir, sessionID)
	if err != nil {
		return err
	}
	defer unlock()
	paths, err := sessionFiles(sessionDir, sessionID)
	if err != nil {
		return fmt.Errorf("find Pi session files: %w", err)
	}
	var failures []error
	for _, path := range paths {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			failures = append(failures, fmt.Errorf("remove Pi session file: %w", err))
		}
	}
	return errors.Join(failures...)
}

func snapshotSession(sessionDir, sessionID string) (sessionSnapshot, error) {
	paths, err := sessionFiles(sessionDir, sessionID)
	if err != nil {
		return nil, fmt.Errorf("find Pi session files: %w", err)
	}
	snapshot := sessionSnapshot{}
	for _, path := range paths {
		info, err := os.Stat(path)
		if err != nil {
			return nil, fmt.Errorf("inspect Pi session file: %w", err)
		}
		snapshot[path] = info.Size()
	}
	return snapshot, nil
}

// restore cuts the session back to its pre-turn state: files the turn created are removed and
// files that existed are truncated to their old size. Pi must have stopped.
func (s sessionSnapshot) restore(sessionDir, sessionID string) error {
	paths, err := sessionFiles(sessionDir, sessionID)
	if err != nil {
		return err
	}
	for _, path := range paths {
		size, existed := s[path]
		if !existed {
			if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
			continue
		}
		if err := os.Truncate(path, size); err != nil {
			return err
		}
	}
	return nil
}

// stopProcess ends Pi and reports whether it was reaped in time, with what its wait returned.
func (r *Runtime) stopProcess(cmd *exec.Cmd, stdin io.Closer, waitResult <-chan error) (bool, error) {
	_ = stdin.Close()
	select {
	case err := <-waitResult:
		return true, err
	case <-time.After(r.stopGrace):
	}
	if cmd.Process != nil {
		_ = cmd.Process.Signal(syscall.SIGTERM)
	}
	select {
	case err := <-waitResult:
		return true, err
	case <-time.After(processStopGrace):
	}
	if cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
	select {
	case err := <-waitResult:
		return true, err
	case <-time.After(processStopGrace):
	}
	return false, nil
}

func preparePrivateDirectory(path, purpose string) error {
	info, err := os.Lstat(path)
	switch {
	case err == nil:
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return fmt.Errorf("Pi %s directory must be a real directory", purpose)
		}
	case errors.Is(err, os.ErrNotExist):
		err := os.Mkdir(path, 0o700)
		if errors.Is(err, os.ErrExist) {
			// A concurrent first turn of the principal created it; check what it is.
			return preparePrivateDirectory(path, purpose)
		}
		if err != nil {
			return fmt.Errorf("create Pi %s directory: %w", purpose, err)
		}
	case err != nil:
		return fmt.Errorf("inspect Pi %s directory: %w", purpose, err)
	}
	return nil
}

func isRealDirectory(info os.FileInfo) bool {
	return info.Mode()&os.ModeSymlink == 0 && info.IsDir()
}

// firstLine keeps a failed command's report to one short line for the startup error.
func firstLine(output []byte) string {
	line, _, _ := strings.Cut(strings.TrimSpace(string(output)), "\n")
	if len(line) > 200 {
		line = line[:200]
	}
	return line
}
