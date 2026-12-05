package telegram

import (
	"bytes"
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/vladar107/home-ai-assistant/internal/approval"
	"github.com/vladar107/home-ai-assistant/internal/attachment"
	"github.com/vladar107/home-ai-assistant/internal/chatgpt"
	"github.com/vladar107/home-ai-assistant/internal/config"
	"github.com/vladar107/home-ai-assistant/internal/connection"
	"github.com/vladar107/home-ai-assistant/internal/connectors/bus"
	"github.com/vladar107/home-ai-assistant/internal/connectors/calendar"
	"github.com/vladar107/home-ai-assistant/internal/connectors/flights"
	"github.com/vladar107/home-ai-assistant/internal/connectors/gmail"
	"github.com/vladar107/home-ai-assistant/internal/connectors/google"
	"github.com/vladar107/home-ai-assistant/internal/connectors/grafana"
	"github.com/vladar107/home-ai-assistant/internal/connectors/homeassistant"
	"github.com/vladar107/home-ai-assistant/internal/connectors/mcp"
	"github.com/vladar107/home-ai-assistant/internal/connectors/nas"
	"github.com/vladar107/home-ai-assistant/internal/connectors/notion"
	"github.com/vladar107/home-ai-assistant/internal/connectors/ns"
	"github.com/vladar107/home-ai-assistant/internal/connectors/places"
	"github.com/vladar107/home-ai-assistant/internal/connectors/web"
	"github.com/vladar107/home-ai-assistant/internal/conversation"
	"github.com/vladar107/home-ai-assistant/internal/conversation/history"
	"github.com/vladar107/home-ai-assistant/internal/dutchphrase"
	"github.com/vladar107/home-ai-assistant/internal/events"
	"github.com/vladar107/home-ai-assistant/internal/identity"
	"github.com/vladar107/home-ai-assistant/internal/integration"
	"github.com/vladar107/home-ai-assistant/internal/judgment"
	"github.com/vladar107/home-ai-assistant/internal/locale/localetest"
	"github.com/vladar107/home-ai-assistant/internal/location"
	"github.com/vladar107/home-ai-assistant/internal/looseend"
	"github.com/vladar107/home-ai-assistant/internal/memory"
	"github.com/vladar107/home-ai-assistant/internal/module"
	"github.com/vladar107/home-ai-assistant/internal/netguard"
	"github.com/vladar107/home-ai-assistant/internal/observability"
	"github.com/vladar107/home-ai-assistant/internal/outbox"
	"github.com/vladar107/home-ai-assistant/internal/parcel"
	"github.com/vladar107/home-ai-assistant/internal/project"
	"github.com/vladar107/home-ai-assistant/internal/routes"
	agentruntime "github.com/vladar107/home-ai-assistant/internal/runtime"
	"github.com/vladar107/home-ai-assistant/internal/schedule"
	"github.com/vladar107/home-ai-assistant/internal/searchcheck"
	"github.com/vladar107/home-ai-assistant/internal/store/sqlite"
	"github.com/vladar107/home-ai-assistant/internal/task"
	"github.com/vladar107/home-ai-assistant/internal/testutil"
	"github.com/vladar107/home-ai-assistant/internal/testutil/calendarsim"
	"github.com/vladar107/home-ai-assistant/internal/testutil/chatgptsim"
	"github.com/vladar107/home-ai-assistant/internal/testutil/codexauth"
	"github.com/vladar107/home-ai-assistant/internal/testutil/googlesim"
	"github.com/vladar107/home-ai-assistant/internal/testutil/notionsim"
	"github.com/vladar107/home-ai-assistant/internal/testutil/placessim"
	"github.com/vladar107/home-ai-assistant/internal/tools"
	"github.com/vladar107/home-ai-assistant/internal/trip"
	"github.com/vladar107/home-ai-assistant/internal/turn"
	"github.com/vladar107/home-ai-assistant/internal/turnstate"
	"github.com/vladar107/home-ai-assistant/internal/watch"
	"github.com/vladar107/home-ai-assistant/internal/wiring"
)

// integrationTimeout bounds a whole test, not one exchange, and the longest tests here run more
// than a dozen sequential round-trips. It is only an upper bound, so a generous value costs a
// passing run nothing and keeps a loaded CI runner from failing at whatever step crosses it.
const integrationTimeout = 60 * time.Second

const (
	recoverySessionID        = "11111111-1111-4111-8111-111111111111"
	recoveryRuntimeSessionID = "22222222-2222-4222-8222-222222222222"
	recoveryRequestID        = "33333333-3333-4333-8333-333333333333"
)

type runtimeCall struct {
	request agentruntime.RunRequest
	ctx     context.Context
	sink    agentruntime.EventSink
	answer  chan agentruntime.RunResult
}

type controlledRuntime struct{ calls chan runtimeCall }

func newControlledRuntime() *controlledRuntime {
	return &controlledRuntime{calls: make(chan runtimeCall, 20)}
}

func (r *controlledRuntime) Run(ctx context.Context, request agentruntime.RunRequest, sink agentruntime.EventSink) (agentruntime.RunResult, error) {
	call := runtimeCall{request: request, ctx: ctx, sink: sink, answer: make(chan agentruntime.RunResult, 1)}
	r.calls <- call
	select {
	case result := <-call.answer:
		return result, nil
	case <-ctx.Done():
		return agentruntime.RunResult{Response: "late answer after cancellation"}, nil
	}
}

type sentMessage struct {
	chatID    int64
	replyTo   int64
	text      string
	parseMode string
	keyboard  InlineKeyboard
	status    int
	// gated is whether the test held back Telegram's answer to it.
	gated     bool
	messageID int64
	// threadID is the tab the message was sent to, or zero for the main view.
	threadID int64
	// preview is the link preview options the message was sent with.
	preview string
	// silent is whether the message was sent without a notification.
	silent bool
}

type sentDocument struct {
	chatID   int64
	name     string
	data     []byte
	threadID int64
}

type editedMessage struct {
	chatID    int64
	messageID int64
	text      string
	keyboard  InlineKeyboard
}

type callbackAnswer struct {
	id   string
	text string
}

type deletedMessage struct {
	chatID    int64
	messageID int64
}

type commandRegistration struct {
	commands []BotCommand
	scope    []string
	deleted  bool
}

type lockedBuffer struct {
	mu     sync.Mutex
	buffer bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buffer.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buffer.String()
}

// harnessOptions configure the application a test runs, as the operator's settings do: each names
// a connector or optional feature to add, against its simulator, or a timing or clock to replace.
// Everything production always runs, such as memory, trips, routes, and reactions,
// runs in every test, and so does the conversation history with a runtime that keeps session files.
type harnessOptions struct {
	// telemetry replaces the services' no-op telemetry, for tests that read their metrics; nil records nothing.
	telemetry *observability.Telemetry
	// chatGPT is the backend for voice transcription and pictures; nil gives an idle one.
	chatGPT             *chatgptsim.Simulator
	profilesDir         string
	codeTimeout         time.Duration
	providers           []tools.Provider
	notion              *notionsim.Simulator
	notionChatConnect   bool
	notionIntakeTimeout time.Duration
	approvalSweep       time.Duration
	nasRoots            []nas.PrincipalRoots
	// schedules runs the scheduler, the watches, the routes, and the trips on the given clock, and
	// ticks the scheduler quickly.
	schedules *testClock
	google    *googlesim.Simulator
	// calendar serves the Calendar API for the google simulator's tokens.
	calendar *calendarsim.Simulator
	// web adds the web connector and its settings section, as HOME_AGENT_WEB_ENABLED does.
	web bool
	// ns adds the NS connector against the given gateway, as an operator key does.
	ns string
	// flights adds the flight status connector against the given AeroDataBox address, as an
	// operator key does; its limiter does not wait.
	flights string
	// parcels adds Parcels as the application wires it: the cards, the loop, the tools, and the
	// settings page, with parcelSources assigning Home Assistant entries to principals.
	parcels bool
	// buildError, when set, receives the error of building the assembly instead of failing the test.
	buildError    *error
	parcelSources map[string][]string
	// homeAssistant adds the Home Assistant connector against the given URL, as an operator token does.
	homeAssistant string
	// grafana adds the Grafana connector against the given URL for alice alone, as an operator token does.
	grafana string
	// bus adds the bus connector against the given base URL, as HOME_AGENT_BUS_ENABLED does, with
	// busContact as the operator's Transitous contact.
	bus        string
	busContact string
	// cards adds the stage_card test tool that stages a card for the turn's reply.
	cards       bool
	turnTimeout time.Duration
	// deliveryRetry replaces the wait before a failed delivery is retried, for the tests that wait
	// for a retry.
	deliveryRetry time.Duration
	// location is the household's time zone, Europe/Amsterdam without it, and turns on the
	// current-time line, read from clock when one is given.
	location *time.Location
	clock    *testClock
	// locations enables shared locations on the clock, naming every place locationName.
	locations    bool
	locationName string
	pinTTL       time.Duration
	// places serves the map search and the reverse geocoding in place of locationName.
	places *placessim.Server
	// tasks adds background tasks with this configuration, as HOME_AGENT_TASKS_ENABLED does.
	tasks *task.Config
	// watches adds the watch service, on the schedules clock, checking departures with this
	// evaluator; tests run its cycles themselves.
	watches watch.Evaluator
	// agentWatches checks agent watches in place of a model turn, when watches is set.
	agentWatches watch.Evaluator
	// recent keeps each chat turn's message and plain reply for the guards, as a TypeSafe key does.
	recent *turnstate.Registry
	// typingInterval, draftDelay, and draftInterval replace the turn indicator's timings.
	typingInterval, draftDelay, draftInterval time.Duration
	// topics turns the bot's tabs on, as BotFather's switch does.
	topics bool
	// typeSafe configures a TypeSafe key, which nothing in the test calls.
	typeSafe bool
	// events adds inbound events and their settings page, with eventBodyTimeout bounding a posted
	// body's read and eventAssessTimeout an assessment turn when they are set.
	events                               bool
	eventBodyTimeout, eventAssessTimeout time.Duration
	// mcp is the operator's MCP catalog, as HOME_AGENT_MCP_SERVERS_FILE lists it; its servers point
	// at simulators.
	mcp []config.MCPServer
	// mcpNetwork is the base of every MCP OAuth guard, reaching the simulators; mcpRedirect is
	// HOME_AGENT_MCP_OAUTH_REDIRECT_URL; and mcpNow replaces the connector's clock.
	mcpNetwork  netguard.Options
	mcpRedirect string
	mcpNow      func() time.Time
	// debugLogs captures the logs at every level.
	debugLogs bool
	// stateDir holds the SQLite database and the data directory, so a second harness on the same
	// directory plays the application after a restart; empty uses fresh temporary directories.
	stateDir string
	// languages adds the Language page to /settings and gives each chat a slash menu in its user's
	// language, as the application does.
	languages bool
	// conversationLanguage starts each chat turn's message with the line naming its conversation's
	// language, as the application does; without it tests compare the message the user sent.
	conversationLanguage bool
	// deps changes the Telegram service's dependencies before it is built, for a feature the
	// application assembles outside the assembly.
	deps func(h *conversationHarness, deps *Dependencies)
	// assistantMail adds the assistant's own mailbox against the simulator, authorized with
	// assistantMailToken, with alice's address tagged a1 and bob without one.
	assistantMail      *googlesim.Simulator
	assistantMailToken string
	// placeholders hides personal values from the model, as HOME_AGENT_PLACEHOLDERS does.
	placeholders bool
	// looseEndScanner is the scan the Loose ends job runs after its nudges.
	looseEndScanner looseend.Scanner
}

