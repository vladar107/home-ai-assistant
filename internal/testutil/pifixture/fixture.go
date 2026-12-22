package pifixture

import (
	"bufio"
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
)

const Version = "0.0.0-fixture"

// RetryBackoff is how long the retry scenario waits between its failed attempt and the retry.
const RetryBackoff = 300 * time.Millisecond

type Report struct {
	Args        []string `json:"args"`
	Environment []string `json:"environment"`
	Directory   string   `json:"directory"`
	Files       []string `json:"files"`
	PID         int      `json:"pid"`
	PromptID    string   `json:"prompt_id"`
	Message     string   `json:"message"`
	Images      []Image  `json:"images"`
	// SystemPrompt is the prompt Pi would use: the contents of the --system-prompt file when the
	// argument names one, as Pi 1.10.0 reads it, and the argument itself otherwise.
	// SystemPromptMode is that file's permission bits, zero when it is not a file.
	SystemPrompt     string      `json:"system_prompt"`
	SystemPromptMode os.FileMode `json:"system_prompt_mode"`
	// BridgeFiles lists the directory of the --extension argument and Tools holds the tools.json
	// beside it, both captured while the turn is running because the adapter removes them after.
	BridgeFiles []string        `json:"bridge_files"`
	Tools       json.RawMessage `json:"tools"`
	// Commands are the commands sent before the prompt, in order.
	Commands []string `json:"commands"`
	// AbortReceived is rewritten by the retry scenarios once they stop waiting for abort_retry.
	AbortReceived bool `json:"abort_received"`
	// Results are the tool results the relay scenario read, as the model would, rewritten after
	// each call.
	Results []BridgeResult `json:"results"`
}

// Image is one picture the prompt carried, kept as Pi receives it.
type Image struct {
	Type     string `json:"type"`
	Data     string `json:"data"`
	MimeType string `json:"mimeType"`
}

// BridgeCall is what the tool scenario posts to the application, mirroring the real extension.
type BridgeCall struct {
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
}

type BridgeResult struct {
	Text    string `json:"text"`
	IsError bool   `json:"isError"`
}

// OfferedModels is what the stand-in answers to get_available_models: two models of provider, as
// Pi describes them, and one of another provider.
func OfferedModels(provider string) []map[string]any {
	return []map[string]any{
		{"id": "fixture-sol", "name": "Fixture Sol", "provider": provider, "reasoning": true, "contextWindow": 500000,
			"cost": map[string]float64{"input": 2, "output": 10}, "thinkingLevelMap": map[string]any{"off": nil, "minimal": "low"}},
		{"id": "fixture-lite", "name": "Fixture Lite", "provider": provider, "reasoning": false, "contextWindow": 128000,
			"cost": map[string]float64{"input": 0.1, "output": 0.5}},
		{"id": "elsewhere", "name": "Elsewhere", "provider": "other-provider", "reasoning": true},
	}
}

func ReportPath(sessionDir, sessionID string) string {
	return filepath.Join(sessionDir, sessionID+".fixture.json")
}

// What the stand-in does when it is asked for its models without a session, instead of answering
// with OfferedModels. SetModelsScenario selects one.
const (
	ModelsFail    = "fail"
	ModelsExit    = "exit"
	ModelsNone    = "none"
	ModelsGarbage = "garbage"
	// ModelsSilent never answers and outlives its closed input, so only a signal ends it.
	ModelsSilent = "silent"
)

const (
	modelsScenarioFile = "fixture-models-scenario"
	modelsReportFile   = "models.fixture.json"
)

// SetModelsScenario selects the scenario of a run without a session, which has no message to
// select it by, for the principal of agentDir.
func SetModelsScenario(agentDir, scenario string) error {
	return os.WriteFile(filepath.Join(agentDir, modelsScenarioFile), []byte(scenario), 0o600)
}

// ModelsReportPath is where a run without a session leaves its report.
func ModelsReportPath(agentDir string) string {
	return filepath.Join(agentDir, modelsReportFile)
}

// RunIfRequested dispatches before testing parses flags in the child test binary.
func RunIfRequested() {
	// syscall.Exit skips the race detector's one-second sleep in os.Exit; the trade-off is that a
	// race inside the fixture child no longer changes its exit status.
	if len(os.Args) == 2 && os.Args[1] == "--version" {
		fmt.Println(Version)
		syscall.Exit(0)
	}
	if len(os.Args) == 2 && os.Args[1] == "--hold-output" {
		_, _ = io.Copy(io.Discard, os.Stdin)
		syscall.Exit(0)
	}
	if len(os.Args) < 3 || os.Args[1] != "--mode" || os.Args[2] != "rpc" {
		return
	}
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		syscall.Exit(2)
	}
	syscall.Exit(0)
}

