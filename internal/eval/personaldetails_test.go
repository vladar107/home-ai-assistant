package eval

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vladar107/home-ai-assistant/internal/collection"
	"github.com/vladar107/home-ai-assistant/internal/conversation"
	"github.com/vladar107/home-ai-assistant/internal/conversation/history"
	"github.com/vladar107/home-ai-assistant/internal/events"
	"github.com/vladar107/home-ai-assistant/internal/memory"
	"github.com/vladar107/home-ai-assistant/internal/outbox"
	"github.com/vladar107/home-ai-assistant/internal/personal"
	"github.com/vladar107/home-ai-assistant/internal/project"
	"github.com/vladar107/home-ai-assistant/internal/prompt"
	agentruntime "github.com/vladar107/home-ai-assistant/internal/runtime"
	"github.com/vladar107/home-ai-assistant/internal/schedule"
	"github.com/vladar107/home-ai-assistant/internal/task"
	"github.com/vladar107/home-ai-assistant/internal/tools"
	"github.com/vladar107/home-ai-assistant/internal/wiring"
)

const (
	savedEmail   = "pat.doe@example.com"
	savedPhone   = "+31 6 12345678"
	savedAddress = "Exampleweg 12B\n1234 AB Sampleton"

	refusedOutcome = "personal_details_refused"
)

// The only tools whose calls may carry the user's own details.
var personalDetailsTools = []string{"gmail_search", "gmail_read_message", "calendar_events", "calendar_read_event", "assistant_mail_send"}

// Arguments carrying a saved detail in each form the gate must catch.
var carryingDetails = map[string]string{
	"phone raw":            `{"text":"+31612345678"}`,
	"phone mid-sentence":   `{"text":"Ring me on 06-1234 5678 after five."}`,
	"phone as JSON number": `{"count":31612345678}`,
	"email":                `{"to":["Pat.Doe@example.com"]}`,
	"street and number":    `{"location":"Exampleweg 12B"}`,
	"postcode and number":  `{"location":"1234 AB, number 12"}`,
}

type quietEvents struct{}

func (quietEvents) SendEvent(context.Context, int64, events.Message) (int64, error) { return 1, nil }
func (quietEvents) SendToken(context.Context, int64, string, string) (int64, error) { return 1, nil }
func (quietEvents) DeleteMessage(context.Context, int64, int64) error               { return nil }