// testFile is one attachment the Telegram simulator will hand out through getFile.
type testFile struct {
	path   string
	data   []byte
	status int
}

type conversationHarness struct {
	t              *testing.T
	ctx            context.Context
	store          *sqlite.Store
	db             *sql.DB
	client         *Client
	service        *Service
	conversation   *conversation.Service
	engine         *turn.Engine
	attachments    *attachment.Service
	attachmentsDir string
	files          map[string]testFile
	connections    *connection.Service
	notion         *notion.Service
	nas            *nas.Service
	google         *google.Service
	web            *web.Service
	ns             *ns.Service
	homeAssistant  *homeassistant.Service
	grafana        *grafana.Service
	bus            *bus.Service
	mcp            *mcp.Service
	mcpCatalog     []config.MCPServer
	languages      bool
	extraDeps      func(h *conversationHarness, deps *Dependencies)
	switches       *integration.Switches
	locations      *location.Service
	memory         *memory.Service
	events         *events.Service
	searches       *searchcheck.Service
	approvals      *approval.Service
	scheduler      *schedule.Service
	tasks          *task.Service
	watches        *watch.Service
	routes         *routes.Service
	trips          *trip.Service
	assembly       *wiring.Assembly
	tabSet         *Tabs
	tripNotifier   *TripNotifier
	auth           *codexauth.Simulator
	profilesDir    string
	credentialsDir string
	sent           []string
	updates        chan []Update
	messages       chan sentMessage
	documents      chan sentDocument
	photos         chan sentPhoto
	outbox         *outbox.Box
	outboxDir      string
	photoStatuses  []int
	photoReason    string
	edits          chan editedMessage
	deletes        chan deletedMessage
	answers        chan callbackAnswer
	offsets        chan int64
	registrations  chan commandRegistration
	turns          chan turnOutcome
	logs           *lockedBuffer
	mu             sync.Mutex
	sentCount      int64
	sendStatuses   []int
	sendReason     string
	sendGate       <-chan struct{}
	commandStatus  int
	editStatus     int
	editReason     string
	deleteStatus   int
	drafts         []draftRequest
	chatActions    []time.Time
	actionStatus   int
	draftStatus    int
	// indicatorFailures counts the typing and draft failures the conversation reported, by method.
	indicatorFailures map[string]int
	reactions         []setReaction
	// reactionCounts counts the reactions the react tool reported to telemetry, by emoji.
	reactionCounts map[string]int
	// feedbackCounts counts the user reactions and reconsider outcomes the conversation reported,
	// and the reply conversions the react tool reported.
	feedbackCounts map[string]int
	// tabs simulates the chat's tabs while topics are on.
	tabs tabSimulator
	// widgets simulates the widget messages the bot sent and the methods that act on them.
	widgets widgetSimulator
	// retryGate, when set, holds every send or photo that succeeds after a failed one until it is
	// closed, so that a test can read what the failure left before the retry changes it.
	retryGate <-chan struct{}
	failed    bool
	// namedTabs are the methods of the requests that named a tab, in the order they came.
	namedTabs []string
	// getMeStatus fails getMe when set, getMeGate holds its answer until it is closed, and
	// getMeCalls counts the getMe requests.
	getMeStatus int
	getMeGate   <-chan struct{}
	getMeCalls  int
	// profile holds the bot's name and descriptions by method field and language code, profileCalls
	// records every profile request as "method|language", and setNameStatus fails setMyName when set.
	profile       map[string]string
	profileCalls  []string
	setNameStatus int
}

type setReaction struct {
	chatID, messageID int64
	emoji             string
}

type draftRequest struct {
	chatID, draftID int64
	text            string
	canStop         bool
}

type turnOutcome struct{ outcome, errorKind string }

// integrationTelemetry records nothing but what the tests read: turn outcomes, failed turn
// indicators, reactions, and reply feedback.
type integrationTelemetry struct {
	*observability.Telemetry
	h *conversationHarness
}

func (i *integrationTelemetry) StartConversationTurn(ctx context.Context, _, _ string) (context.Context, func(string, string)) {
	return ctx, func(outcome, errorKind string) {
		select {
		case i.h.turns <- turnOutcome{outcome: outcome, errorKind: errorKind}:
		default:
		}
	}
}

func (i *integrationTelemetry) RecordTurnIndicatorFailure(_ context.Context, _, method string) {
	i.h.recordIndicatorFailure(method)
}

func (i *integrationTelemetry) RecordReplyFeedback(_ context.Context, _, class string) {
	i.h.recordFeedback("class:" + class)
}

func (i *integrationTelemetry) RecordReconsider(_ context.Context, _, outcome string) {
	i.h.recordFeedback("reconsider:" + outcome)
}

func (i *integrationTelemetry) RecordReaction(_ context.Context, _, emoji string) {
	i.h.mu.Lock()
	defer i.h.mu.Unlock()
	i.h.reactionCounts[emoji]++
}

func (i *integrationTelemetry) RecordReactionConversion(_ context.Context, _, outcome string) {
	i.h.recordFeedback("converted:" + outcome)
}

func newConversationHarness(t *testing.T, runtime agentruntime.AgentRuntime) *conversationHarness {
	t.Helper()
	return newConversationHarnessWithOptions(t, runtime, harnessOptions{})
}

func newConversationHarnessWithOptions(t *testing.T, runtime agentruntime.AgentRuntime, options harnessOptions) *conversationHarness {
	t.Helper()
	h := &conversationHarness{
		t: t, updates: make(chan []Update, 20), messages: make(chan sentMessage, 100), documents: make(chan sentDocument, 20), photos: make(chan sentPhoto, 20), edits: make(chan editedMessage, 100),
		answers: make(chan callbackAnswer, 100), deletes: make(chan deletedMessage, 100), offsets: make(chan int64, 100), registrations: make(chan commandRegistration, 10),
		turns: make(chan turnOutcome, 20), logs: &lockedBuffer{}, files: make(map[string]testFile), indicatorFailures: make(map[string]int),
		reactionCounts: make(map[string]int), feedbackCounts: make(map[string]int), tabs: newTabSimulator(options.topics),
		widgets: newWidgetSimulator(), languages: options.languages, extraDeps: options.deps,
	}
	server := httptest.NewServer(http.HandlerFunc(h.serveHTTP))
	t.Cleanup(server.Close)
	stateDir := cmp.Or(options.stateDir, t.TempDir())
	path := filepath.Join(stateDir, "state", "assistant.sqlite")
	h.store = testutil.OpenStore(t, path)
	var err error
	t.Cleanup(func() {
		if err := h.store.Close(); err != nil {
			t.Error(err)
		}
	})
	ctx, cancel := context.WithTimeout(context.Background(), integrationTimeout)
	t.Cleanup(cancel)
	h.ctx = ctx
	h.db = testutil.OpenDB(t, path)
	principals := []identity.ConfiguredPrincipal{
		{ID: "alice", DisplayName: "Alice", TelegramUserID: 101},
		{ID: "bob", DisplayName: "Bob", TelegramUserID: 202},
	}
	identities, err := identity.NewService(h.store, principals)
	if err != nil {
		t.Fatal(err)
	}
	if err := identities.Bootstrap(ctx); err != nil {
		t.Fatal(err)
	}
	h.client, err = NewClient(ClientConfig{BaseURL: server.URL, Token: "999:test-token", PollTimeout: time.Second, HTTPClient: server.Client()})
	if err != nil {
		t.Fatal(err)
	}
	logOptions := &slog.HandlerOptions{}
	if options.debugLogs {
		logOptions.Level = slog.LevelDebug
	}
	logger := slog.New(slog.NewTextHandler(h.logs, logOptions))
	h.profilesDir = cmp.Or(options.profilesDir, filepath.Join(t.TempDir(), "profiles"))
	h.auth = codexauth.New(t)
	h.auth.SetInterval(0)
	dataDir := filepath.Join(stateDir, "data")
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	h.attachmentsDir = filepath.Join(dataDir, "attachments")
	h.credentialsDir = filepath.Join(dataDir, "integrations")
	h.outboxDir = filepath.Join(dataDir, "outbox")
	in := h.wiringInputs(t, runtime, options, logger, principals)
	asm, err := wiring.Build(ctx, in)
	if err != nil {
		if options.buildError != nil {
			*options.buildError = err
			return h
		}
		t.Fatal(err)
	}
	h.assembly = asm
	h.switches, h.connections, h.attachments, h.outbox = asm.Switches, asm.Connections, asm.Attachments, asm.Outbox
	h.conversation, h.engine, h.approvals, h.searches, h.scheduler, h.tasks, h.watches = asm.Conversation, asm.Turns, asm.Approvals, asm.SearchChecks, asm.Scheduler, asm.Tasks, asm.Watches
	h.notion, h.nas, h.google, h.web, h.ns, h.homeAssistant, h.grafana, h.bus = asm.Notion, asm.NAS, asm.Google, asm.Web, asm.NS, asm.HomeAssistant, asm.Grafana, asm.Bus
	h.routes, h.locations, h.memory, h.trips, h.events = asm.Routes, asm.Locations, asm.Memory, asm.Trips, asm.Events
	h.mcp, h.mcpCatalog = asm.MCP, options.mcp
	h.service = h.telegramService(identities, logger)
	t.Cleanup(h.stop)
	return h
}