func run() error {
	args := map[string]string{}
	var extensions []string
	for i := 1; i < len(os.Args); i++ {
		key := os.Args[i]
		if i+1 < len(os.Args) && !strings.HasPrefix(os.Args[i+1], "-") {
			i++
			args[key] = os.Args[i]
			if key == "--extension" {
				extensions = append(extensions, os.Args[i])
			}
		}
	}
	if slices.Contains(os.Args, "--no-session") {
		return runWithoutSession(args)
	}
	var prompt struct {
		ID      string  `json:"id"`
		Type    string  `json:"type"`
		Message string  `json:"message"`
		Images  []Image `json:"images"`
	}
	// One decoder keeps commands sent after the prompt readable from its buffer. Commands before
	// the prompt are answered once the prompt shows which scenario runs.
	commands := json.NewDecoder(os.Stdin)
	var before []string
	for {
		if err := commands.Decode(&prompt); err != nil {
			return err
		}
		if prompt.Type == "prompt" {
			break
		}
		if prompt.Type != "get_available_models" {
			return fmt.Errorf("unexpected command %q", prompt.Type)
		}
		before = append(before, prompt.Type)
	}
	if prompt.Message == "fixture:stubborn" {
		signal.Ignore(syscall.SIGTERM)
	}
	directory, err := os.Getwd()
	if err != nil {
		return err
	}
	entries, err := os.ReadDir(directory)
	if err != nil {
		return err
	}
	report := Report{Args: os.Args[1:], Environment: os.Environ(), Directory: directory, PID: os.Getpid(), PromptID: prompt.ID, Message: prompt.Message, Images: prompt.Images, Commands: before}
	report.SystemPrompt = args["--system-prompt"]
	if info, err := os.Stat(report.SystemPrompt); err == nil && info.Mode().IsRegular() {
		contents, err := os.ReadFile(report.SystemPrompt)
		if err != nil {
			return err
		}
		report.SystemPrompt, report.SystemPromptMode = string(contents), info.Mode().Perm()
	}
	for _, entry := range entries {
		report.Files = append(report.Files, entry.Name())
	}
	// Only the bridge extension is named bridge.ts; the search extension is never loaded here.
	for _, extension := range extensions {
		if filepath.Base(extension) != "bridge.ts" {
			continue
		}
		bridgeEntries, err := os.ReadDir(filepath.Dir(extension))
		if err != nil {
			return err
		}
		for _, entry := range bridgeEntries {
			report.BridgeFiles = append(report.BridgeFiles, entry.Name())
		}
		report.Tools, err = os.ReadFile(filepath.Join(filepath.Dir(extension), "tools.json"))
		if err != nil {
			return err
		}
	}
	writeReport := func() error {
		data, err := json.Marshal(report)
		if err != nil {
			return err
		}
		// The relay scenario rewrites the report while a test may read it, so it is replaced whole.
		path := ReportPath(args["--session-dir"], args["--session-id"])
		if err := os.WriteFile(path+".tmp", data, 0o600); err != nil {
			return err
		}
		return os.Rename(path+".tmp", path)
	}
	if err := writeReport(); err != nil {
		return err
	}
	output := bufio.NewWriter(os.Stdout)
	emit := func(value any) {
		_ = json.NewEncoder(output).Encode(value)
		_ = output.Flush()
	}
	delta := func(text string) {
		emit(map[string]any{"type": "message_update", "assistantMessageEvent": map[string]string{"type": "text_delta", "delta": text}})
	}
	ack := func() {
		emit(map[string]any{"type": "response", "command": "prompt", "success": true, "data": map[string]string{"disposition": "started"}})
	}
	settle := func() { emit(map[string]string{"type": "agent_settled"}) }
	failMessage := func(text string) {
		emit(map[string]any{"type": "message_end", "message": map[string]any{"role": "assistant", "stopReason": "error", "errorMessage": text}})
	}
	retryStart := func(text string) {
		emit(map[string]any{"type": "auto_retry_start", "attempt": 1, "maxAttempts": 3, "delayMs": 2000, "errorMessage": text})
	}
	const (
		quotaText      = "Codex error: The usage limit has been reached synthetic-private-text"
		authText       = "Unauthorized: token expired synthetic-private-text"
		missingKeyText = "No API key found for fixture-provider synthetic-private-text"
		otherText      = "network error synthetic-private-text"
		busyText       = "server_busy synthetic-private-text"
		capacityText   = "Selected model is at capacity synthetic-private-text"
	)
	if strings.HasPrefix(prompt.Message, "fixture:call ") {
		// Pi runs a tool call between two assistant messages; the events mirror its RPC stream.
		name, arguments, _ := strings.Cut(strings.TrimPrefix(prompt.Message, "fixture:call "), " ")
		ack()
		emit(map[string]any{"type": "message_start", "message": map[string]string{"role": "assistant"}})
		delta("Checking.")
		emit(map[string]any{"type": "message_update", "assistantMessageEvent": map[string]string{"type": "toolcall_start"}})
		var args any = map[string]any{}
		if arguments != "" {
			args = json.RawMessage(arguments)
		}
		emit(map[string]any{"type": "tool_execution_start", "toolCallId": "call-1", "toolName": name, "args": args})
		text, isError, err := callBridge("call-1", name, arguments)
		if err != nil {
			return err
		}
		emit(map[string]any{"type": "tool_execution_end", "toolCallId": "call-1", "toolName": name, "isError": isError})
		emit(map[string]any{"type": "message_start", "message": map[string]string{"role": "assistant"}})
		if isError {
			text = "error: " + text
		}
		delta(text)
		settle()
		_, err = io.Copy(io.Discard, os.Stdin)
		return err
	}
	if _, steps, relay := strings.Cut(prompt.Message, "fixture:relay "); relay {
		// Calls tools in turn, each written "<name> <arguments>" and joined by " then " after
		// "fixture:relay ", which may follow what the application puts before the user's text or a
		// scheduled job's instructions. In the arguments, $email, $phone and $address stand for the
		// first placeholder of that kind an earlier result held, and [[ and ]] for placeholder
		// brackets, as a model copying or making one up would write them. The reply is the last
		// result, streamed a few characters at a time and recorded in the session file with the
		// message.
		ack()
		emit(map[string]any{"type": "message_start", "message": map[string]string{"role": "assistant"}})
		delta("Checking.")
		seen := map[string]string{}
		var text string
		var isError bool
		for i, step := range strings.Split(steps, " then ") {
			name, arguments, _ := strings.Cut(step, " ")
			arguments = strings.NewReplacer("$email", seen["email"], "$phone", seen["phone"], "$address", seen["address"], "[[", "⟦", "]]", "⟧").Replace(arguments)
			id := fmt.Sprintf("call-%d", i+1)
			emit(map[string]any{"type": "message_update", "assistantMessageEvent": map[string]string{"type": "toolcall_start"}})
			emit(map[string]any{"type": "tool_execution_start", "toolCallId": id, "toolName": name, "args": json.RawMessage(cmp.Or(arguments, "{}"))})
			var err error
			if text, isError, err = callBridge(id, name, arguments); err != nil {
				return err
			}
			report.Results = append(report.Results, BridgeResult{Text: text, IsError: isError})
			if err := writeReport(); err != nil {
				return err
			}
			for _, kind := range []string{"email", "phone", "address"} {
				start := strings.Index(text, "⟦"+kind+"-")
				if end := strings.Index(text[max(start, 0):], "⟧"); seen[kind] == "" && start >= 0 && end >= 0 {
					seen[kind] = text[start : start+end+len("⟧")]
				}
			}
			emit(map[string]any{"type": "tool_execution_end", "toolCallId": id, "toolName": name, "isError": isError})
		}
		emit(map[string]any{"type": "message_start", "message": map[string]string{"role": "assistant"}})
		if isError {
			text = "error: " + text
		}
		if err := recordExchange(args["--session-dir"], args["--session-id"], directory, prompt.Message, nil, text); err != nil {
			return err
		}
		for runes := []rune(text); len(runes) > 0; {
			n := min(3, len(runes))
			delta(string(runes[:n]))
			runes = runes[n:]
		}
		settle()
		_, err := io.Copy(io.Discard, os.Stdin)
		return err
	}
	if strings.HasPrefix(prompt.Message, "fixture:load ") {
		// load_tools runs inside the bridge extension and answers from tools.json, as the real one
		// does; a tool named after the group is then called through the bridge. The fixture does not
		// track which tools are declared.
		fields := strings.SplitN(strings.TrimPrefix(prompt.Message, "fixture:load "), " ", 3)
		group := fields[0]
		var manifest struct {
			Groups []struct {
				Name   string `json:"name"`
				Loaded string `json:"loaded"`
			} `json:"groups"`
			Loader struct {
				Unknown string `json:"unknown"`
			} `json:"loader"`
		}
		_ = json.Unmarshal(report.Tools, &manifest)
		text, isError := manifest.Loader.Unknown, true
		for _, candidate := range manifest.Groups {
			if candidate.Name == group {
				text, isError = candidate.Loaded, false
			}
		}
		ack()
		emit(map[string]string{"type": "turn_start"})
		emit(map[string]any{"type": "message_start", "message": map[string]string{"role": "assistant"}})
		emit(map[string]any{"type": "message_update", "assistantMessageEvent": map[string]string{"type": "toolcall_start"}})
		emit(map[string]any{"type": "message_end", "message": map[string]any{"role": "assistant", "stopReason": "toolUse"}})
		emit(map[string]any{"type": "tool_execution_start", "toolCallId": "load-1", "toolName": "load_tools", "args": map[string]string{"group": group}})
		emit(map[string]any{"type": "tool_execution_end", "toolCallId": "load-1", "toolName": "load_tools", "isError": isError,
			"result": map[string]any{"content": []map[string]string{{"type": "text", "text": text}}}})
		answer := "loaded: " + text
		if len(fields) > 1 {
			arguments := ""
			if len(fields) > 2 {
				arguments = fields[2]
			}
			emit(map[string]string{"type": "turn_start"})
			emit(map[string]any{"type": "message_start", "message": map[string]string{"role": "assistant"}})
			emit(map[string]any{"type": "message_update", "assistantMessageEvent": map[string]string{"type": "toolcall_start"}})
			emit(map[string]any{"type": "message_end", "message": map[string]any{"role": "assistant", "stopReason": "toolUse"}})
			emit(map[string]any{"type": "tool_execution_start", "toolCallId": "call-1", "toolName": fields[1], "args": json.RawMessage(cmp.Or(arguments, "{}"))})
			result, failed, err := callBridge("call-1", fields[1], arguments)
			if err != nil {
				return err
			}
			emit(map[string]any{"type": "tool_execution_end", "toolCallId": "call-1", "toolName": fields[1], "isError": failed,
				"result": map[string]any{"content": []map[string]string{{"type": "text", "text": result}}}})
			answer = result
		}
		emit(map[string]string{"type": "turn_start"})
		emit(map[string]any{"type": "message_start", "message": map[string]string{"role": "assistant"}})
		delta(answer)
		emit(map[string]any{"type": "message_end", "message": map[string]any{"role": "assistant", "stopReason": "stop"}})
		settle()
		_, err = io.Copy(io.Discard, os.Stdin)
		return err
	}
	if strings.HasPrefix(prompt.Message, "fixture:search ") {
		// web_search asks the application's search check first, as the vendored extension does, and
		// runs only on "allow".
		query := strings.TrimPrefix(prompt.Message, "fixture:search ")
		ack()
		emit(map[string]any{"type": "message_start", "message": map[string]string{"role": "assistant"}})
		delta("Searching.")
		emit(map[string]any{"type": "message_update", "assistantMessageEvent": map[string]string{"type": "toolcall_start"}})
		emit(map[string]any{"type": "tool_execution_start", "toolCallId": "call-1", "toolName": "web_search", "args": map[string]string{"query": query}})
		text, err := checkSearch(query)
		if err != nil {
			text = "Web search is unavailable right now; the search was not run."
		}
		emit(map[string]any{"type": "tool_execution_end", "toolCallId": "call-1", "toolName": "web_search", "isError": false,
			"result": map[string]any{"content": []map[string]string{{"type": "text", "text": text}}}})
		emit(map[string]any{"type": "message_start", "message": map[string]string{"role": "assistant"}})
		delta("saw: " + text)
		settle()
		_, err = io.Copy(io.Discard, os.Stdin)
		return err
	}
	// Pi answers get_available_models with every model it can use, of every provider.
	for range before {
		if prompt.Message == "fixture:models-fail" {
			emit(map[string]any{"type": "response", "command": "get_available_models", "success": false, "error": "registry unavailable"})
			continue
		}
		emit(map[string]any{"type": "response", "command": "get_available_models", "success": true, "data": map[string]any{"models": OfferedModels(args["--provider"])}})
	}
	switch prompt.Message {
	case "fixture:model":
		// The answering model is the one the command line named, as Pi reports it per message.
		ack()
		emit(map[string]any{"type": "message_start", "message": map[string]string{"role": "assistant", "provider": args["--provider"], "model": args["--model"]}})
		delta("answered by " + args["--model"] + ":" + args["--thinking"])
		emit(map[string]any{"type": "message_end", "message": map[string]any{
			"role": "assistant", "provider": args["--provider"], "model": args["--model"], "stopReason": "stop",
			"usage": map[string]int{"input": 40, "output": 7, "cacheRead": 30, "cacheWrite": 3, "totalTokens": 80},
		}})
		settle()
	case "fixture:usage", "fixture:usage-missing":
		// Two assistant messages around a web_search call, as Pi reports model usage per message.
		ack()
		// User and tool result messages carry usage-shaped fields the runtime must ignore.
		noise := map[string]int{"input": 1000, "output": 1000, "cacheRead": 1000, "cacheWrite": 1000}
		emit(map[string]any{"type": "message_start", "message": map[string]any{"role": "user"}})
		emit(map[string]any{"type": "message_end", "message": map[string]any{"role": "user", "usage": noise}})
		emit(map[string]any{"type": "message_start", "message": map[string]string{"role": "assistant", "provider": "fixture-provider", "model": "fixture-model"}})
		delta("Searching.")
		emit(map[string]any{"type": "message_end", "message": map[string]any{
			"role": "assistant", "provider": "fixture-provider", "model": "fixture-model", "stopReason": "toolUse",
			"usage": map[string]int{"input": 100, "output": 20, "cacheRead": 50, "cacheWrite": 10, "totalTokens": 180},
		}})
		emit(map[string]any{"type": "tool_execution_start", "toolCallId": "call-1", "toolName": "web_search"})
		emit(map[string]any{"type": "tool_execution_end", "toolCallId": "call-1", "toolName": "web_search", "isError": false})
		emit(map[string]any{"type": "message_start", "message": map[string]any{"role": "toolResult"}})
		emit(map[string]any{"type": "message_end", "message": map[string]any{"role": "toolResult", "usage": noise}})
		emit(map[string]any{"type": "message_start", "message": map[string]string{"role": "assistant", "provider": "fixture-provider", "model": "fixture-model"}})
		delta("found")
		final := map[string]any{"role": "assistant", "provider": "fixture-provider", "model": "fixture-model", "stopReason": "stop"}
		if prompt.Message == "fixture:usage" {
			final["usage"] = map[string]int{"input": 30, "output": 5, "cacheRead": 120, "cacheWrite": 0, "totalTokens": 155}
		}
		emit(map[string]any{"type": "message_end", "message": final})
		settle()
	case "fixture:pi-tools":
		// Pi 1.10.0's own order for a parallel tool batch: turn_start precedes every assistant
		// request, and tool ends arrive in completion order before the tool result messages.
		ack()
		emit(map[string]string{"type": "agent_start"})
		emit(map[string]string{"type": "turn_start"})
		emit(map[string]any{"type": "message_start", "message": map[string]any{"role": "system"}})
		emit(map[string]any{"type": "message_end", "message": map[string]any{"role": "system"}})
		emit(map[string]any{"type": "message_start", "message": map[string]any{"role": "user"}})
		emit(map[string]any{"type": "message_end", "message": map[string]any{"role": "user"}})
		emit(map[string]any{"type": "message_start", "message": map[string]string{"role": "assistant"}})
		emit(map[string]any{"type": "message_update", "assistantMessageEvent": map[string]string{"type": "toolcall_start"}})
		emit(map[string]any{"type": "message_end", "message": map[string]any{"role": "assistant", "stopReason": "toolUse"}})
		emit(map[string]any{"type": "tool_execution_start", "toolCallId": "call-1", "toolName": "web_search"})
		emit(map[string]any{"type": "tool_execution_start", "toolCallId": "call-2", "toolName": "web_search"})
		emit(map[string]any{"type": "tool_execution_end", "toolCallId": "call-2", "toolName": "web_search", "isError": false})
		emit(map[string]any{"type": "tool_execution_end", "toolCallId": "call-1", "toolName": "web_search", "isError": false})
		for range 2 {
			emit(map[string]any{"type": "message_start", "message": map[string]any{"role": "toolResult"}})
			emit(map[string]any{"type": "message_end", "message": map[string]any{"role": "toolResult"}})
		}
		emit(map[string]string{"type": "turn_end"})
		emit(map[string]string{"type": "turn_start"})
		emit(map[string]any{"type": "message_start", "message": map[string]string{"role": "assistant"}})
		delta("found")
		emit(map[string]any{"type": "message_end", "message": map[string]any{"role": "assistant", "stopReason": "stop"}})
		emit(map[string]string{"type": "turn_end"})
		emit(map[string]string{"type": "agent_end"})
		settle()
	case "fixture:pi-retry", "fixture:pi-retry-exhausted", "fixture:pi-retry-busy", "fixture:pi-retry-capacity",
		"fixture:pi-retry-reset", "fixture:pi-retry-slow-down", "fixture:pi-retry-unavailable", "fixture:pi-retry-524":
		// Pi 1.10.0 schedules a retry only after the failed attempt's turn and run end, then
		// sleeps through the backoff before starting a new run.
		retryText := otherText
		switch prompt.Message {
		case "fixture:pi-retry-busy":
			retryText = busyText
		case "fixture:pi-retry-capacity":
			retryText = capacityText
		case "fixture:pi-retry-reset":
			retryText = "read ECONNRESET synthetic-private-text"
		case "fixture:pi-retry-slow-down":
			retryText = "slow_down: request rate increased too quickly synthetic-private-text"
		case "fixture:pi-retry-unavailable":
			retryText = "The model is temporarily unavailable synthetic-private-text"
		case "fixture:pi-retry-524":
			retryText = "524 synthetic-private-text"
		}
		ack()
		emit(map[string]string{"type": "agent_start"})
		emit(map[string]string{"type": "turn_start"})
		emit(map[string]any{"type": "message_start", "message": map[string]any{"role": "system"}})
		emit(map[string]any{"type": "message_end", "message": map[string]any{"role": "system"}})
		emit(map[string]any{"type": "message_start", "message": map[string]string{"role": "assistant"}})
		failMessage(retryText)
		emit(map[string]string{"type": "turn_end"})
		emit(map[string]any{"type": "agent_end", "willRetry": true})
		retryStart(retryText)
		emit(map[string]string{"type": "entry_appended"})
		time.Sleep(RetryBackoff)
		emit(map[string]string{"type": "agent_start"})
		emit(map[string]string{"type": "turn_start"})
		emit(map[string]any{"type": "message_start", "message": map[string]string{"role": "assistant"}})
		if prompt.Message == "fixture:pi-retry-exhausted" {
			failMessage(retryText)
			emit(map[string]string{"type": "turn_end"})
			emit(map[string]any{"type": "agent_end", "willRetry": false})
			emit(map[string]any{"type": "auto_retry_end", "success": false, "attempt": 1, "finalError": retryText})
			settle()
			break
		}
		delta("recovered")
		emit(map[string]any{"type": "message_end", "message": map[string]any{"role": "assistant", "stopReason": "stop"}})
		emit(map[string]any{"type": "auto_retry_end", "success": true, "attempt": 1})
		emit(map[string]string{"type": "turn_end"})
		emit(map[string]string{"type": "agent_end"})
		settle()
	case "fixture:usage-retry":
		ack()
		emit(map[string]string{"type": "agent_start"})
		emit(map[string]string{"type": "turn_start"})
		emit(map[string]any{"type": "message_start", "message": map[string]string{"role": "assistant"}})
		emit(map[string]any{"type": "message_end", "message": map[string]any{"role": "assistant", "stopReason": "error", "errorMessage": otherText,
			"usage": map[string]int{"input": 10, "output": 0, "cacheRead": 0, "cacheWrite": 0, "totalTokens": 10}}})
		emit(map[string]string{"type": "turn_end"})
		emit(map[string]any{"type": "agent_end", "willRetry": true})
		retryStart(otherText)
		time.Sleep(RetryBackoff)
		emit(map[string]string{"type": "agent_start"})
		emit(map[string]string{"type": "turn_start"})
		emit(map[string]any{"type": "message_start", "message": map[string]string{"role": "assistant"}})
		delta("recovered")
		emit(map[string]any{"type": "message_end", "message": map[string]any{"role": "assistant", "stopReason": "stop",
			"usage": map[string]int{"input": 20, "output": 5, "cacheRead": 0, "cacheWrite": 0, "totalTokens": 25}}})
		emit(map[string]any{"type": "auto_retry_end", "success": true, "attempt": 1})
		emit(map[string]string{"type": "turn_end"})
		emit(map[string]string{"type": "agent_end"})
		settle()
	case "fixture:web-search":
		// web_search runs inside Pi through the search extension, so no bridge call is made.
		ack()
		emit(map[string]any{"type": "message_start", "message": map[string]string{"role": "assistant"}})
		delta("Searching.")
		emit(map[string]any{"type": "message_update", "assistantMessageEvent": map[string]string{"type": "toolcall_start"}})
		emit(map[string]any{"type": "tool_execution_start", "toolCallId": "call-1", "toolName": "web_search", "args": map[string]string{"query": "synthetic query"}})
		emit(map[string]any{"type": "tool_execution_end", "toolCallId": "call-1", "toolName": "web_search", "isError": false,
			"result": map[string]any{"content": []map[string]string{{"type": "text", "text": "Synthetic result: https://example.com/found?id=1"}}}})
		emit(map[string]any{"type": "message_start", "message": map[string]string{"role": "assistant"}})
		delta("found: synthetic search answer")
		settle()
	case "fixture:stall-once":
		// The first run records the user's message as Pi does and then goes silent; the run after
		// it answers.
		marker := filepath.Join(args["--session-dir"], args["--session-id"]+".stalled")
		if _, statErr := os.Stat(marker); statErr != nil {
			if err := os.WriteFile(marker, nil, 0o600); err != nil {
				return err
			}
			if err := recordExchange(args["--session-dir"], args["--session-id"], directory, prompt.Message, nil, ""); err != nil {
				return err
			}
			ack()
			for {
				time.Sleep(time.Hour)
			}
		}
		if err := recordExchange(args["--session-dir"], args["--session-id"], directory, prompt.Message, nil, "recovered"); err != nil {
			return err
		}
		ack()
		delta("recovered")
		settle()
	case "fixture:stall-after-tool":
		// Counts its starts in a file beside the session so a test can tell a retry happened.
		starts, err := os.OpenFile(filepath.Join(args["--session-dir"], args["--session-id"]+".starts"), os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
		if err != nil {
			return err
		}
		_, _ = starts.WriteString("x")
		_ = starts.Close()
		ack()
		emit(map[string]any{"type": "message_start", "message": map[string]string{"role": "assistant"}})
		emit(map[string]any{"type": "tool_execution_start", "toolCallId": "call-1", "toolName": "web_search"})
		for {
			time.Sleep(time.Hour)
		}
	case "fixture:stall-after-load":
		// The first run loads a tool group and then goes silent; the run after it answers. Starts are
		// counted beside the session.
		starts := filepath.Join(args["--session-dir"], args["--session-id"]+".starts")
		previous, _ := os.ReadFile(starts)
		if err := os.WriteFile(starts, append(previous, 'x'), 0o600); err != nil {
			return err
		}
		ack()
		if len(previous) == 0 {
			emit(map[string]any{"type": "message_start", "message": map[string]string{"role": "assistant"}})
			emit(map[string]any{"type": "tool_execution_start", "toolCallId": "load-1", "toolName": "load_tools", "args": map[string]string{"group": "archive"}})
			emit(map[string]any{"type": "tool_execution_end", "toolCallId": "load-1", "toolName": "load_tools", "isError": false})
			for {
				time.Sleep(time.Hour)
			}
		}
		delta("recovered")
		settle()
	case "fixture:hold", "fixture:stubborn":
		for {
			time.Sleep(time.Hour)
		}
	case "fixture:busy":
		// A turn that keeps working: its events keep the stall timer from firing.
		ack()
		for {
			emit(map[string]string{"type": "message_update"})
			time.Sleep(100 * time.Millisecond)
		}
	case "fixture:exit":
		return nil
	case "fixture:crash":
		fmt.Fprintln(os.Stderr, "Error: synthetic startup failure")
		fmt.Fprintln(os.Stderr, "    at loadAuth (/opt/pi/dist/core/auth.js:12:3) token=synthetic-private-token")
		syscall.Exit(3)
	case "fixture:crash-holding-output":
		// A helper keeps the inherited stdout open until the runtime closes stdin, so the runtime
		// learns of the exit before the output ends.
		self, err := os.Executable()
		if err != nil {
			return err
		}
		holder := exec.Command(self, "--hold-output")
		holder.Stdin, holder.Stdout = os.Stdin, os.Stdout
		if err := holder.Start(); err != nil {
			return err
		}
		fmt.Fprintln(os.Stderr, "Error: synthetic startup failure")
		syscall.Exit(3)
	case "fixture:malformed":
		fmt.Fprintln(os.Stdout, "not-json synthetic-private-text")
	case "fixture:oversized-event":
		fmt.Fprintln(os.Stdout, strings.Repeat("x", (4<<20)+1))
	case "fixture:oversized-response":
		ack()
		delta(strings.Repeat("x", (256<<10)+1))
	case "fixture:reject":
		emit(map[string]any{"type": "response", "command": "prompt", "success": false, "error": "synthetic-private-text"})
	case "fixture:tool":
		emit(map[string]string{"type": "tool_execution_start"})
	case "fixture:toolcall":
		emit(map[string]any{"type": "message_update", "assistantMessageEvent": map[string]string{"type": "toolcall_start"}})
	case "fixture:extension-error":
		emit(map[string]string{"type": "extension_error", "error": "synthetic-private-text"})
	case "fixture:no-ack":
		delta("unacknowledged")
		settle()
	case "fixture:empty":
		ack()
		delta("   ")
		settle()
	case "fixture:quota", "fixture:auth", "fixture:missing-key":
		text := quotaText
		switch prompt.Message {
		case "fixture:auth":
			text = authText
		case "fixture:missing-key":
			text = missingKeyText
		}
		ack()
		failMessage(text)
		emit(map[string]string{"type": "agent_end"})
		settle()
	case "fixture:unrelated-error":
		ack()
		failMessage(otherText)
		settle()
	case "fixture:retry-quota", "fixture:retry-auth":
		text := quotaText
		if prompt.Message == "fixture:retry-auth" {
			text = authText
		}
		ack()
		retryStart(text)
		report.AbortReceived = awaitAbort(commands, 5*time.Second)
		return writeReport()
	case "fixture:retry-transient":
		ack()
		retryStart(otherText)
		emit(map[string]any{"type": "auto_retry_end", "success": true, "attempt": 1})
		delta("reco")
		delta("vered")
		settle()
	case "fixture:flood-after-tool":
		// One write keeps queued events available after the adapter rejects the first.
		var batch strings.Builder
		batch.WriteString("{\"type\":\"tool_execution_start\"}\n")
		for range 1000 {
			batch.WriteString("{\"type\":\"message_update\",\"assistantMessageEvent\":{\"type\":\"text_delta\",\"delta\":\"x\"}}\n")
		}
		fmt.Fprint(os.Stdout, batch.String())
	default:
		sessionFile := filepath.Join(args["--session-dir"], args["--session-id"]+".history")
		answer := "reply: " + prompt.Message
		if strings.HasPrefix(prompt.Message, "remember ") {
			value := strings.TrimPrefix(prompt.Message, "remember ")
			if err := os.WriteFile(sessionFile, []byte(value), 0o600); err != nil {
				return err
			}
			answer = "remembered " + value
		} else if prompt.Message == "recall" {
			value, err := os.ReadFile(sessionFile)
			switch {
			case err == nil:
				answer = string(value)
			case os.IsNotExist(err):
				answer = "nothing remembered"
			default:
				return err
			}
		}
		if err := recordExchange(args["--session-dir"], args["--session-id"], directory, prompt.Message, prompt.Images, answer); err != nil {
			return err
		}
		ack()
		if len(prompt.Images) > 0 {
			// Pi 1.10.0 repeats the user's message, images included, as it starts and as it ends.
			user := map[string]any{"role": "user", "content": userContent(prompt.Message, prompt.Images)}
			emit(map[string]any{"type": "message_start", "message": user})
			emit(map[string]any{"type": "message_end", "message": user})
		}
		middle := len(answer) / 2
		delta(answer[:middle])
		delta(answer[middle:])
		settle()
	}
	_, err = io.Copy(io.Discard, os.Stdin)
	return err
}

// userContent is a user message's content: its text, followed by its images when it has any.
func userContent(message string, images []Image) any {
	if len(images) == 0 {
		return message
	}
	blocks := []any{map[string]string{"type": "text", "text": message}}
	for _, image := range images {
		blocks = append(blocks, image)
	}
	return blocks
}

// runWithoutSession answers each get_available_models as it arrives, as Pi does, and ends with its
// input. The report is written before the answer, so it is there once the answer is.
func runWithoutSession(args map[string]string) error {
	if args["--provider"] != "" && args["--model"] == "" {
		return fmt.Errorf("--provider requires --model")
	}
	agentDir := os.Getenv("PI_CODING_AGENT_DIR")
	scenario, err := os.ReadFile(filepath.Join(agentDir, modelsScenarioFile))
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	directory, err := os.Getwd()
	if err != nil {
		return err
	}
	report := Report{Args: os.Args[1:], Environment: os.Environ(), Directory: directory, PID: os.Getpid()}
	commands, answers := json.NewDecoder(os.Stdin), json.NewEncoder(os.Stdout)
	for {
		var command struct {
			Type string `json:"type"`
		}
		if err := commands.Decode(&command); err == io.EOF {
			return nil
		} else if err != nil {
			return err
		}
		report.Commands = append(report.Commands, command.Type)
		data, err := json.Marshal(report)
		if err != nil {
			return err
		}
		path := ModelsReportPath(agentDir)
		if err := os.WriteFile(path+".tmp", data, 0o600); err != nil {
			return err
		}
		if err := os.Rename(path+".tmp", path); err != nil {
			return err
		}
		if command.Type != "get_available_models" {
			return fmt.Errorf("unexpected command %q", command.Type)
		}
		models := OfferedModels(args["--provider"])
		switch string(scenario) {
		case ModelsFail:
			if err := answers.Encode(map[string]any{"type": "response", "command": command.Type, "success": false, "error": "registry unavailable synthetic-private-text"}); err != nil {
				return err
			}
			continue
		case ModelsExit:
			return fmt.Errorf("synthetic startup failure")
		case ModelsGarbage:
			fmt.Println("not-json synthetic-private-text")
			continue
		case ModelsSilent:
			for {
				time.Sleep(time.Hour)
			}
		case ModelsNone:
			models = slices.DeleteFunc(models, func(model map[string]any) bool { return model["provider"] == args["--provider"] })
		}
		if err := answers.Encode(map[string]any{"type": "response", "command": command.Type, "success": true, "data": map[string]any{"models": models}}); err != nil {
			return err
		}
	}
}

// recordExchange appends the turn to the session file the way Pi 1.10.0 does: a JSONL file named
// <timestamp>_<session id>.jsonl, resumed only when its header records the same working directory,
// with the prompt and the answer as message entries chained by parentId. A prompt's images follow
// its text in the user message's content, as base64 image blocks.
func recordExchange(sessionDir, sessionID, cwd, message string, images []Image, answer string) error {
	matches, err := filepath.Glob(filepath.Join(sessionDir, "*_"+sessionID+".jsonl"))
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	var path, parent string
	var lines []any
	for _, match := range matches {
		data, err := os.ReadFile(match)
		if err != nil {
			return err
		}
		entries := strings.Split(strings.TrimSpace(string(data)), "\n")
		var header struct {
			CWD string `json:"cwd"`
		}
		var last struct {
			ID string `json:"id"`
		}
		if json.Unmarshal([]byte(entries[0]), &header) != nil || header.CWD != cwd {
			continue
		}
		_ = json.Unmarshal([]byte(entries[len(entries)-1]), &last)
		path, parent = match, last.ID
		break
	}
	if path == "" {
		stamp := strings.NewReplacer(":", "-", ".", "-").Replace(now.Format("2006-01-02T15:04:05.000Z"))
		path = filepath.Join(sessionDir, stamp+"_"+sessionID+".jsonl")
		lines = append(lines, map[string]any{"type": "session", "version": 3, "id": sessionID, "timestamp": now.Format(time.RFC3339Nano), "cwd": cwd})
	}
	userID, assistantID := fmt.Sprintf("u%07d", now.UnixNano()%1e7), fmt.Sprintf("a%07d", now.UnixNano()%1e7)
	var parentID any
	if parent != "" {
		parentID = parent
	}
	lines = append(lines,
		map[string]any{"type": "message", "id": userID, "parentId": parentID, "timestamp": now.Format(time.RFC3339Nano),
			"message": map[string]any{"role": "user", "content": userContent(message, images), "timestamp": now.UnixMilli()}})
	if answer == "" {
		return appendLines(path, lines)
	}
	lines = append(lines,
		map[string]any{"type": "message", "id": assistantID, "parentId": userID, "timestamp": now.Format(time.RFC3339Nano),
			"message": map[string]any{"role": "assistant", "content": []map[string]string{{"type": "text", "text": answer}}, "stopReason": "stop", "timestamp": now.UnixMilli()}},
	)
	return appendLines(path, lines)
}

func appendLines(path string, lines []any) error {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	encoder := json.NewEncoder(file)
	for _, line := range lines {
		if err := encoder.Encode(line); err != nil {
			_ = file.Close()
			return err
		}
	}
	return file.Close()
}

// callBridge posts the call the way the real extension does and returns the text the model would
// read; a rejected request is reported as an error result naming the HTTP status.
func callBridge(id, name, arguments string) (string, bool, error) {
	if arguments == "" {
		arguments = "{}"
	}
	body, err := json.Marshal(BridgeCall{ID: id, Name: name, Arguments: json.RawMessage(arguments)})
	if err != nil {
		return "", false, err
	}
	request, err := http.NewRequest(http.MethodPost, os.Getenv("HOME_AGENT_TOOL_BRIDGE_URL"), bytes.NewReader(body))
	if err != nil {
		return "", false, err
	}
	request.Header.Set("Authorization", "Bearer "+os.Getenv("HOME_AGENT_TOOL_BRIDGE_TOKEN"))
	request.Header.Set("Content-Type", "application/json")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return "", false, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return fmt.Sprintf("rejected: %d", response.StatusCode), true, nil
	}
	var result BridgeResult
	if err := json.NewDecoder(response.Body).Decode(&result); err != nil {
		return "", false, err
	}
	return result.Text, result.IsError, nil
}