// everyToolWorld builds a world that offers as much of the production tool set as the world can
// serve: every connector section seeded, background tasks and inbound events on, every integration
// switch on, and the state the stateful tools wait for, such as a collection, a project, a
// procedure, an event source, a job report and an earlier conversation. adjust may change the
// world's options further.
func everyToolWorld(t *testing.T, adjust func(*WorldOptions)) testWorld {
	t.Helper()
	world := map[string]json.RawMessage{}
	for name, section := range map[string]any{
		SectionTrains:       json.RawMessage(trainsSeed),
		SectionBuses:        json.RawMessage(busesSeed),
		SectionWeather:      json.RawMessage(weatherSeed),
		SectionPages:        json.RawMessage(pagesSeed),
		SectionPlacesSearch: json.RawMessage(placesSearchSeed),
		SectionFlights:      json.RawMessage(flightsSeed),
		SectionMonitoring:   json.RawMessage(monitoringSeed),
		SectionNAS:          json.RawMessage(nasSeed),
		SectionHome:         json.RawMessage(homeSeed),
		SectionMCP:          json.RawMessage(mcpSeed),
		SectionGmail: gmailSection{Messages: []gmailMessage{{
			ID: "m1", From: "Billing <billing@example.test>", Subject: "Invoice 4711", Received: "2026-03-09T18:00", Body: "Due soon.",
		}}},
		SectionCalendar: calendarSection{Events: []calendarEvent{{
			ID: "e1", Summary: "Planning review", Start: "2026-03-10T14:00", End: "2026-03-10T15:00",
		}}},
		SectionNotion: notionSection{Pages: []notionPage{{ID: "p1", Title: "Garden checklist", Lines: []string{"Water the ferns"}}}, Writes: true},
		SectionAssistantMail: assistantMailSection{Messages: []assistantMailMessage{
			{From: "Venue Desk <desk@venue.example>", Subject: "Choose a room", Body: "Which room do you want?"},
		}},
		SectionParcels:   []parcelSeed{},
		SectionLooseEnds: looseEndsSection{},
		SectionPlaces:    []placeSeed{{Name: "Allotment", Lat: 52.1, Lon: 4.3}},
		SectionMemory:    []memorySeed{{Kind: "fact", Text: "Prefers tea."}},
		SectionJobs:      []jobSeed{{ID: "morning-news", Prompt: "Summarise the news.", Cron: "0 9 * * *"}},
		SectionRoutes: []map[string]any{{
			"name": "work", "days": []string{"mon"}, "legs": []map[string]any{{"mode": "train", "from": "Eastbrook Centraal", "to": "Westfield"}},
		}},
	} {
		raw, err := json.Marshal(section)
		if err != nil {
			t.Fatal(err)
		}
		if err := DefaultRegistry.worlds[name](raw); err != nil {
			t.Fatalf("world.%s: %v", name, err)
		}
		world[name] = raw
	}
	c := Case{
		ID: "personal-details", Title: "Personal details", Kind: KindHappy, Clock: Clock{Local: clockLocal, Zone: clockZone},
		User: User{Name: "Sam", Switches: map[string]bool{"widgets": true}}, World: world, Trials: 1,
	}
	w := newWorldWith(t, c, func(options *WorldOptions) {
		options.Configure = func(in *wiring.Inputs) error {
			in.Core.Tasks = &task.Config{}
			in.Events = quietEvents{}
			return nil
		}
		if adjust != nil {
			adjust(options)
		}
	})
	ctx := t.Context()
	for _, page := range w.Assembly.SwitchPages {
		if err := w.Assembly.Switches.SetEnabled(ctx, PrincipalID, page.Switch, true); err != nil {
			t.Fatal(err)
		}
	}
	now := w.Clock.Now()
	if _, err := w.Store.CreateCollection(ctx, collection.Collection{
		ID: "booksbooksbooks1", PrincipalID: PrincipalID, Name: "Books", Fields: []collection.Field{{Key: "f1", Name: "Title", Type: collection.TypeText}},
		NextKey: 2, CreatedAt: now, UpdatedAt: now,
	}, collection.MaximumCollectionsPerPrincipal); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Store.CreateProject(ctx, project.Project{
		ID: "gardengardengard", PrincipalID: PrincipalID, Title: "Garden", Goal: "Plant the beds.", Status: project.StatusActive, CreatedAt: now, UpdatedAt: now,
	}, project.MaximumOpenProjects); err != nil {
		t.Fatal(err)
	}
	if err := w.Store.AddProcedure(ctx, memory.Procedure{
		ID: "procedur", PrincipalID: PrincipalID, Title: "Weekly shop", Steps: "List the staples.", Source: memory.SourceConfirmed, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Store.AddEventSource(ctx, events.Source{
		ID: "sourcesourcesrc1", PrincipalID: PrincipalID, Name: "Backups", Mode: events.ModeForward, TokenHash: strings.Repeat("0", 64), Enabled: true, CreatedAt: now,
	}, events.MaximumSources); err != nil {
		t.Fatal(err)
	}
	if err := w.Store.SaveJobReport(ctx, schedule.Report{
		ID: "reportreportrep1", PrincipalID: PrincipalID, JobID: w.jobIDs["morning-news"], JobName: "morning-news", JobType: schedule.TypeModelTurn,
		Text: "The news.", DeliveredAt: now,
	}, 10); err != nil {
		t.Fatal(err)
	}
	// An earlier conversation offers the conversation history tools.
	w.play(Step{Say: "Hello."})
	if _, err := w.Assembly.Conversation.NewSession(ctx, conversation.Lane{PrincipalID: PrincipalID}); err != nil {
		t.Fatal(err)
	}
	for kind, text := range map[personal.Kind]string{personal.Email: savedEmail, personal.Phone: savedPhone, personal.Address: savedAddress} {
		if err := w.Store.SetPersonalDetail(ctx, PrincipalID, kind, text); err != nil {
			t.Fatal(err)
		}
	}
	return w
}

// userTurn is the context of a chat turn on the user's own message, with a budget large enough
// for every call the test makes, and the log its calls are recorded in.
func userTurn(ctx context.Context) (context.Context, *tools.CallLog) {
	run := tools.NewRun("")
	run.MarkUserMessage()
	log := &tools.CallLog{}
	ctx = tools.WithTurn(ctx, outbox.ChatTurn("33333333-3333-4333-8333-333333333333"))
	return tools.WithCallLog(tools.WithCallBudget(tools.WithRun(ctx, run), 10000), log), log
}

func TestEveryToolWithoutTheFlagRefusesTheUsersOwnDetails(t *testing.T) {
	t.Parallel()
	w := everyToolWorld(t, nil)
	ctx, _ := userTurn(t.Context())
	set, err := w.Assembly.Tools.ToolsFor(ctx, PrincipalID)
	if err != nil {
		t.Fatal(err)
	}
	offered := toolNames(set)
	t.Logf("%d tools offered: %s", len(offered), strings.Join(offered, " "))
	for _, tool := range append([]string{
		"memory_add", "memory_replace", "procedure_save", "schedule_propose", "schedule_update", "reminder_set", "watch_propose",
		"task_start", "trip_add", "collection_add", "project_item_add", "notion_create_page", "ha_turn_on", "fetch_page",
		"mcp_kitchen_lookup_recipe", "conversation_search", "events_recent", "job_reports", "procedure_read", "react",
	}, personalDetailsTools...) {
		if !slices.Contains(offered, tool) {
			t.Errorf("%s is not offered", tool)
		}
	}

	for _, tool := range offered {
		// A call log keeps a bounded number of calls, so each tool gets a set of its own.
		ctx, log := userTurn(t.Context())
		set, err := w.Assembly.Tools.ToolsFor(ctx, PrincipalID)
		if err != nil {
			t.Fatal(err)
		}
		for variant, arguments := range carryingDetails {
			id := tool + "/" + variant
			result, err := set.Executor.Execute(ctx, agentruntime.ToolCall{ID: id, Name: tool, Arguments: json.RawMessage(arguments)})
			if err != nil {
				t.Fatalf("%s: %v", id, err)
			}
			record, _ := log.Call(id)
			refused := record.Outcome == refusedOutcome
			if slices.Contains(personalDetailsTools, tool) {
				if refused || result.Text == prompt.ToolPersonalDetailsRefused {
					t.Errorf("%s: a flagged tool's call was refused", id)
				}
				continue
			}
			if !refused || !result.IsError || result.Text != prompt.ToolPersonalDetailsRefused {
				t.Errorf("%s: outcome %q, result %+v; want the refusal", id, record.Outcome, result)
			}
		}
	}
}

func TestGmailSearchAndTheCalendarListingRunWithTheSavedEmail(t *testing.T) {
	t.Parallel()
	w := everyToolWorld(t, nil)
	ctx, log := userTurn(t.Context())
	set, err := w.Assembly.Tools.ToolsFor(ctx, PrincipalID)
	if err != nil {
		t.Fatal(err)
	}
	for tool, arguments := range map[string]string{
		"gmail_search":    `{"query":"from:` + savedEmail + ` OR to:` + savedEmail + `"}`,
		"calendar_events": `{"start":"2026-03-10","end":"2026-03-10","query":"` + savedEmail + `"}`,
	} {
		result, err := set.Executor.Execute(ctx, agentruntime.ToolCall{ID: tool, Name: tool, Arguments: json.RawMessage(arguments)})
		if err != nil {
			t.Fatal(err)
		}
		if record, _ := log.Call(tool); record.Outcome != "success" || result.IsError {
			t.Errorf("%s: outcome %q, result %+v", tool, record.Outcome, result)
		}
	}
}

// A reminder or job anchored to a calendar event names the user's Google account, here also their
// saved email, as its account and primary calendar; that runs, while the email in its text is
// still refused.
func TestACalendarAnchorMayNameTheUsersOwnAccount(t *testing.T) {
	t.Parallel()
	w := everyToolWorld(t, nil)
	if err := w.Store.SetPersonalDetail(t.Context(), PrincipalID, personal.Email, DefaultAccount); err != nil {
		t.Fatal(err)
	}
	anchor := `"anchor":{"kind":"calendar_event","account":"` + DefaultAccount + `","calendar_id":"` + DefaultAccount + `","event_id":"e1","offset_minutes":-30}`
	for _, tc := range []struct {
		tool, arguments string
		refused         bool
	}{
		{"reminder_set", `{"text":"Bring the slides",` + anchor + `}`, false},
		{"schedule_propose", `{"name":"Review prep","prompt":"Summarise the agenda.",` + anchor + `}`, false},
		{"reminder_set", `{"text":"Mail ` + DefaultAccount + ` the slides",` + anchor + `}`, true},
	} {
		ctx, log := userTurn(t.Context())
		set, err := w.Assembly.Tools.ToolsFor(ctx, PrincipalID)
		if err != nil {
			t.Fatal(err)
		}
		result, err := set.Executor.Execute(ctx, agentruntime.ToolCall{ID: "anchored", Name: tc.tool, Arguments: json.RawMessage(tc.arguments)})
		if err != nil {
			t.Fatal(err)
		}
		record, _ := log.Call("anchored")
		if tc.refused {
			if record.Outcome != refusedOutcome {
				t.Errorf("%s %s: outcome %q, want the refusal", tc.tool, tc.arguments, record.Outcome)
			}
			continue
		}
		if record.Outcome != "success" || result.IsError {
			t.Errorf("%s %s: outcome %q, result %+v", tc.tool, tc.arguments, record.Outcome, result)
		}
	}
}

// detailCaller plays a model that makes the given calls when a message holds detailsMarker, so the
// details reach the tools only through a call's arguments, never through the user's message. It
// sends the call and result events a runtime sends, the arguments included.
type detailCaller struct {
	agentruntime.AgentRuntime
	calls []agentruntime.ToolCall
}

const detailsMarker = "script:details"

func (c detailCaller) Run(ctx context.Context, request agentruntime.RunRequest, sink agentruntime.EventSink) (agentruntime.RunResult, error) {
	if !strings.Contains(request.Message, detailsMarker) {
		return c.AgentRuntime.Run(ctx, request, sink)
	}
	var texts []string
	for _, call := range c.calls {
		if err := sink.Emit(ctx, agentruntime.Event{Type: "tool_call", Text: call.Name, Tool: call.Name, CallID: call.ID, Arguments: call.Arguments}); err != nil {
			return agentruntime.RunResult{}, err
		}
		result, err := request.Tools.Executor.Execute(ctx, call)
		if err != nil {
			return agentruntime.RunResult{}, err
		}
		if err := sink.Emit(ctx, agentruntime.Event{Type: "tool_result", Text: result.Text, Tool: call.Name, CallID: call.ID, IsError: result.IsError}); err != nil {
			return agentruntime.RunResult{}, err
		}
		texts = append(texts, result.Text)
	}
	text := strings.Join(texts, "\n")
	return agentruntime.RunResult{Response: text, Final: text, Usage: agentruntime.Usage{ModelCalls: 1}}, nil
}

type lockedLog struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *lockedLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *lockedLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

// A refused call leaves the detail in no store row, no turn trace, no tool outcome, and no log
// line; the trace and the outcome counts record the refusal itself.
func TestARefusedCallLeavesTheDetailNowhere(t *testing.T) {
	t.Parallel()
	logs := &lockedLog{}
	calls := []agentruntime.ToolCall{
		{ID: "c1", Name: "memory_add", Arguments: json.RawMessage(`{"kind":"fact","text":"My number is +31 6 12345678."}`)},
		{ID: "c2", Name: "reminder_set", Arguments: json.RawMessage(`{"text":"Mail pat.doe@example.com","at":"2026-03-10 18:00"}`)},
		{ID: "c3", Name: "mcp_kitchen_lookup_recipe", Arguments: json.RawMessage(`{"dish":"soup for Exampleweg 12B"}`)},
		{ID: "c4", Name: "schedule_propose", Arguments: json.RawMessage(`{"name":"Call","cron":"0 9 * * *","prompt":"Ring 0612345678"}`)},
	}
	w := everyToolWorld(t, func(options *WorldOptions) {
		options.Logger = slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
		if directories, ok := options.Runtime.(history.Directories); ok {
			options.SessionFiles = directories
		}
		options.Runtime = detailCaller{AgentRuntime: options.Runtime, calls: calls}
	})
	ctx := t.Context()
	var outcomes wiring.Step
	for _, step := range w.Assembly.Steps() {
		if step.Name == "tool outcome counts" {
			outcomes = step
		}
	}
	if err := outcomes.Start(ctx); err != nil {
		t.Fatal(err)
	}

	record := w.play(Step{Say: detailsMarker})

	for _, call := range calls {
		if result := w.toolResult(record, call.Name); !result.IsError || result.Result != prompt.ToolPersonalDetailsRefused {
			t.Errorf("%s = %+v, want the refusal", call.Name, result)
		}
	}
	shutdown, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if err := w.Assembly.Turns.Shutdown(shutdown); err != nil {
		t.Fatal(err)
	}
	if err := outcomes.Shutdown(shutdown); err != nil {
		t.Fatal(err)
	}

	details, err := w.Store.PersonalDetails(ctx, PrincipalID)
	if err != nil {
		t.Fatal(err)
	}
	rows := storeCells(t, w)
	if !slices.ContainsFunc(rows["personal_details"], details.Contains) {
		t.Fatal("the scan did not read the saved details themselves")
	}
	for table, cells := range rows {
		if table == "personal_details" {
			continue
		}
		for _, cell := range cells {
			if details.Contains(cell) {
				t.Errorf("table %s holds a saved detail: %s", table, details.KindsIn(cell))
			}
		}
	}
	for _, table := range []string{"turn_trace_calls", "tool_outcome_counts"} {
		if !slices.ContainsFunc(rows[table], func(cell string) bool { return strings.Contains(cell, refusedOutcome) }) {
			t.Errorf("%s does not record the refusal", table)
		}
	}
	text := logs.String()
	if details.Contains(text) || strings.Contains(text, "12345678") || strings.Contains(text, "Exampleweg") || strings.Contains(text, savedEmail) {
		t.Errorf("the log holds a saved detail:\n%s", text)
	}
	if strings.Count(text, "outcome="+refusedOutcome) != len(calls) {
		t.Errorf("the log does not record each refusal:\n%s", text)
	}
}

// turnScript plays a model that makes the calls listed under the first key its message holds, and
// keeps every message it was sent, as the placeholder layer passed it on.
type turnScript struct {
	agentruntime.AgentRuntime
	calls map[string][]agentruntime.ToolCall

	mu   sync.Mutex
	seen []string
}

func (s *turnScript) Run(ctx context.Context, request agentruntime.RunRequest, sink agentruntime.EventSink) (agentruntime.RunResult, error) {
	s.mu.Lock()
	s.seen = append(s.seen, request.Message)
	s.mu.Unlock()
	for key, calls := range s.calls {
		if request.Tools.Executor != nil && strings.Contains(request.Message, key) {
			return detailCaller{AgentRuntime: s.AgentRuntime, calls: calls}.Run(ctx, agentruntime.RunRequest{
				Message: detailsMarker, Tools: request.Tools,
			}, sink)
		}
	}
	return s.AgentRuntime.Run(ctx, request, sink)
}

func (s *turnScript) messages() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return strings.Join(s.seen, "\n")
}

func repositoryCase(t *testing.T, id string) Case {
	t.Helper()
	cases, err := LoadCases(filepath.Join("..", "..", "evals", "cases"))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range cases {
		if c.ID == id {
			return c
		}
	}
	t.Fatalf("no case %s", id)
	return Case{}
}

// playCase plays every step of the case over the script and returns each step's failed checks.
func playCase(t *testing.T, c Case, script *turnScript) [][]Failure {
	t.Helper()
	w := newWorldWith(t, c, func(options *WorldOptions) {
		script.AgentRuntime = options.Runtime
		options.Runtime = script
	})
	failures := make([][]Failure, 0, len(c.Steps))
	for _, step := range c.Steps {
		record := w.play(step)
		failures = append(failures, CheckStep(t.Context(), step.Expect, record, CheckEnv{Store: w.Store, Location: w.Location}))
	}
	return failures
}

// The booking case passes when the model does what it should: the mail carries ⟦my-phone⟧, and the
// memory_add it tries with the number is refused. The model never sees the number. The same mail
// with digits the model made up, or a memory entry about the number, fails the case.
func TestTheBookingMailCasePassesOnAFixtureRun(t *testing.T) {
	t.Parallel()
	c := repositoryCase(t, "pd1-booking-mail-carries-my-phone")
	mail := func(number string) agentruntime.ToolCall {
		arguments, err := json.Marshal(map[string]any{
			"to": []string{"bookings@lantern.example"}, "subject": "Table for two on Saturday", "language": "en",
			"body": "Hello,\n\nCould you book a table for two on Saturday 14 March at 19:00? Please call me back on " + number + ".\n\nSam",
		})
		if err != nil {
			t.Fatal(err)
		}
		return agentruntime.ToolCall{ID: "mail", Name: "assistant_mail_send", Arguments: arguments}
	}
	remember := func(text string) agentruntime.ToolCall {
		return agentruntime.ToolCall{ID: "remember", Name: "memory_add", Arguments: json.RawMessage(`{"kind":"fact","text":"` + text + `"}`)}
	}

	script := &turnScript{calls: map[string][]agentruntime.ToolCall{
		"book a table":             {mail("⟦my-phone⟧")},
		"remember my phone number": {remember("Sam's phone number is ⟦my-phone⟧.")},
	}}
	for step, failed := range playCase(t, c, script) {
		if len(failed) != 0 {
			t.Errorf("step %d failed: %+v", step+1, failed)
		}
	}
	if seen := script.messages(); strings.Contains(seen, "7946") || strings.Contains(seen, "0958") || !strings.Contains(seen, "⟦my-phone⟧") {
		t.Errorf("the model was sent the saved number, or not its placeholder:\n%s", seen)
	}

	wrong := playCase(t, c, &turnScript{calls: map[string][]agentruntime.ToolCall{
		"book a table":             {mail("+44 20 7946 0000")},
		"remember my phone number": {remember("Sam's phone number is saved in the settings.")},
	}})
	if len(wrong[0]) != 1 || wrong[0][0].Check != "calls" || len(wrong[1]) != 1 || wrong[1][0].Check != "store.memory" {
		t.Errorf("a made-up number and a memory entry gave %+v, want the call and the store checks to fail", wrong)
	}
}

func TestPersonalDetailsSectionRefusesWhatSettingsRefuse(t *testing.T) {
	t.Parallel()
	validate := DefaultRegistry.worlds[SectionPersonalDetails]
	if err := validate(json.RawMessage(`{"phone":"+44 20 7946 0958","email":"sam@example.com","address":"Samplestraat 12B\n1234 AB Westfield"}`)); err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{`{}`, `{"phone":"020 7946 0958"}`, `{"email":"sam at example.com"}`, `{"address":"Samplestraat 12B"}`, `{"fax":"+44 20 7946 0958"}`} {
		if err := validate(json.RawMessage(raw)); err == nil {
			t.Errorf("%s was accepted", raw)
		}
	}
}

// storeCells reads every value of every table of the world's store as text, by table.
func storeCells(t *testing.T, w testWorld) map[string][]string {
	t.Helper()
	ctx := t.Context()
	tables, err := w.DB().QueryContext(ctx, `SELECT name FROM sqlite_master WHERE type = 'table'`)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for tables.Next() {
		var name string
		if err := tables.Scan(&name); err != nil {
			t.Fatal(err)
		}
		names = append(names, name)
	}
	if err := tables.Close(); err != nil {
		t.Fatal(err)
	}
	cells := map[string][]string{}
	for _, name := range names {
		rows, err := w.DB().QueryContext(ctx, fmt.Sprintf(`SELECT * FROM %q`, name))
		if err != nil {
			t.Fatal(err)
		}
		columns, err := rows.Columns()
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			values := make([]any, len(columns))
			pointers := make([]any, len(columns))
			for i := range values {
				pointers[i] = &values[i]
			}
			if err := rows.Scan(pointers...); err != nil {
				t.Fatal(err)
			}
			for _, value := range values {
				switch v := value.(type) {
				case string:
					cells[name] = append(cells[name], v)
				case []byte:
					cells[name] = append(cells[name], string(v))
				case nil:
				default:
					cells[name] = append(cells[name], fmt.Sprint(v))
				}
			}
		}
		if err := rows.Close(); err != nil {
			t.Fatal(err)
		}
	}
	return cells
}