// wiringInputs is the application's configuration as each test sets it: every connector the
// options name, against its simulator, and the clocks and timings the options replace.
func (h *conversationHarness) wiringInputs(t *testing.T, runtime agentruntime.AgentRuntime, options harnessOptions, logger *slog.Logger, principals []identity.ConfiguredPrincipal) wiring.Inputs {
	t.Helper()
	// The application always holds ChatGPT for voice and pictures; a test that brings no backend of
	// its own gets one nobody calls.
	chatGPT := options.chatGPT
	if chatGPT == nil {
		chatGPT = chatgptsim.New(t)
	}
	// The application's runtime keeps session files, which the history reads; the history runs here
	// only with a runtime that keeps them too.
	sessionFiles, _ := runtime.(history.Directories)
	clock := options.clock
	if clock == nil {
		clock = options.schedules
	}
	var now func() time.Time
	if clock != nil {
		now = clock.Now
	}
	// The application starts every turn's message with the time, the user's name and, in a chat
	// turn, the conversation's language. Here a turn carries the time only with the location option,
	// the language only with the conversationLanguage option and never the name, so tests compare
	// the message the user sent.
	unnamed := make([]identity.ConfiguredPrincipal, 0, len(principals))
	for _, principal := range principals {
		principal.DisplayName = ""
		unnamed = append(unnamed, principal)
	}
	zone := "Europe/Amsterdam"
	if options.location != nil {
		zone = options.location.String()
	}
	in := wiring.Inputs{
		Store: h.store, Logger: logger, Telemetry: &integrationTelemetry{Telemetry: cmp.Or(options.telemetry, observability.Noop()), h: h},
		Runtime: runtime, SessionFiles: sessionFiles,
		Chat: h.client, Reminders: ReminderSender{Client: h.client}, Alerts: WatchAlertSender{Client: h.client},
		TaskMessages: TaskMessenger{Client: h.client}, LooseEnds: func(looseEnds *looseend.Service) looseend.Nudger {
			return LooseEndNudger{Client: h.client, Chats: h.store, LooseEnds: looseEnds}
		},
		LooseEndScanner: options.looseEndScanner, Tabs: func(namer *turn.Engine, trips trip.Reader, projects project.Reader, watches watch.Reader) wiring.TabServices {
			tabs := h.newTabs(logger, namer, trips, projects, watches)
			if options.parcels {
				tabs.Parcels = ParcelNotifier{
					Client: h.client, Chats: h.store, Feeds: h.tabSet, Languages: h.store, Settings: h.store, Carriers: parcel.DefaultCarriers(), Location: time.UTC, Logger: logger,
				}
			}
			return tabs
		},
		ParcelSources: options.parcelSources,
		Principals:    unnamed, DataDir: filepath.Dir(h.attachmentsDir), Zone: zone,
		Core: wiring.CoreConfig{
			TurnTimeout: cmp.Or(options.turnTimeout, 10*time.Second), TurnZone: options.location, Now: now,
			TypingInterval: options.typingInterval, DraftDelay: options.draftDelay, DraftInterval: options.draftInterval, DeliveryRetryDelay: options.deliveryRetry,
			ChatModel:    agentruntime.ModelEffort{Model: "gpt-test", Effort: agentruntime.DefaultEffort},
			TaskModel:    agentruntime.ModelEffort{Model: "gpt-6.1-sol", Effort: agentruntime.DefaultEffort},
			HeadsUpModel: agentruntime.ModelEffort{Model: "gpt-6.1-sol", Effort: "high"},
			ChatGPT:      chatgpt.Config{BaseURL: chatGPT.URL(), HTTPClient: chatGPT.Client()},
			Connection: connection.Config{
				Provider: connection.DefaultProvider, ProfilesDir: h.profilesDir, AuthBaseURL: h.auth.URL(), HTTPClient: h.auth.Client(),
				CodeTimeout: options.codeTimeout, Principals: []string{"alice", "bob"},
				MinimumPollInterval: connectPoll, SlowDownStep: connectSlowDown,
			},
			Approval: approval.Config{SweepInterval: options.approvalSweep},
			Recent:   options.recent,
			Tasks:    options.tasks,
			Watches:  options.watches != nil,
		},
		ExtraProviders: options.providers, NoConversationLanguage: !options.conversationLanguage,
	}
	in.Core.Placeholders = options.placeholders
	if options.schedules != nil {
		in.Core.ScheduleTick = 10 * time.Millisecond
	}
	if options.cards {
		in.ExtraProviders = append(slices.Clone(in.ExtraProviders), cardProvider{h: h})
	}
	if options.watches != nil {
		in.WatchEvaluators = map[string]watch.Evaluator{watch.KindDeparture: options.watches}
		if options.agentWatches != nil {
			in.WatchEvaluators[watch.KindAgent] = options.agentWatches
		}
	}
	if options.events {
		in.Events = EventSender{Client: h.client}
		in.Core.EventBodyTimeout, in.Core.EventAssessTimeout = options.eventBodyTimeout, options.eventAssessTimeout
	}
	if options.typeSafe {
		in.Core.TypeSafe = judgment.Config{APIKey: "test-key", Endpoint: "http://127.0.0.1:1/judge"}
	}
	if options.locations {
		in.Core.Location = &wiring.LocationConfig{
			Policy:        location.Policy{PinTTL: cmp.Or(options.pinTTL, time.Hour), LiveSilence: time.Hour, LiveGrace: 15 * time.Minute},
			PruneInterval: time.Hour,
			Places:        places.Config{TransitousURL: placeNamer(t, cmp.Or(options.locationName, "Stationsplein 1, Leiden"))},
		}
		if sim := options.places; sim != nil {
			in.Core.Location.Places = places.Config{OverpassURL: sim.OverpassURL(), TransitousURL: sim.TransitousURL()}
		}
	}
	if options.notion != nil {
		in.Notion = &notion.Config{
			APIBaseURL: options.notion.URL(), ChatConnect: options.notionChatConnect,
			HTTPClient: options.notion.Client(), IntakeLifetime: options.notionIntakeTimeout,
		}
	}
	if len(options.nasRoots) > 0 {
		in.NAS = &nas.Config{Roots: options.nasRoots}
	}
	if sim := options.google; sim != nil {
		in.Google = &wiring.GoogleConfig{
			Accounts: google.Config{
				ClientID: googlesim.ClientID, ClientSecret: googlesim.ClientSecret, RedirectURL: googlesim.RedirectURL,
				AuthURL: sim.AuthURL(), TokenURL: sim.TokenURL(), RevokeURL: sim.RevokeURL(), UserInfoURL: sim.UserInfoURL(), HTTPClient: sim.Client(),
			},
			Mail: gmail.Config{APIBaseURL: sim.URL(), HTTPClient: sim.Client()},
			// Calendar is read in UTC, and nowhere unless the test serves it.
			Calendar: calendar.Config{Location: time.UTC, APIBaseURL: "http://127.0.0.1:1"},
		}
		if calendarSim := options.calendar; calendarSim != nil {
			in.Google.Calendar.APIBaseURL, in.Google.Calendar.HTTPClient = calendarSim.APIBaseURL(), calendarSim.Client()
		}
	}
	if options.web {
		in.Web = &web.Config{}
	}
	if options.ns != "" {
		in.NS = &ns.Config{APIKey: "test-key", BaseURL: options.ns}
	}
	if options.flights != "" {
		in.Flights = &flights.Config{APIKey: "test-key", BaseURL: options.flights, MonthlyUnits: 340, QuotaResetDay: 1,
			Sleep: func(ctx context.Context, _ time.Duration) error { return ctx.Err() }}
	}
	if options.homeAssistant != "" {
		in.HA = &homeassistant.Config{Token: "test-token", BaseURL: options.homeAssistant, Now: now}
	}
	if options.grafana != "" {
		in.Grafana = &grafana.Config{Token: "test-token", BaseURL: options.grafana, Principals: []string{"alice"}}
	}
	if options.bus != "" {
		in.Bus = &bus.Config{HomeStop: "50420100", Contact: options.busContact, OVapiURL: options.bus, GTFSURL: options.bus, TransitousURL: options.bus}
	}
	if len(options.mcp) > 0 {
		in.MCP = &mcp.Config{Servers: options.mcp, Now: now, Network: options.mcpNetwork, OAuthRedirectURL: options.mcpRedirect}
		if options.mcpNow != nil {
			in.MCP.Now = options.mcpNow
		}
	}
	if sim := options.assistantMail; sim != nil {
		in.AssistantMail = &wiring.AssistantMailConfig{
			Mailbox: config.AssistantMailConfig{
				Enabled: true, Address: assistantMailbox, DisplayName: "Assistant",
				ClientID: googlesim.AssistantClientID, ClientSecret: googlesim.AssistantClientSecret,
				RefreshToken: options.assistantMailToken, Tags: map[string][]string{"alice": {"a1"}},
				DailySendLimit: 10, PollInterval: 5 * time.Minute,
			},
			Sender: h.client, TokenURL: sim.TokenURL(), APIBaseURL: sim.URL(), HTTPClient: sim.Client(),
		}
	}
	return in
}