// checkSearch posts the query to the application's search check and returns what the model would
// read: synthetic results on "allow", otherwise the decision's text.
func checkSearch(query string) (string, error) {
	body, err := json.Marshal(struct {
		Query string `json:"query"`
	}{query})
	if err != nil {
		return "", err
	}
	request, err := http.NewRequest(http.MethodPost, os.Getenv("HOME_AGENT_SEARCH_CHECK_URL"), bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	request.Header.Set("Authorization", "Bearer "+os.Getenv("HOME_AGENT_TOOL_BRIDGE_TOKEN"))
	request.Header.Set("Content-Type", "application/json")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return "", err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return "", fmt.Errorf("search check rejected: %d", response.StatusCode)
	}
	var decision struct {
		Verdict string `json:"verdict"`
		Text    string `json:"text"`
	}
	if err := json.NewDecoder(response.Body).Decode(&decision); err != nil {
		return "", err
	}
	if decision.Verdict == "allow" {
		return "found: synthetic search answer", nil
	}
	return decision.Text, nil
}

func awaitAbort(commands *json.Decoder, timeout time.Duration) bool {
	received := make(chan bool, 1)
	go func() {
		for {
			var command struct {
				Type string `json:"type"`
			}
			if err := commands.Decode(&command); err != nil {
				received <- false
				return
			}
			if command.Type == "abort_retry" {
				received <- true
				return
			}
		}
	}()
	select {
	case value := <-received:
		return value
	case <-time.After(timeout):
		return false
	}
}