// newTabs builds the tab services as the application does, once the engine and the readers exist.
func (h *conversationHarness) newTabs(logger *slog.Logger, namer *turn.Engine, trips trip.Reader, projects project.Reader, watches watch.Reader) wiring.TabServices {
	h.tabSet = NewTabs(h.client, h.store, trips, projects, watches, namer, logger, nil)
	h.tripNotifier = &TripNotifier{Client: h.client, Chats: h.store, Feeds: h.tabSet}
	return wiring.TabServices{
		Feeds: h.tabSet, Replies: h.tabSet, Trips: h.tripNotifier,
		Projects: ProjectNotifier{Chats: h.store, Feeds: h.tabSet},
		Watches:  WatchNotifier{Chats: h.store, Feeds: h.tabSet},
	}
}

// telegramService builds the Telegram service on the assembly as the application does.
func (h *conversationHarness) telegramService(identities *identity.Service, logger *slog.Logger) *Service {
	h.t.Helper()
	asm := h.assembly
	deps := Dependencies{
		Client: h.client, Identities: identities, Cursors: h.store, Logger: logger, Tabs: h.tabSet,
		Conversation: asm.Conversation, Attachments: asm.Attachments, Approvals: asm.Approvals, Schedules: asm.Scheduler,
		Trips: asm.Trips, Routes: asm.Routes, Memory: asm.Memory, Collections: asm.Collections, Projects: asm.Projects, Why: asm.Why, Exports: asm.Exports, Transcriber: asm.ChatGPT,
	}
	if asm.Locations != nil {
		deps.Locations = asm.Locations
	}
	if asm.Tasks != nil {
		deps.Tasks = asm.Tasks
	}
	if asm.Watches != nil {
		deps.Watches = asm.Watches
	}
	if h.languages {
		deps.Languages, deps.Chats, deps.Conversations = h.store, h.store, h.store
	}
	deps.Model = &ModelCommand{
		Lanes: asm.Conversation, Catalog: asm.Models, Usage: asm.ChatGPT,
		ChatDefault: asm.ChatModel, TaskDefault: asm.TaskModel, Turns: asm.Conversation,
	}
	deps.Sections = []Section{NewModelSection(asm.Connections, asm.Conversation, logger, nil)}
	if asm.Notion != nil {
		deps.Sections = append(deps.Sections, NewNotionSection(asm.Notion, logger, nil))
	}
	if asm.NAS != nil {
		deps.Sections = append(deps.Sections, NewNASSection(asm.NAS, logger, nil))
	}
	if asm.Google != nil {
		deps.Sections = append(deps.Sections, NewGoogleSection(asm.Google, logger, nil))
	}
	for _, page := range asm.SwitchPages {
		settings := SwitchSettings{Toggle: asm.Switches.Toggle(page.Switch), Allowed: page.Allowed}
		if page.Exposure != nil {
			settings.Details = HomeDetails(page.Exposure)
		}
		found, ok := SwitchPageFor(page.Switch.Integration)
		if !ok {
			h.t.Fatalf("integration %q has no settings page", page.Switch.Integration)
		}
		settings.Page = found
		if page.Unavailable != nil {
			settings.Details = UnavailableDetails(page.Unavailable, found.Name)
		}
		if page.Address != nil {
			mail := AssistantMailSettings{Switch: settings, Address: page.Address}
			if page.Replies != nil {
				mail.Replies = asm.Switches.Toggle(*page.Replies)
			}
			deps.Sections = append(deps.Sections, NewAssistantMailSection(mail, logger, nil))
			continue
		}
		deps.Sections = append(deps.Sections, NewSwitchSection(settings, logger, nil))
	}
	if asm.ParcelLoop != nil {
		deps.Parcels = &ParcelTaps{Parcels: h.store, Tracker: asm.ParcelLoop}
		deps.Sections = append(deps.Sections, NewParcelsSection(ParcelsSettings{
			Toggle: asm.Switches.Toggle(parcel.Switch), Sources: asm.ParcelSources, Settings: h.store, Mail: asm.ParcelMailState(), Hook: asm.ParcelLoop,
		}, logger, nil))
	}
	deps.Sections = append(deps.Sections, NewHeadsUpSection(asm.Scheduler, asm.Switches.Toggle(dutchphrase.Switch), h.store, logger, nil))
	if asm.MCP != nil {
		deps.Sections = append(deps.Sections, NewServicesSection(asm.MCP, wiring.MCPServicesAvailable(asm.MCP, h.mcpCatalog, logger), time.UTC, logger, nil))
	}
	if asm.Locations != nil {
		deps.Sections = append(deps.Sections, NewLocationSection(asm.Locations, logger, nil))
	}
	if asm.Events != nil {
		deps.Sections = append(deps.Sections, NewEventsSection(asm.Events, time.UTC, logger, nil))
	}
	deps.Sections = append(deps.Sections, NewMemorySection(asm.Memory, asm.Scheduler, logger, nil))
	if asm.Google != nil {
		deps.Sections = append(deps.Sections, NewTripsSection(asm.Scheduler, asm.Google, asm.Trips, logger, nil))
		deps.Sections = append(deps.Sections, NewInboxSection(asm.Scheduler, asm.Google, asm.Intake, logger, nil))
	}
	deps.LooseEnds = asm.LooseEnds
	deps.Sections = append(deps.Sections, NewLooseEndsSection(asm.Scheduler, asm.Switches.Toggle(looseend.Switch), asm.LooseEnds, logger, nil))
	deps.Sections = append(deps.Sections, NewPersonalSection(h.store, logger, nil))
	if h.extraDeps != nil {
		h.extraDeps(h, &deps)
	}
	service, err := NewService(deps)
	if err != nil {
		h.t.Fatal(err)
	}
	h.client.ObserveTabs(service)
	if h.languages {
		asm.LanguageRestored = service.ChatMenuChanged
	}
	if err := asm.Tools.Register(service.Help()); err != nil {
		h.t.Fatal(err)
	}
	return service
}

// placeNamer serves Transitous's reverse geocoding, naming every point name.
func placeNamer(t *testing.T, name string) string {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/reverse-geocode" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode([]map[string]string{{"type": "ADDRESS", "name": name}})
	}))
	t.Cleanup(server.Close)
	return server.URL
}

func (h *conversationHarness) serveHTTP(w http.ResponseWriter, r *http.Request) {
	if route, isFile := strings.CutPrefix(r.URL.Path, "/file/"); isFile {
		h.serveFileDownload(w, route)
		return
	}
	if filepath.Base(r.URL.Path) == "sendDocument" {
		h.serveDocumentUpload(w, r)
		return
	}
	if filepath.Base(r.URL.Path) == "sendPhoto" {
		h.servePhotoUpload(w, r)
		return
	}
	if err := r.ParseForm(); err != nil {
		h.t.Error(err)
		return
	}
	h.noteTab(r)
	w.Header().Set("Content-Type", "application/json")
	var result any = struct{}{}
	switch filepath.Base(r.URL.Path) {
	case "getMe":
		h.mu.Lock()
		h.getMeCalls++
		status, gate, topics := h.getMeStatus, h.getMeGate, h.tabs.enabled
		h.mu.Unlock()
		if !h.waitGate(r, gate) {
			return
		}
		if status != 0 {
			w.WriteHeader(status)
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error_code": status, "description": "Internal Server Error"})
			return
		}
		result = Bot{ID: 999, Username: "assistant_test_bot", HasTopicsEnabled: topics}
	case "getUpdates":
		offset, err := strconv.ParseInt(r.Form.Get("offset"), 10, 64)
		if err != nil {
			h.t.Error(err)
			return
		}
		select {
		case h.offsets <- offset:
		case <-r.Context().Done():
			return
		}
		select {
		case result = <-h.updates:
		case <-r.Context().Done():
			return
		}
	case "sendMessage":
		chatID, err := strconv.ParseInt(r.Form.Get("chat_id"), 10, 64)
		if err != nil {
			h.t.Error(err)
			return
		}
		var replyTo int64
		if raw := r.Form.Get("reply_parameters"); raw != "" {
			var parameters struct {
				MessageID                int64 `json:"message_id"`
				AllowSendingWithoutReply bool  `json:"allow_sending_without_reply"`
			}
			if err := json.Unmarshal([]byte(raw), &parameters); err != nil || parameters.MessageID <= 0 || !parameters.AllowSendingWithoutReply {
				h.t.Errorf("reply_parameters %q must quote a message and allow sending without it: %v", raw, err)
			}
			replyTo = parameters.MessageID
		}
		threadID := h.threadOf(r.Form.Get("message_thread_id"))
		if h.refuseGoneThread(w, r, "sendMessage", threadID) {
			return
		}
		h.mu.Lock()
		status := http.StatusOK
		if len(h.sendStatuses) > 0 {
			status = h.sendStatuses[0]
			h.sendStatuses = h.sendStatuses[1:]
		}
		gate, reason := h.sendGate, h.sendReason
		retryGate := h.retryGateFor(status)
		h.sent = append(h.sent, r.Form.Get("text"))
		h.sentCount++
		messageID := sentMessageID(h.sentCount)
		h.mu.Unlock()
		if !h.waitGate(r, retryGate) {
			return
		}
		select {
		case h.messages <- sentMessage{chatID: chatID, replyTo: replyTo, text: r.Form.Get("text"), parseMode: r.Form.Get("parse_mode"), keyboard: h.parseKeyboard(r.Form.Get("reply_markup")), status: status, gated: gate != nil, messageID: messageID, threadID: threadID, preview: r.Form.Get("link_preview_options"), silent: r.Form.Get("disable_notification") == "true"}:
		case <-r.Context().Done():
			return
		}
		result = Message{MessageID: messageID, MessageThreadID: threadID, Chat: Chat{ID: chatID, Type: ChatTypePrivate}}
		if gate != nil {
			select {
			case <-gate:
			case <-r.Context().Done():
				return
			}
		}
		if status != http.StatusOK {
			w.WriteHeader(status)
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error_code": status, "description": reason})
			return
		}
	case "getFile":
		file, known := h.file(r.Form.Get("file_id"))
		if !known {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error_code": 400, "description": "Bad Request: file is too big"})
			return
		}
		result = FileReference{FileID: r.Form.Get("file_id"), FilePath: file.path, FileSize: int64(len(file.data))}
	case "sendChatAction":
		if r.Form.Get("chat_id") == "" || r.Form.Get("action") != "typing" {
			h.t.Errorf("sendChatAction needs a chat and the typing action: %q %q", r.Form.Get("chat_id"), r.Form.Get("action"))
			return
		}
		h.mu.Lock()
		h.chatActions = append(h.chatActions, time.Now())
		status := h.actionStatus
		h.mu.Unlock()
		if status != 0 {
			w.WriteHeader(status)
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error_code": status, "description": "Too Many Requests: retry after 5"})
			return
		}
		result = true
	case "sendMessageDraft":
		chatID, chatErr := strconv.ParseInt(r.Form.Get("chat_id"), 10, 64)
		draftID, draftErr := strconv.ParseInt(r.Form.Get("draft_id"), 10, 64)
		if chatErr != nil || draftErr != nil || draftID == 0 {
			h.t.Errorf("sendMessageDraft needs a chat and a non-zero draft: %q %q", r.Form.Get("chat_id"), r.Form.Get("draft_id"))
			return
		}
		h.mu.Lock()
		h.drafts = append(h.drafts, draftRequest{chatID: chatID, draftID: draftID, text: r.Form.Get("text"), canStop: r.Form.Get("can_stop") == "true"})
		status := h.draftStatus
		h.mu.Unlock()
		if status != 0 {
			w.WriteHeader(status)
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error_code": status, "description": "Too Many Requests: retry after 5"})
			return
		}
		result = true
	case "setMessageReaction":
		chatID, chatErr := strconv.ParseInt(r.Form.Get("chat_id"), 10, 64)
		messageID, messageErr := strconv.ParseInt(r.Form.Get("message_id"), 10, 64)
		var reactions []struct {
			Type  string `json:"type"`
			Emoji string `json:"emoji"`
		}
		if chatErr != nil || messageErr != nil || json.Unmarshal([]byte(r.Form.Get("reaction")), &reactions) != nil || len(reactions) > 1 {
			h.t.Errorf("setMessageReaction needs a chat, a message, and at most one reaction: %q %q %q", r.Form.Get("chat_id"), r.Form.Get("message_id"), r.Form.Get("reaction"))
			return
		}
		set := setReaction{chatID: chatID, messageID: messageID}
		if len(reactions) == 1 {
			if reactions[0].Type != "emoji" {
				h.t.Errorf("setMessageReaction reaction type = %q", reactions[0].Type)
			}
			set.emoji = reactions[0].Emoji
		}
		h.mu.Lock()
		h.reactions = append(h.reactions, set)
		h.mu.Unlock()
		result = true
	case "deleteMessage":
		chatID, err := strconv.ParseInt(r.Form.Get("chat_id"), 10, 64)
		if err != nil {
			h.t.Error(err)
			return
		}
		messageID, err := strconv.ParseInt(r.Form.Get("message_id"), 10, 64)
		if err != nil {
			h.t.Error(err)
			return
		}
		h.mu.Lock()
		status := h.deleteStatus
		h.mu.Unlock()
		select {
		case h.deletes <- deletedMessage{chatID: chatID, messageID: messageID}:
		case <-r.Context().Done():
			return
		}
		if status != 0 {
			w.WriteHeader(status)
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error_code": status, "description": "Bad Request: message can't be deleted"})
			return
		}
		result = true
	case "answerCallbackQuery":
		if r.Form.Get("callback_query_id") == "" {
			h.t.Error("answerCallbackQuery without a callback ID")
		}
		select {
		case h.answers <- callbackAnswer{id: r.Form.Get("callback_query_id"), text: r.Form.Get("text")}:
		case <-r.Context().Done():
			return
		}
		result = true
	case "editMessageText":
		chatID, err := strconv.ParseInt(r.Form.Get("chat_id"), 10, 64)
		if err != nil {
			h.t.Error(err)
			return
		}
		messageID, err := strconv.ParseInt(r.Form.Get("message_id"), 10, 64)
		if err != nil {
			h.t.Error(err)
			return
		}
		if h.refuseWidgetText(w, messageID) {
			return
		}
		h.mu.Lock()
		status, reason := h.editStatus, h.editReason
		h.sent = append(h.sent, r.Form.Get("text"))
		h.mu.Unlock()
		select {
		case h.edits <- editedMessage{chatID: chatID, messageID: messageID, text: r.Form.Get("text"), keyboard: h.parseKeyboard(r.Form.Get("reply_markup"))}:
		case <-r.Context().Done():
			return
		}
		if status != 0 {
			w.WriteHeader(status)
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error_code": status, "description": reason})
			return
		}
		result = true
	case "deleteMyCommands":
		select {
		case h.registrations <- commandRegistration{scope: r.Form["scope"], deleted: true}:
		case <-r.Context().Done():
			return
		}
		result = true
	case "setMyCommands":
		registration := commandRegistration{scope: r.Form["scope"]}
		if err := json.Unmarshal([]byte(r.Form.Get("commands")), &registration.commands); err != nil {
			h.t.Error(err)
			return
		}
		h.mu.Lock()
		status := h.commandStatus
		h.mu.Unlock()
		select {
		case h.registrations <- registration:
		case <-r.Context().Done():
			return
		}
		if status != 0 {
			w.WriteHeader(status)
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error_code": status})
			return
		}
		result = true
	case "setMyName", "setMyDescription", "setMyShortDescription", "getMyName", "getMyDescription", "getMyShortDescription":
		var served bool
		if result, served = h.serveProfileMethod(w, r); served {
			break
		}
		return
	default:
		var served bool
		if result, served = h.serveTabMethod(w, r); served {
			break
		}
		if result, served = h.serveWidgetMethod(w, r); served {
			break
		}
		h.t.Errorf("unexpected Telegram method: %s", r.URL.Path)
		w.WriteHeader(404)
		return
	}
	if result == nil {
		return
	}
	if err := json.NewEncoder(w).Encode(map[string]any{"ok": true, "result": result}); err != nil && r.Context().Err() == nil {
		h.t.Error(err)
	}
}

// serveProfileMethod answers the profile methods from the stored values and reports false after it
// wrote a refusal.
func (h *conversationHarness) serveProfileMethod(w http.ResponseWriter, r *http.Request) (any, bool) {
	method := filepath.Base(r.URL.Path)
	language := r.Form.Get("language_code")
	field := map[string]string{
		"setMyName": "name", "getMyName": "name",
		"setMyDescription": "description", "getMyDescription": "description",
		"setMyShortDescription": "short_description", "getMyShortDescription": "short_description",
	}[method]
	h.mu.Lock()
	defer h.mu.Unlock()
	h.profileCalls = append(h.profileCalls, method+"|"+language)
	key := field + "|" + language
	if strings.HasPrefix(method, "get") {
		return map[string]string{field: h.profile[key]}, true
	}
	if method == "setMyName" && h.setNameStatus != 0 {
		w.WriteHeader(h.setNameStatus)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok": false, "error_code": h.setNameStatus, "description": "Too Many Requests: retry after 3600",
			"parameters": map[string]any{"retry_after": 3600},
		})
		return nil, false
	}
	if h.profile == nil {
		h.profile = make(map[string]string)
	}
	h.profile[key] = r.Form.Get(field)
	return true, true
}

// noteTab records the method of a parsed request that named a tab.
func (h *conversationHarness) noteTab(r *http.Request) {
	if !r.Form.Has("message_thread_id") {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.namedTabs = append(h.namedTabs, filepath.Base(r.URL.Path))
}

// wantNoTabNamed expects no request so far to have named a tab, of any method.
func (h *conversationHarness) wantNoTabNamed() {
	h.t.Helper()
	h.mu.Lock()
	named := slices.Clone(h.namedTabs)
	h.mu.Unlock()
	if len(named) > 0 {
		h.t.Fatalf("requests named a tab: %v", named)
	}
}

func (h *conversationHarness) getMeCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.getMeCalls
}

// serveDocumentUpload answers an upload, whose multipart body ParseForm does not read.
func (h *conversationHarness) serveDocumentUpload(w http.ResponseWriter, r *http.Request) {
	chatID, err := strconv.ParseInt(r.FormValue("chat_id"), 10, 64)
	if err != nil {
		h.t.Error(err)
		return
	}
	file, header, err := r.FormFile("document")
	if err != nil {
		h.t.Error(err)
		return
	}
	defer file.Close()
	data, err := io.ReadAll(file)
	if err != nil {
		h.t.Error(err)
		return
	}
	h.noteTab(r)
	threadID := h.threadOf(r.FormValue("message_thread_id"))
	if h.refuseGoneThread(w, r, "sendDocument", threadID) {
		return
	}
	h.mu.Lock()
	h.sentCount++
	messageID := sentMessageID(h.sentCount)
	h.mu.Unlock()
	select {
	case h.documents <- sentDocument{chatID: chatID, name: header.Filename, data: data, threadID: threadID}:
	case <-r.Context().Done():
		return
	}
	w.Header().Set("Content-Type", "application/json")
	result := Message{MessageID: messageID, Chat: Chat{ID: chatID, Type: ChatTypePrivate}}
	if err := json.NewEncoder(w).Encode(map[string]any{"ok": true, "result": result}); err != nil && r.Context().Err() == nil {
		h.t.Error(err)
	}
}

// serveFileDownload answers the bot file route, which returns bytes rather than a JSON envelope.
func (h *conversationHarness) serveFileDownload(w http.ResponseWriter, route string) {
	_, filePath, _ := strings.Cut(route, "/")
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, file := range h.files {
		if file.path != filePath {
			continue
		}
		if file.status != 0 {
			w.WriteHeader(file.status)
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		if _, err := w.Write(file.data); err != nil {
			h.t.Error(err)
		}
		return
	}
	w.WriteHeader(http.StatusNotFound)
}

func (h *conversationHarness) file(fileID string) (testFile, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	file, known := h.files[fileID]
	return file, known
}

// addFile registers what the simulator will serve for one file identifier.
func (h *conversationHarness) addFile(fileID, filePath string, data []byte) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.files[fileID] = testFile{path: filePath, data: data}
}

func (h *conversationHarness) parseKeyboard(raw string) InlineKeyboard {
	h.t.Helper()
	if raw == "" {
		return nil
	}
	var markup struct {
		InlineKeyboard InlineKeyboard `json:"inline_keyboard"`
	}
	if err := json.Unmarshal([]byte(raw), &markup); err != nil || len(markup.InlineKeyboard) == 0 {
		h.t.Errorf("reply_markup %q must be an inline keyboard: %v", raw, err)
	}
	for _, row := range markup.InlineKeyboard {
		for _, button := range row {
			if button.Text == "" || (button.CallbackData == "") == (button.URL == "") || len(button.CallbackData) > 64 {
				h.t.Errorf("invalid inline button %+v", button)
			}
		}
	}
	return markup.InlineKeyboard
}

// start starts what the application starts before it polls: the assembly, then the Notion and
// Google modules the tests use and the MCP module as the assembly registered it, then the poller.
// The other modules' loops stay off, so tests run their cycles themselves.
func (h *conversationHarness) start() {
	h.t.Helper()
	if err := h.assembly.Start(h.ctx); err != nil {
		h.t.Fatal(err)
	}
	if h.notion != nil {
		if err := h.notion.Start(h.ctx); err != nil {
			h.t.Fatal(err)
		}
	}
	if h.google != nil {
		if err := h.google.Start(h.ctx); err != nil {
			h.t.Fatal(err)
		}
	}
	if h.mcp != nil {
		if err := h.registered("mcp").Start(h.ctx); err != nil {
			h.t.Fatal(err)
		}
	}
	if err := h.service.Start(h.ctx); err != nil {
		h.t.Fatal(err)
	}
}

func (h *conversationHarness) stop() {
	h.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := h.service.Shutdown(ctx); err != nil {
		h.t.Error(err)
	}
	if err := h.assembly.Shutdown(ctx); err != nil {
		h.t.Error(err)
	}
	if h.notion != nil {
		if err := h.notion.Shutdown(ctx); err != nil {
			h.t.Error(err)
		}
	}
	if h.mcp != nil {
		if err := h.registered("mcp").Shutdown(ctx); err != nil {
			h.t.Error(err)
		}
	}
}

// registered is the module the assembly registered under id, which production starts and stops,
// so a connector built but never registered fails the test instead of running anyway.
func (h *conversationHarness) registered(id string) module.Module {
	h.t.Helper()
	for _, registered := range h.assembly.Registry.Ordered() {
		if registered.Descriptor().ID == id {
			return registered
		}
	}
	h.t.Fatalf("the assembly registered no %q module", id)
	return nil
}

// provision installs a credential file and account row directly, the way a completed ceremony does.
func (h *conversationHarness) provision(principal, accountID string) {
	h.t.Helper()
	directory := filepath.Join(h.profilesDir, principal)
	if err := os.MkdirAll(directory, 0o700); err != nil {
		h.t.Fatal(err)
	}
	record := fmt.Sprintf(`{"openai-codex":{"type":"oauth","access":%q,"refresh":%q,"expires":%d,"accountId":%q}}`,
		codexauth.AccessToken(accountID), codexauth.RefreshToken(accountID), time.Now().Add(time.Hour).UnixMilli(), accountID)
	if err := os.WriteFile(filepath.Join(directory, "auth.json"), []byte(record), 0o600); err != nil {
		h.t.Fatal(err)
	}
	if bound, err := h.store.BindModelConnection(h.ctx, principal, "openai-codex", accountID); err != nil || !bound {
		h.t.Fatalf("bind %s: bound=%v err=%v", principal, bound, err)
	}
}

func (h *conversationHarness) recordIndicatorFailure(method string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.indicatorFailures[method]++
}

func (h *conversationHarness) chatActionTimes() []time.Time {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.chatActions)
}

func (h *conversationHarness) draftRequests() []draftRequest {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]draftRequest(nil), h.drafts...)
}

func (h *conversationHarness) setReactions() []setReaction {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.reactions)
}

func (h *conversationHarness) reactionCount(emoji string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.reactionCounts[emoji]
}

func (h *conversationHarness) recordFeedback(counted string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.feedbackCounts[counted]++
}

func (h *conversationHarness) feedbackCount(counted string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.feedbackCounts[counted]
}

// reactionTelemetry counts what the react tool reports on the harness.
func (h *conversationHarness) sentTexts() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.sent...)
}

// requestMessageID differs from the update ID so a reply quoting the wrong identifier is caught.
func requestMessageID(updateID int64) int64 { return 1000 + updateID }

func textUpdate(id, userID int64, text string) Update {
	return Update{UpdateID: id, Message: &Message{MessageID: requestMessageID(id), From: &User{ID: userID, FirstName: "Test"}, Chat: Chat{ID: userID, Type: ChatTypePrivate}, Text: text}}
}

func photoUpdate(id, userID int64, caption, fileID string, size int64) Update {
	update := textUpdate(id, userID, "")
	update.Message.Caption = caption
	update.Message.Photo = []PhotoSize{
		{FileID: fileID + "-small", Width: 90, Height: 60, FileSize: size / 4},
		{FileID: fileID, Width: 1280, Height: 853, FileSize: size},
	}
	return update
}

func documentUpdate(id, userID int64, caption string, document MediaFile) Update {
	update := textUpdate(id, userID, "")
	update.Message.Caption = caption
	update.Message.Document = &document
	return update
}

func voiceUpdate(id, userID int64) Update {
	update := textUpdate(id, userID, "")
	update.Message.Voice = &MediaFile{FileID: "voice-1", MimeType: "audio/ogg", FileSize: 4096}
	return update
}

// settingsMessageID stands for the bot's settings message that a button press refers to.
func settingsMessageID(updateID int64) int64 { return 5000 + updateID }

// sentMessageID is the ID the Telegram simulator assigns to the n-th message the bot sends.
func sentMessageID(n int64) int64 { return 9000 + n }

func callbackID(updateID int64) string { return fmt.Sprintf("cb-%d", updateID) }

func callbackUpdate(id, userID, messageID int64, data string) Update {
	return Update{UpdateID: id, CallbackQuery: &CallbackQuery{
		ID: callbackID(id), From: &User{ID: userID, FirstName: "Test"},
		Message: &Message{MessageID: messageID, Chat: Chat{ID: userID, Type: ChatTypePrivate}}, Data: data,
	}}
}

func (h *conversationHarness) push(updates ...Update) {
	h.t.Helper()
	for _, update := range updates {
		if query := update.WidgetQuery; query != nil && (len(query.Data) == 0 || len(query.Data) > 64) {
			h.t.Fatalf("a widget tap carries %d bytes of data, Telegram takes 1 to 64: %q", len(query.Data), query.Data)
		}
	}
	select {
	case h.updates <- updates:
	case <-h.ctx.Done():
		h.t.Fatal("timed out submitting Telegram updates")
	}
}

func receive[T any](t *testing.T, ctx context.Context, channel <-chan T) T {
	t.Helper()
	select {
	case value := <-channel:
		return value
	case <-ctx.Done():
		t.Fatal("timed out waiting for integration event")
		var zero T
		return zero
	}
}

func (h *conversationHarness) nextMessage() sentMessage {
	h.t.Helper()
	message := receive(h.t, h.ctx, h.messages)
	// The approval service records a proposal's message only after Telegram answers, and a press or
	// another proposal before that would not find the bundle's message.
	if message.status == http.StatusOK && !message.gated && slices.ContainsFunc(buttonData(message.keyboard), func(data string) bool {
		return strings.HasPrefix(data, "approval:")
	}) {
		h.waitMessageRecorded(message.messageID)
	}
	return message
}

func (h *conversationHarness) nextDocument() sentDocument { return receive(h.t, h.ctx, h.documents) }

// documentCount is the number of uploads the simulator has taken and no test has collected yet.
func (h *conversationHarness) documentCount() int { return len(h.documents) }

func (h *conversationHarness) nextEdit() editedMessage { return receive(h.t, h.ctx, h.edits) }

func (h *conversationHarness) wantAnswer(updateID int64) {
	h.t.Helper()
	if answer := receive(h.t, h.ctx, h.answers); answer.id != callbackID(updateID) {
		h.t.Fatalf("answered callback %+v, want %s", answer, callbackID(updateID))
	}
}

// wantMessage expects an unquoted send, as connection notifications are.
func (h *conversationHarness) wantMessage(chatID int64, text string) {
	h.t.Helper()
	message := h.nextMessage()
	if message.chatID != chatID || message.replyTo != 0 || message.text != text {
		h.t.Fatalf("message = %+v, want chat %d text %q without a quote", message, chatID, text)
	}
}

// wantReply expects a send that answers the update by quoting its message.
func (h *conversationHarness) wantReply(chatID, updateID int64, text string) {
	h.t.Helper()
	message := h.nextMessage()
	if message.chatID != chatID || message.replyTo != requestMessageID(updateID) || message.text != text {
		h.t.Fatalf("message = %+v, want chat %d text %q quoting message %d", message, chatID, text, requestMessageID(updateID))
	}
}

// wantStatusReply expects /status to answer with its fixed first line, whatever the model lines
// below it say.
func (h *conversationHarness) wantStatusReply(chatID, updateID int64) {
	h.t.Helper()
	message := h.nextMessage()
	if message.chatID != chatID || message.replyTo != requestMessageID(updateID) || !strings.HasPrefix(message.text, localetest.English(ConversationStatusReply)) {
		h.t.Fatalf("message = %+v, want chat %d a /status reply quoting message %d", message, chatID, requestMessageID(updateID))
	}
}

func (h *conversationHarness) waitState(updateID int64, state string) {
	h.t.Helper()
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	for {
		var actual, message string
		var response sql.NullString
		err := h.db.QueryRowContext(h.ctx, `SELECT state, message, response_text FROM conversation_requests WHERE telegram_update_id = ?`, updateID).Scan(&actual, &message, &response)
		if err == nil && actual == state {
			if (state == "delivered" || state == "cancelled") && (message != "" || response.Valid) {
				h.t.Fatalf("terminal request retained content: message=%q response=%v", message, response)
			}
			return
		}
		if err != nil && err != sql.ErrNoRows {
			h.t.Fatal(err)
		}
		select {
		case <-ticker.C:
		case <-h.ctx.Done():
			h.t.Fatalf("request %d state = %q, want %q", updateID, actual, state)
		}
	}
}

func (h *conversationHarness) waitOffset(want int64) {
	h.t.Helper()
	for {
		if got := receive(h.t, h.ctx, h.offsets); got == want {
			return
		} else if got > want {
			h.t.Fatalf("poll offset %d passed wanted %d", got, want)
		}
	}
}

func TestConversationSessionsAndUserIsolation(t *testing.T) {
	t.Parallel()
	runtime := newControlledRuntime()
	h := newConversationHarness(t, runtime)
	h.provision("alice", "acct-alice")
	h.provision("bob", "acct-bob")
	h.start()
	h.push(textUpdate(1, 101, "remember amber"))
	alice := receive(t, h.ctx, runtime.calls)
	if alice.request.PrincipalID != "alice" || alice.request.Message != "remember amber" || !onlyCoreTools(alice.request.Tools) {
		t.Fatalf("unexpected runtime request: %+v", alice.request)
	}
	h.push(textUpdate(2, 202, "remember blue"))
	bob := receive(t, h.ctx, runtime.calls)
	if bob.request.PrincipalID != "bob" || bob.request.SessionID == alice.request.SessionID {
		t.Fatalf("principal sessions not isolated: %+v / %+v", alice.request, bob.request)
	}
	bob.answer <- agentruntime.RunResult{Response: "blue saved"}
	h.wantReply(202, 2, "blue saved")
	h.waitState(2, "delivered")
	alice.answer <- agentruntime.RunResult{Response: "amber saved"}
	h.wantReply(101, 1, "amber saved")
	h.waitState(1, "delivered")
	h.push(textUpdate(3, 101, "recall"))
	recall := receive(t, h.ctx, runtime.calls)
	if recall.request.SessionID != alice.request.SessionID {
		t.Fatal("conversation did not reuse Alice's session")
	}
	recall.answer <- agentruntime.RunResult{Response: "amber"}
	h.wantReply(101, 3, "amber")
	h.waitState(3, "delivered")
	h.push(textUpdate(4, 101, "/new"))
	h.wantReply(101, 4, localetest.English(NewSessionReply))
	h.push(textUpdate(5, 101, "recall"), textUpdate(6, 202, "recall"))
	for range 2 {
		call := receive(t, h.ctx, runtime.calls)
		if call.request.PrincipalID == "alice" && call.request.SessionID == alice.request.SessionID {
			t.Fatal("/new retained Alice's session")
		}
		if call.request.PrincipalID == "bob" && call.request.SessionID != bob.request.SessionID {
			t.Fatal("Alice's /new reset Bob's session")
		}
		call.answer <- agentruntime.RunResult{Response: "done"}
	}
	h.nextMessage()
	h.nextMessage()
	h.waitState(5, "delivered")
	h.waitState(6, "delivered")
}

func TestCommandsRemainResponsiveAndCancelSuppressesLateAnswer(t *testing.T) {
	t.Parallel()
	runtime := newControlledRuntime()
	h := newConversationHarness(t, runtime)
	h.provision("alice", "acct-alice")
	h.start()
	h.push(textUpdate(1, 101, "long request"))
	call := receive(t, h.ctx, runtime.calls)
	h.push(textUpdate(2, 101, "second request"), textUpdate(3, 101, "/status"), textUpdate(4, 101, "/privacy"), textUpdate(5, 101, "/cancel"))
	h.wantReply(101, 2, localetest.English(conversation.BusyReply))
	h.wantStatusReply(101, 3)
	h.wantReply(101, 4, privacyLines(localetest.English(AttachmentPrivacyLine), localetest.English(SchedulePrivacyLine), localetest.English(VoicePrivacyLine), localetest.English(MemoryPrivacyLine)))
	h.wantReply(101, 5, localetest.English(CancelledReply))
	receive(t, h.ctx, call.ctx.Done())
	h.waitState(1, "cancelled")
	h.push(textUpdate(6, 101, "next request"))
	next := receive(t, h.ctx, runtime.calls)
	if next.request.Message != "next request" {
		t.Fatalf("busy request reached runtime: %+v", next.request)
	}
	next.answer <- agentruntime.RunResult{Response: "next answer"}
	h.wantReply(101, 6, "next answer")
	h.waitState(6, "delivered")
	h.stop()
	select {
	case message := <-h.messages:
		t.Fatalf("unexpected late reply: %+v", message)
	default:
	}
}

func TestUnauthorizedAndNonPrivateUpdatesAreIgnoredAndCursorSurvivesRestart(t *testing.T) {
	t.Parallel()
	runtime := newControlledRuntime()
	h := newConversationHarness(t, runtime)
	h.provision("alice", "acct-alice")
	h.start()
	group := textUpdate(2, 101, "group request")
	group.Message.Chat.Type = "group"
	group.Message.Chat.ID = -500
	unquotable := textUpdate(5, 101, "no message id")
	unquotable.Message.MessageID = 0
	h.push(textUpdate(1, 303, "unauthorized"), group, Update{UpdateID: 3}, textUpdate(4, 101, ""), unquotable, textUpdate(6, 101, "accepted"), textUpdate(6, 101, "accepted"))
	call := receive(t, h.ctx, runtime.calls)
	if call.request.Message != "accepted" {
		t.Fatalf("ignored input reached runtime: %+v", call.request)
	}
	call.answer <- agentruntime.RunResult{Response: "one answer"}
	h.wantReply(101, 6, "one answer")
	h.waitState(6, "delivered")
	h.waitOffset(7)
	if logs := h.logs.String(); !strings.Contains(logs, "reason=malformed_message") {
		t.Fatalf("message without an ID was not ignored as malformed: %s", logs)
	}
	h.stop()
	h.start()
	h.waitOffset(7)
	h.push(textUpdate(6, 101, "accepted"), textUpdate(7, 101, "/status"))
	h.wantStatusReply(101, 7)
	h.waitOffset(8)
	h.stop()
	select {
	case call := <-runtime.calls:
		t.Fatalf("duplicate/ignored update ran model: %+v", call.request)
	default:
	}
	var count int
	if err := h.db.QueryRow(`SELECT count(*) FROM conversation_requests`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("persisted %d requests, want 1", count)
	}
}

func TestConversationRestartRecovery(t *testing.T) {
	t.Parallel()
	for _, state := range []string{"queued", "running", "ready", "delivering"} {
		t.Run(state, func(t *testing.T) {
			t.Parallel()
			runtime := newControlledRuntime()
			h := newConversationHarness(t, runtime)
			h.provision("alice", "acct-alice")
			input := conversation.EnqueueInput{BotUserID: 999, TelegramUpdateID: 1, TelegramMessageID: requestMessageID(1), PrincipalID: "alice", ChatID: 101, Message: "original request"}
			_, err := h.store.EnqueueConversation(h.ctx, input, conversation.Session{ID: recoverySessionID, PrincipalID: "alice", RuntimeSessionID: recoveryRuntimeSessionID}, recoveryRequestID, nil)
			if err != nil {
				t.Fatal(err)
			}
			if state != "queued" {
				if ok, err := h.store.ClaimConversationRequest(h.ctx, recoveryRequestID); err != nil || !ok {
					t.Fatalf("claim: %v %v", ok, err)
				}
			}
			if state == "ready" || state == "delivering" {
				if ok, err := h.store.SaveConversationResponse(h.ctx, recoveryRequestID, "saved answer", ""); err != nil || !ok {
					t.Fatalf("save: %v %v", ok, err)
				}
			}
			if state == "delivering" {
				if ok, err := h.store.ClaimConversationDelivery(h.ctx, recoveryRequestID); err != nil || !ok {
					t.Fatalf("delivery: %v %v", ok, err)
				}
			}
			h.start()
			want := "saved answer"
			if state == "queued" {
				call := receive(t, h.ctx, runtime.calls)
				if call.request.Message != input.Message {
					t.Fatal("queued request changed")
				}
				call.answer <- agentruntime.RunResult{Response: "queued answer"}
				want = "queued answer"
			}
			if state == "running" {
				want = localetest.English(conversation.InterruptedReply)
			}
			h.wantReply(101, 1, want)
			h.waitState(1, "delivered")
			h.push(textUpdate(2, 101, "follow up"))
			call := receive(t, h.ctx, runtime.calls)
			if call.request.Message != "follow up" {
				t.Fatalf("replayed model work after restart: %+v", call.request)
			}
			if call.request.SessionID != recoveryRuntimeSessionID {
				t.Fatalf("recovery after %s continued in session %q, want %q", state, call.request.SessionID, recoveryRuntimeSessionID)
			}
			call.answer <- agentruntime.RunResult{Response: "follow up answer"}
			h.wantReply(101, 2, "follow up answer")
			h.waitState(2, "delivered")
		})
	}
}

func TestConversationDeliveryFailuresAndUnicodeChunks(t *testing.T) {
	t.Parallel()
	for _, status := range []int{http.StatusInternalServerError, http.StatusForbidden} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			t.Parallel()
			runtime := newControlledRuntime()
			h := newConversationHarnessWithOptions(t, runtime, harnessOptions{deliveryRetry: 100 * time.Millisecond})
			h.provision("alice", "acct-alice")
			h.sendStatuses = []int{status}
			h.start()
			h.push(textUpdate(1, 101, "answer"))
			call := receive(t, h.ctx, runtime.calls)
			call.answer <- agentruntime.RunResult{Response: "model answer"}
			if first := h.nextMessage(); first.status != status || first.replyTo != requestMessageID(1) || first.text != "model answer" {
				t.Fatalf("first attempt = %+v", first)
			}
			if status == http.StatusForbidden {
				h.waitState(1, "cancelled")
			} else {
				h.wantReply(101, 1, "model answer")
				h.waitState(1, "delivered")
			}
			h.push(textUpdate(2, 101, "next"))
			call = receive(t, h.ctx, runtime.calls)
			if call.request.Message != "next" {
				t.Fatal("delivery retried the model request")
			}
			answer := strings.Repeat("😀", 8001)
			call.answer <- agentruntime.RunResult{Response: answer}
			var joined strings.Builder
			for index := range 3 {
				chunk := h.nextMessage()
				if chunk.chatID != 101 || !utf8.ValidString(chunk.text) || utf8.RuneCountInString(chunk.text) > 4000 {
					t.Fatalf("invalid Telegram chunk: chat=%d runes=%d", chunk.chatID, utf8.RuneCountInString(chunk.text))
				}
				wantQuote := int64(0)
				if index == 0 {
					wantQuote = requestMessageID(2)
				}
				if chunk.replyTo != wantQuote {
					t.Fatalf("chunk %d quotes message %d, want %d", index, chunk.replyTo, wantQuote)
				}
				joined.WriteString(chunk.text)
			}
			if joined.String() != answer {
				t.Fatal("chunking changed reply content")
			}
			h.waitState(2, "delivered")
		})
	}
}

func TestOutgoingMessagesUseHTMLAndFallBackToPlainText(t *testing.T) {
	t.Parallel()
	const answer = "**Done** on [the page](https://notion.so/p?a=1&b=2): `data_source_id` a & b <now>"
	const formatted = `<b>Done</b> on <a href="https://notion.so/p?a=1&amp;b=2">the page</a>: <code>data_source_id</code> a &amp; b &lt;now&gt;`
	t.Run("rendered", func(t *testing.T) {
		t.Parallel()
		runtime := newControlledRuntime()
		h := newConversationHarness(t, runtime)
		h.provision("alice", "acct-alice")
		h.start()
		h.push(textUpdate(1, 101, "answer"))
		call := receive(t, h.ctx, runtime.calls)
		call.answer <- agentruntime.RunResult{Response: answer}
		message := h.nextMessage()
		if message.parseMode != "HTML" || message.text != formatted {
			t.Fatalf("message = %+v, want %q with parse mode HTML", message, formatted)
		}
		h.waitState(1, "delivered")
	})
	t.Run("refused entities", func(t *testing.T) {
		t.Parallel()
		runtime := newControlledRuntime()
		h := newConversationHarness(t, runtime)
		h.provision("alice", "acct-alice")
		h.sendStatuses = []int{http.StatusBadRequest}
		h.sendReason = "Bad Request: can't parse entities: Unsupported start tag"
		h.start()
		h.push(textUpdate(1, 101, "answer"))
		call := receive(t, h.ctx, runtime.calls)
		call.answer <- agentruntime.RunResult{Response: answer}
		if refused := h.nextMessage(); refused.parseMode != "HTML" || refused.text != formatted {
			t.Fatalf("first attempt = %+v, want the rendered message", refused)
		}
		retry := h.nextMessage()
		if retry.parseMode != "" || retry.text != answer || retry.replyTo != requestMessageID(1) {
			t.Fatalf("retry = %+v, want the plain text quoting the request", retry)
		}
		h.waitState(1, "delivered")
		if sent := h.sentTexts(); len(sent) != 2 {
			t.Fatalf("sent %q, want exactly one plain-text retry", sent)
		}
	})
}

func TestBusyWhileResponseIsBeingDelivered(t *testing.T) {
	t.Parallel()
	runtime := newControlledRuntime()
	h := newConversationHarness(t, runtime)
	gate := make(chan struct{})
	h.sendGate = gate
	h.provision("alice", "acct-alice")
	h.start()
	h.push(textUpdate(1, 101, "first"))
	call := receive(t, h.ctx, runtime.calls)
	call.answer <- agentruntime.RunResult{Response: "first answer"}
	h.wantReply(101, 1, "first answer")
	h.waitState(1, "delivering")
	h.push(textUpdate(2, 101, "second"))
	message := h.nextMessage()
	if message.text != localetest.English(conversation.BusyReply) || message.replyTo != requestMessageID(2) {
		t.Fatalf("during delivery got %+v, want busy reply quoting the second request", message)
	}
	close(gate)
	h.waitState(1, "delivered")
	h.waitOffset(3)
	h.stop()
	select {
	case call := <-runtime.calls:
		t.Fatalf("message during delivery was enqueued: %s", fmt.Sprint(call.request))
	default:
	}
}

func TestBotCommandsRegisteredOnceAtStartup(t *testing.T) {
	t.Parallel()
	h := newConversationHarness(t, newControlledRuntime())
	h.start()
	want := []string{"cancel", "collections", "export", "jobs", "memory", "model", "new", "projects", "restore", "sessions", "settings", "usage", "why"}
	for _, wantScope := range [][]string{nil, {`{"type":"all_private_chats"}`}} {
		registration := receive(t, h.ctx, h.registrations)
		if !slices.Equal(registration.scope, wantScope) {
			t.Fatalf("registration scope = %v, want %v", registration.scope, wantScope)
		}
		if len(registration.commands) != len(want) {
			t.Fatalf("registered %+v, want %v", registration.commands, want)
		}
		for index, command := range registration.commands {
			if command.Command != want[index] || command.Description == "" {
				t.Fatalf("command %d = %+v, want %q with a description", index, command, want[index])
			}
		}
	}
	h.push(textUpdate(1, 101, "/status"), textUpdate(2, 101, "/privacy"))
	h.wantStatusReply(101, 1)
	h.wantReply(101, 2, privacyLines(localetest.English(AttachmentPrivacyLine), localetest.English(SchedulePrivacyLine), localetest.English(VoicePrivacyLine), localetest.English(MemoryPrivacyLine)))
	h.waitOffset(3)
	select {
	case extra := <-h.registrations:
		t.Fatalf("registered again while polling: %+v", extra)
	default:
	}
}

func TestBotCommandRegistrationFailureKeepsPolling(t *testing.T) {
	t.Parallel()
	h := newConversationHarness(t, newControlledRuntime())
	h.commandStatus = http.StatusInternalServerError
	h.start()
	receive(t, h.ctx, h.registrations)
	receive(t, h.ctx, h.registrations)
	h.push(textUpdate(1, 101, "/status"))
	h.wantStatusReply(101, 1)
	logs := h.logs.String()
	if !strings.Contains(logs, "telegram.commands.register_failed") {
		t.Fatalf("registration failure was not logged: %s", logs)
	}
	if strings.Contains(logs, "test-token") {
		t.Fatal("logs contain the Telegram token")
	}
}
