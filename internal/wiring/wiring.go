// Package wiring builds the application's services and connects them, everything except the
// Telegram service, which is built on top. Production and the Telegram tests both build through it,
// so the tests run the services production runs, wired the way production wires them.
package wiring

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/vladar107/home-ai-assistant/internal/approval"
	"github.com/vladar107/home-ai-assistant/internal/approval/withdrawal"
	"github.com/vladar107/home-ai-assistant/internal/attachment"
	"github.com/vladar107/home-ai-assistant/internal/chart"
	"github.com/vladar107/home-ai-assistant/internal/chatgpt"
	"github.com/vladar107/home-ai-assistant/internal/collection"
	"github.com/vladar107/home-ai-assistant/internal/config"
	"github.com/vladar107/home-ai-assistant/internal/connection"
	"github.com/vladar107/home-ai-assistant/internal/connectors/assistantmail"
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
	conversationlanguage "github.com/vladar107/home-ai-assistant/internal/conversation/language"
	"github.com/vladar107/home-ai-assistant/internal/delivery"
	"github.com/vladar107/home-ai-assistant/internal/events"
	"github.com/vladar107/home-ai-assistant/internal/export"
	"github.com/vladar107/home-ai-assistant/internal/exposure"
	"github.com/vladar107/home-ai-assistant/internal/identity"
	"github.com/vladar107/home-ai-assistant/internal/imagegen"
	"github.com/vladar107/home-ai-assistant/internal/intake"
	"github.com/vladar107/home-ai-assistant/internal/integration"
	"github.com/vladar107/home-ai-assistant/internal/judgment"
	userlocation "github.com/vladar107/home-ai-assistant/internal/location"
	"github.com/vladar107/home-ai-assistant/internal/looseend"
	usermemory "github.com/vladar107/home-ai-assistant/internal/memory"
	"github.com/vladar107/home-ai-assistant/internal/modelcatalog"
	"github.com/vladar107/home-ai-assistant/internal/module"
	"github.com/vladar107/home-ai-assistant/internal/outbox"
	"github.com/vladar107/home-ai-assistant/internal/parcel"
	"github.com/vladar107/home-ai-assistant/internal/project"
	"github.com/vladar107/home-ai-assistant/internal/provenance"
	"github.com/vladar107/home-ai-assistant/internal/reaction"
	"github.com/vladar107/home-ai-assistant/internal/research"
	"github.com/vladar107/home-ai-assistant/internal/routes"
	agentruntime "github.com/vladar107/home-ai-assistant/internal/runtime"
	"github.com/vladar107/home-ai-assistant/internal/schedule"
	"github.com/vladar107/home-ai-assistant/internal/searchcheck"
	"github.com/vladar107/home-ai-assistant/internal/store/sqlite"
	"github.com/vladar107/home-ai-assistant/internal/task"
	"github.com/vladar107/home-ai-assistant/internal/thread"
	"github.com/vladar107/home-ai-assistant/internal/tools"
	"github.com/vladar107/home-ai-assistant/internal/transit"
	"github.com/vladar107/home-ai-assistant/internal/trip"
	"github.com/vladar107/home-ai-assistant/internal/turn"
	"github.com/vladar107/home-ai-assistant/internal/turnstate"
	"github.com/vladar107/home-ai-assistant/internal/watch"
)

// Telemetry is what the assembled services record.
type Telemetry interface {
	conversation.Telemetry
	tools.Telemetry
	approval.Telemetry
	reaction.Telemetry
	usermemory.Telemetry
	searchcheck.Telemetry
	schedule.Telemetry
	task.Telemetry
	watch.Telemetry
	events.Telemetry
	web.Telemetry
	flights.Telemetry
	assistantmail.Telemetry
	chart.Telemetry
	history.Telemetry
	mcp.Telemetry
	judgment.Recorder
	// ZeroRareOutcomes and ZeroWatchOutcomes create the series of outcomes that may not happen for
	// a long time, so they read zero rather than nothing.
	ZeroRareOutcomes(ctx context.Context, principals, turnErrorKinds, reactions, feedbackClasses []string)
	ZeroWatchOutcomes(ctx context.Context, principals, kinds []string)
}

// Chat is the chat the assistant talks to its users through: the Telegram client.
type Chat interface {
	conversation.Deliverer
	conversation.PhotoDeliverer
	connection.Deliverer
	approval.Deliverer
	delivery.Documents
	reaction.Reactor
}

// TripNotices sends trip cards and notices and keeps each planned trip's tab.
type TripNotices interface {
	trip.Tabs
	trip.CardSender
	trip.Sender
	trip.Destinations
}

// TabServices are the tabs the services deliver into: where scheduled runs and watch alerts go,
// where a tab's first reply names it, where trip notices go, and what keeps each project's and each
// agent watch's tab.
type TabServices struct {
	Feeds   thread.Feeds
	Replies conversation.TabReplies
	Trips   TripNotices
	// Projects keeps each project's tab; nil leaves projects without tabs.
	Projects project.Tabs
	// Watches keeps each agent watch's tab; nil leaves watches without tabs of their own.
	Watches watch.Tabs
	// Parcels shows parcel cards and notices; nil leaves Parcels out.
	Parcels parcel.Cards
}

// TabsFactory builds the tab services over what only Build can supply: the engine that names tabs
// and the trip, project, and watch readers.
type TabsFactory func(namer *turn.Engine, trips trip.Reader, projects project.Reader, watches watch.Reader) TabServices

// Inputs is everything Build needs. The connector configurations are nil for a connector the
// operator did not configure; Build fills the fields they leave empty that it knows, such as the
// household time zone and the credentials directory.
type Inputs struct {
	Store *sqlite.Store
	// Registry receives the connectors' modules; nil starts a new one.
	Registry  *module.Registry
	Logger    *slog.Logger
	Telemetry Telemetry
	// Runtime runs the model. Build wraps it in the placeholder layer, nearest the model, unless
	// RuntimeHasPlaceholders says the caller did. Where it implements conversation.Transcripts it
	// also forgets a finished conversation's photos.
	Runtime agentruntime.AgentRuntime
	// RuntimeHasPlaceholders means Runtime already holds PlaceholderRuntime around the model, below
	// a layer of the caller's own that must see real values; only the evaluation harness sets it,
	// for its recorder.
	RuntimeHasPlaceholders bool
	// SessionFiles locates the runtime's session files, for the conversation history tools and the
	// titles in /sessions; nil leaves the history out, for a runtime that keeps no session files.
	SessionFiles history.Directories
	// Sessions removes old runtime sessions of finished runs; nil keeps them.
	Sessions schedule.SessionPruner
	// ModelLists refreshes each connected principal's model list once at startup; nil leaves each
	// list to the principal's next run.
	ModelLists ModelLists

	Chat         Chat
	Reminders    schedule.ReminderDeliverer
	Alerts       watch.Sender
	TaskMessages task.Messenger
	// Events delivers inbound events and shows event source tokens; nil leaves inbound events out.
	Events events.Sender
	// Tabs builds the tab services once the turn engine exists.
	Tabs TabsFactory
	// LooseEnds builds what sends loose end nudges over the loose ends service; nil leaves the Loose
	// ends job out.
	LooseEnds func(*looseend.Service) looseend.Nudger

	Principals []identity.ConfiguredPrincipal
	DataDir    string
	// Zone is the household's IANA time zone.
	Zone string
	Core CoreConfig

	Notion  *notion.Config
	NAS     *nas.Config
	Google  *GoogleConfig
	Web     *web.Config
	NS      *ns.Config
	Flights *flights.Config
	HA      *homeassistant.Config
	Grafana *grafana.Config
	Bus     *bus.Config
	MCP     *mcp.Config
	// AssistantMail is the assistant's own mailbox; nil or disabled leaves it out.
	AssistantMail *AssistantMailConfig
	// ParcelSources maps a principal to the Home Assistant config entry IDs that are theirs; an
	// entry belongs to at most one principal, and an unassigned entry is never read.
	ParcelSources map[string][]string

	// ExtraProviders are tools offered ahead of every other, and WatchEvaluators replace or add the
	// evaluators of their kinds; both are for tests.
	ExtraProviders  []tools.Provider
	WatchEvaluators map[string]watch.Evaluator
	// LooseEndScanner is the scan the Loose ends job runs after its nudges; it is for tests.
	LooseEndScanner looseend.Scanner
	// Researcher runs the Research job's turn in place of the engine; it is for tests.
	Researcher research.Researcher
	// NoConversationLanguage leaves the line naming the conversation's language out of chat turns,
	// so a test compares the message the user sent; it is for tests.
	NoConversationLanguage bool
}

// CoreConfig configures the services every assembly has, and the optional core features.
type CoreConfig struct {
	TurnTimeout time.Duration
	// ScheduledTurnTimeout bounds a scheduled model turn; zero uses TurnTimeout.
	ScheduledTurnTimeout time.Duration
	// TurnZone is the zone of the time line each turn's message starts with; nil leaves the line
	// out. The application uses the household zone.
	TurnZone *time.Location
	// TypingInterval, DraftDelay, and DraftInterval replace the turn indicator's timings; zero
	// keeps the defaults.
	TypingInterval, DraftDelay, DraftInterval time.Duration
	// DeliveryRetryDelay replaces the wait before a conversation lane retries a failed delivery;
	// zero keeps the default.
	DeliveryRetryDelay time.Duration
	// Now is the clock of the conversation, schedules, watches, routes, trips, shared locations,
	// and search checks; nil means time.Now.
	Now func() time.Time
	// ScheduleTick is how often the scheduler looks for due jobs; zero keeps the default.
	ScheduleTick time.Duration
	// ChatModel and TaskModel are the defaults chat turns and background tasks run on. Pictures
	// are generated by ChatModel.Model on the principal's own ChatGPT subscription, and never
	// follow a conversation's choice.
	ChatModel agentruntime.ModelEffort
	TaskModel agentruntime.ModelEffort
	// HeadsUpModel is what the Heads-up job runs on unless it has a model of its own.
	HeadsUpModel agentruntime.ModelEffort
	// ResearchModel is what the daily Research run asks for, falling back as job models do.
	ResearchModel agentruntime.ModelEffort
	// Placeholders hides email addresses and phone numbers from the model behind tokens; false
	// still resolves the tokens the model sends back.
	Placeholders bool
	ChatGPT      chatgpt.Config
	Connection   connection.Config
	Approval     approval.Config
	// TypeSafe turns the safety checks on when it has a key.
	TypeSafe judgment.Config
	// Recent keeps each chat turn's exchange for the guards without TypeSafe's judge; TypeSafe
	// keeps its own.
	Recent *turnstate.Registry
	// Tasks turns background tasks on; nil leaves them off.
	Tasks *task.Config
	// Watches turns watches on.
	Watches bool
	// Location turns shared locations on; nil leaves them off.
	Location *LocationConfig
	// EventBodyTimeout bounds reading a posted event's body, and EventAssessTimeout an event's
	// assessment turn; zero keeps the defaults.
	EventBodyTimeout, EventAssessTimeout time.Duration
}

// LocationConfig configures shared locations and the places connector that names them.
type LocationConfig struct {
	Policy        userlocation.Policy
	PruneInterval time.Duration
	Places        places.Config
}

// GoogleConfig configures the Google accounts and the mail and calendar tools that read them.
type GoogleConfig struct {
	Accounts google.Config
	Mail     gmail.Config
	Calendar calendar.Config
}

// Assembly is what Build built. A service that was not configured is nil.
type Assembly struct {
	// LanguageRestored is told when a restore set a principal's interface language, so their chat's
	// slash menu follows it; the Telegram service, built after the assembly, sets it.
	LanguageRestored func(ctx context.Context, principalID string)
	Registry         *module.Registry
	Switches         *integration.Switches
	Tools            *tools.Broker
	Connections      *connection.Service
	// Models lists the models each principal can choose from; ChatModel and TaskModel are the
	// defaults that choice falls back to.
	Models        *modelcatalog.Catalog
	ChatModel     agentruntime.ModelEffort
	TaskModel     agentruntime.ModelEffort
	ChatGPT       *chatgpt.Client
	Attachments   *attachment.Service
	Outbox        *outbox.Box
	Conversation  *conversation.Service
	Turns         *turn.Engine
	Approvals     *approval.Service
	SearchChecks  *searchcheck.Service
	Scheduler     *schedule.Service
	Tasks         *task.Service
	Watches       *watch.Service
	Notion        *notion.Service
	NAS           *nas.Service
	Google        *google.Service
	Web           *web.Service
	NS            *ns.Service
	Flights       *flights.Service
	HomeAssistant *homeassistant.Service
	Grafana       *grafana.Service
	Bus           *bus.Service
	MCP           *mcp.Service
	AssistantMail *assistantmail.Service
	Routes        *routes.Service
	Locations     *userlocation.Service
	Memory        *usermemory.Service
	Collections   *collection.Service
	Projects      *project.Service
	Intake        *intake.Service
	LooseEnds     *looseend.Service
	Research      *research.Service
	Events        *events.Service
	Why           *provenance.Service
	Trips         *trip.Service
	// TripLoop sends trip notices and starts the checks for news about trips.
	TripLoop *trip.Loop
	// ParcelLoop keeps the parcel cards current; nil while the tabs offer no parcel cards.
	ParcelLoop *parcel.Loop
	// ParcelSources is the Home Assistant side of Parcels, nil without a token or parcel cards.
	ParcelSources parcel.Sources
	// ParcelTools is the parcel tools and the executor of their actions.
	ParcelTools *parcel.Tools
	// Exports gives each user their own data as a signed file and restores it.
	Exports *export.Service
	// SwitchPages are the on/off pages of the registered integrations, in registration order.
	SwitchPages []SwitchSettings

	in           Inputs
	principals   []string
	displayNames map[string]string
	location     *time.Location
	files        *delivery.Service
	exposures    *exposure.Service
	tripState    *tripScanState
	tabs         TabServices
	gmail        *gmail.Service
	watchKinds   map[string]bool
	outcomes     *toolOutcomeLog
	modelLists   *modelListRefresh
	// mailNotices keeps the assistant mailbox's notices for each principal's next turn; nil
	// without the mailbox.
	mailNotices *assistantmail.Notices
}

// Build builds every service and connector the inputs configure and connects them.
func Build(ctx context.Context, in Inputs) (*Assembly, error) {
	switch {
	case in.Store == nil:
		return nil, errors.New("wiring: store is required")
	case in.Logger == nil:
		return nil, errors.New("wiring: logger is required")
	case in.Telemetry == nil:
		return nil, errors.New("wiring: telemetry is required")
	case in.Runtime == nil:
		return nil, errors.New("wiring: model runtime is required")
	case in.Chat == nil || in.Reminders == nil || in.Alerts == nil || in.TaskMessages == nil || in.Tabs == nil:
		return nil, errors.New("wiring: the chat and its senders are required")
	case len(in.Principals) == 0:
		return nil, errors.New("wiring: principals are required")
	case in.DataDir == "":
		return nil, errors.New("wiring: data directory is required")
	}
	location, err := time.LoadLocation(in.Zone)
	if err != nil || in.Zone == "" {
		return nil, fmt.Errorf("load household time zone: %w", cmp.Or(err, errors.New("zone is required")))
	}
	if in.Core.Now != nil {
		in.Store.SetClock(in.Core.Now)
	}
	if !in.RuntimeHasPlaceholders {
		in.Runtime = PlaceholderRuntime(in.Store, in.Runtime, in.Core.Placeholders, in.Logger)
	}
	a := &Assembly{
		Registry:     cmp.Or(in.Registry, module.NewRegistry()),
		in:           in,
		displayNames: make(map[string]string, len(in.Principals)),
		location:     location,
		watchKinds:   make(map[string]bool),
	}
	for _, principal := range in.Principals {
		a.principals = append(a.principals, principal.ID)
		a.displayNames[principal.ID] = principal.DisplayName
	}
	if err := a.buildCore(ctx); err != nil {
		return nil, err
	}
	if err := a.buildConnectors(ctx); err != nil {
		return nil, err
	}
	if err := a.buildExports(); err != nil {
		return nil, err
	}
	if err := a.registerTestWatches(ctx); err != nil {
		return nil, err
	}
	return a, nil
}

// Steps are the conversation and the services it runs on, in the order they start; the modules in
// Registry are the caller's.
func (a *Assembly) Steps() []Step {
	steps := []Step{
		{Name: "model connections", Start: a.Connections.Start, Shutdown: a.Connections.Shutdown},
		{Name: "tool outcome counts", Start: a.outcomes.Start, Shutdown: a.outcomes.Shutdown},
		{Name: "approvals", Start: a.Approvals.Start, Shutdown: a.Approvals.Shutdown},
		{Name: "conversation service", Start: a.Conversation.Start, Shutdown: a.Conversation.Shutdown},
		{Name: "scheduler", Start: a.Scheduler.Start, Shutdown: a.Scheduler.Shutdown},
		{Name: "reply provenance", Start: func(context.Context) error { return nil }, Shutdown: a.Why.Shutdown},
		{Name: "turn traces", Start: func(context.Context) error { return nil }, Shutdown: a.Turns.Shutdown},
	}
	if a.Tasks != nil {
		steps = append(steps, Step{Name: "background tasks", Start: a.Tasks.Start, Shutdown: a.Tasks.Shutdown})
	}
	if a.Events != nil {
		steps = append(steps, Step{Name: "inbound events", Start: a.Events.Start, Shutdown: a.Events.Shutdown})
	}
	if a.modelLists != nil {
		steps = append(steps, Step{Name: "model lists", Start: a.modelLists.Start, Shutdown: a.modelLists.Shutdown})
	}
	return steps
}

// Start starts the steps; when one fails, it stops those already started.
func (a *Assembly) Start(ctx context.Context) error {
	var lifecycle Lifecycle
	if err := lifecycle.Start(ctx, a.Steps()...); err != nil {
		return errors.Join(err, lifecycle.Shutdown(ctx))
	}
	return nil
}

// Shutdown stops every step, all at once.
func (a *Assembly) Shutdown(ctx context.Context) error {
	lifecycle := Lifecycle{started: a.Steps()}
	return lifecycle.Shutdown(ctx)
}

// Step is one service the application starts in turn and stops together with the others.
type Step struct {
	Name     string
	Start    func(context.Context) error
	Shutdown func(context.Context) error
}

// Lifecycle remembers the steps it started, so a failed start and the end of the run stop exactly
// those.
type Lifecycle struct {
	started []Step
}

// Start starts the steps in order and stops at the first one that fails, which is not counted as
// started. The steps started before it, in this call or an earlier one, are left for Shutdown.
func (l *Lifecycle) Start(ctx context.Context, steps ...Step) error {
	for _, step := range steps {
		if err := step.Start(ctx); err != nil {
			return fmt.Errorf("start %s: %w", step.Name, err)
		}
		l.started = append(l.started, step)
	}
	return nil
}

// Shutdown stops every started step and runs the other shutdowns, all at once.
func (l *Lifecycle) Shutdown(ctx context.Context, others ...func(context.Context) error) error {
	shutdowns := make([]func(context.Context) error, 0, len(l.started)+len(others))
	for _, step := range l.started {
		shutdowns = append(shutdowns, Labelled("shutdown "+step.Name, step.Shutdown))
	}
	return ShutdownTogether(ctx, append(shutdowns, others...)...)
}

// ShutdownTogether runs every shutdown at once and waits for all of them. Each one cancels its own
// work before it waits, so running them in turn would let one slow service spend the whole budget
// before the next had even been told to stop.
func ShutdownTogether(ctx context.Context, steps ...func(context.Context) error) error {
	errs := make([]error, len(steps))
	var wg sync.WaitGroup
	for i, step := range steps {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[i] = step(ctx)
		}()
	}
	wg.Wait()
	return errors.Join(errs...)
}

// Labelled names the service a shutdown error came from.
func Labelled(label string, shutdown func(context.Context) error) func(context.Context) error {
	return func(ctx context.Context) error {
		if err := shutdown(ctx); err != nil {
			return fmt.Errorf("%s: %w", label, err)
		}
		return nil
	}
}

// buildCore builds the conversation and the services around it. Web access and shared locations
// are registered among them, where the model has always found their tools.
func (a *Assembly) buildCore(ctx context.Context) error {
	in := a.in
	telemetry := in.Telemetry
	connections, err := connection.NewService(in.Core.Connection, in.Store, in.Chat, in.Logger)
	if err != nil {
		return fmt.Errorf("initialize model connections: %w", err)
	}
	telemetry.ZeroRareOutcomes(ctx, a.principals, conversation.TurnErrorKinds(), reaction.Emojis(), conversation.FeedbackClasses())
	switches, err := integration.NewSwitches(in.Store, in.Logger)
	if err != nil {
		return fmt.Errorf("initialize integration switches: %w", err)
	}
	a.Switches = switches
	a.Models = modelcatalog.New(in.Core.Connection.ProfilesDir, in.Core.Connection.Provider)
	if in.ModelLists != nil {
		a.modelLists = &modelListRefresh{lists: in.ModelLists, connections: connections, principals: a.principals, logger: in.Logger}
	}
	a.ChatModel, a.TaskModel = in.Core.ChatModel, in.Core.TaskModel
	broker, err := tools.NewBroker(in.Logger)
	if err != nil {
		return fmt.Errorf("initialize tool broker: %w", err)
	}
	broker.SetTelemetry(telemetry)
	a.outcomes = newToolOutcomeLog(in.Store, in.Logger)
	broker.SetOutcomes(a.outcomes)
	broker.SetSwitches(switches)
	broker.SetPersonalDetails(in.Store)
	a.Tools = broker
	for _, provider := range in.ExtraProviders {
		if err := broker.Register(provider); err != nil {
			return err
		}
	}
	attachments, err := attachment.NewService(attachment.Config{
		Directory: filepath.Join(in.DataDir, "attachments"),
	}, in.Store, in.Logger)
	if err != nil {
		return fmt.Errorf("initialize attachments: %w", err)
	}
	a.Attachments = attachments
	if err := broker.Register(attachments); err != nil {
		return err
	}
	// Pictures and voice use the principal's own subscription, the same one the runtime holds.
	chatGPT, err := chatgpt.New(in.Core.ChatGPT, connections)
	if err != nil {
		return fmt.Errorf("initialize ChatGPT client: %w", err)
	}
	a.ChatGPT = chatGPT
	// Files reach the user through their own private chat, which is the Telegram identity
	// the allowlist already binds to the principal running the turn.
	files, err := delivery.NewService(in.Store, in.Chat, in.Logger)
	if err != nil {
		return fmt.Errorf("initialize file delivery: %w", err)
	}
	a.files = files
	images, err := imagegen.NewService(imagegen.Config{Model: in.Core.ChatModel.Model}, chatGPT, files, attachments, in.Logger)
	if err != nil {
		return fmt.Errorf("initialize image generation: %w", err)
	}
	if err := broker.Register(images); err != nil {
		return fmt.Errorf("register image generation: %w", err)
	}
	cards, err := outbox.New(filepath.Join(in.DataDir, "outbox"))
	if err != nil {
		return fmt.Errorf("initialize outbox: %w", err)
	}
	a.Outbox = cards
	approvalConfig := in.Core.Approval
	if approvalConfig.Now == nil {
		approvalConfig.Now = in.Core.Now
	}
	approvals, err := approval.NewService(approvalConfig, in.Store, in.Chat, in.Logger)
	if err != nil {
		return fmt.Errorf("initialize approvals: %w", err)
	}
	approvals.SetTelemetry(telemetry)
	approvals.SetSwitches(switches)
	approvals.SetWidgets(switches.Toggle(integration.WidgetsSwitch))
	approvals.SetLanguages(in.Store)
	a.Approvals = approvals
	if err := a.register(ctx, Connector{Switch: &SwitchSettings{Switch: integration.WidgetsSwitch}}); err != nil {
		return err
	}
	if err := broker.Register(withdrawal.Provider{Withdrawer: approvals}); err != nil {
		return fmt.Errorf("register approval tools: %w", err)
	}
	reactions, err := reaction.NewProvider(in.Store, in.Chat, telemetry)
	if err != nil {
		return fmt.Errorf("initialize reactions: %w", err)
	}
	if err := broker.Register(reactions); err != nil {
		return fmt.Errorf("register reaction tools: %w", err)
	}
	languages, err := conversationlanguage.NewProvider(in.Store)
	if err != nil {
		return fmt.Errorf("initialize conversation languages: %w", err)
	}
	if err := broker.Register(languages); err != nil {
		return fmt.Errorf("register conversation language tools: %w", err)
	}
	memoryService, err := usermemory.NewService(usermemory.Config{Now: in.Core.Now}, in.Store, approvals, in.Logger)
	if err != nil {
		return fmt.Errorf("initialize memory: %w", err)
	}
	memoryService.SetTelemetry(telemetry)
	memoryService.SetDailyNotes(in.Store, a.location)
	collections, err := collection.NewService(collection.Config{Location: a.location, Now: in.Core.Now}, in.Store, approvals, in.Logger)
	if err != nil {
		return fmt.Errorf("initialize collections: %w", err)
	}
	intakeService, err := intake.NewService(intake.Config{Location: a.location, Now: in.Core.Now}, in.Store, approvals, in.Logger)
	if err != nil {
		return fmt.Errorf("initialize content intake: %w", err)
	}
	exposures, err := exposure.NewService(in.Store, in.Logger)
	if err != nil {
		return fmt.Errorf("initialize exposure: %w", err)
	}
	a.exposures = exposures
	broker.SetTurnExposure(exposures)
	broker.SetTurnPrivacy(exposures)
	approvals.SetExposure(exposures)
	approvals.SetConversations(in.Store, exposures)
	searchChecks, err := searchcheck.NewService(exposures, approvals, in.Logger, in.Core.Now)
	if err != nil {
		return fmt.Errorf("initialize search checks: %w", err)
	}
	searchChecks.SetTelemetry(telemetry)
	a.SearchChecks = searchChecks
	if err := approvals.RegisterExecutor(searchChecks); err != nil {
		return err
	}
	// Interface values stay nil without a key, so no message or reply is kept in memory for nothing.
	var recent conversation.Exchange
	if in.Core.Recent != nil {
		recent = in.Core.Recent
	}
	var toolHint conversation.ToolHinter
	var safetyChecks conversation.SafetyChecks
	if in.Core.TypeSafe.APIKey != "" {
		registry := turnstate.New(nil)
		broker.SetExposure(registry)
		recent = registry
		judgeConfig := in.Core.TypeSafe
		judgeConfig.Logger, judgeConfig.Telemetry = in.Logger, telemetry
		judge, err := judgment.NewClient(judgeConfig)
		if err != nil {
			return fmt.Errorf("initialize TypeSafe client: %w", err)
		}
		typeSafe := judgment.NewOptIn(switches)
		screener := judgment.NewScreener(judge, typeSafe, registry)
		broker.SetScreener(screener)
		memoryService.SetScreener(screener)
		intakeService.SetScreener(screener)
		intents := judgment.NewIntentChecker(judge, typeSafe, registry, registry)
		approvals.SetIntentChecker(intents)
		approvals.SetIntentGate(intents)
		searchChecks.SetJudge(judgment.NewSearchJudge(judge, typeSafe, registry, registry))
		toolHint = judgment.NewToolHinter(judge, typeSafe, hintRoutes{repository: in.Store})
		safetyChecks = typeSafe
		if err := a.register(ctx, Connector{Switch: &SwitchSettings{Switch: judgment.OptInSwitch}}); err != nil {
			return err
		}
	}
	var trains transit.Trips
	if in.NS != nil {
		a.NS, err = ns.NewService(*in.NS, switches, in.Logger)
		if err != nil {
			return fmt.Errorf("initialize NS connector: %w", err)
		}
		trains = a.NS
	}
	if in.Flights != nil {
		flightsConfig := *in.Flights
		flightsConfig.Zone = cmp.Or(flightsConfig.Zone, a.location)
		if flightsConfig.Now == nil {
			flightsConfig.Now = in.Core.Now
		}
		a.Flights, err = flights.NewService(flightsConfig, in.Store, switches, in.Logger)
		if err != nil {
			return fmt.Errorf("initialize flight status connector: %w", err)
		}
		a.Flights.SetTelemetry(telemetry)
	}
	var webSearch turn.WebSearch
	if in.Web != nil {
		webConfig := *in.Web
		webConfig.Location = cmp.Or(webConfig.Location, a.location)
		webConfig.Cards = cards
		if trains != nil {
			webConfig.Trains = trains
		}
		webService, err := web.NewService(webConfig, switches, in.Logger)
		if err != nil {
			return fmt.Errorf("initialize web connector: %w", err)
		}
		webService.SetTelemetry(telemetry)
		webService.SetExposure(exposures)
		if err := a.register(ctx, Connector{Module: webService, Tools: []tools.Provider{webService}, Switch: &SwitchSettings{Switch: web.Switch}}); err != nil {
			return err
		}
		a.Web = webService
		webSearch = webService
	}
	var turnLocations turn.Locations
	if in.Core.Location != nil {
		placesService, err := places.NewService(in.Core.Location.Places, in.Logger)
		if err != nil {
			return fmt.Errorf("initialize places connector: %w", err)
		}
		if err := a.register(ctx, Connector{Module: placesService, Tools: []tools.Provider{placesService}}); err != nil {
			return err
		}
		locationService, err := userlocation.NewService(userlocation.Config{
			Policy:        in.Core.Location.Policy,
			PruneInterval: in.Core.Location.PruneInterval,
			Describer:     placesService,
			Zone:          a.location,
			Now:           in.Core.Now,
		}, in.Store, in.Logger)
		if err != nil {
			return fmt.Errorf("initialize locations: %w", err)
		}
		if err := a.register(ctx, Connector{Module: locationService, Tools: []tools.Provider{locationService}, Executor: locationService}); err != nil {
			return err
		}
		a.Locations = locationService
		turnLocations = locationService
		if a.Web != nil {
			a.Web.SetSavedPlaces(webPlaces{locations: locationService})
		}
	}
	tripReader := trip.NewReader(in.Store, in.Core.Now)
	routeSection := routes.NewPromptSection(in.Store, in.Logger)
	watchSection := watch.NewPromptSection(in.Store, in.Logger)
	engine, err := turn.New(turn.Config{
		TurnTimeout:            in.Core.TurnTimeout,
		ScheduledTurnTimeout:   in.Core.ScheduledTurnTimeout,
		Location:               in.Core.TurnZone,
		Now:                    in.Core.Now,
		DisplayNames:           a.displayNames,
		NoConversationLanguage: in.NoConversationLanguage,
		Memory:                 memoryService,
		Sections:               []turn.Section{memoryService, schedule.NewPromptSection(in.Store, in.Zone, in.Logger), routeSection, watchSection},
		ScheduledSections:      []turn.Section{routeSection, watchSection},
		WebSearch:              webSearch,
		SearchChecks:           searchChecks,
		Exposure:               exposures,
		Locations:              turnLocations,
		Trips:                  tripReader,
		Collections:            collections,
		Traces:                 in.Store,
	}, in.Runtime, connections, broker, in.Logger, telemetry)
	if err != nil {
		return fmt.Errorf("initialize turn engine: %w", err)
	}
	a.Turns = engine
	projectReader := project.NewReader(in.Store, a.location, in.Core.Now)
	tabs := in.Tabs(engine, tripReader, projectReader, watch.NewReader(in.Store))
	a.tabs = tabs
	// Scheduled runs reach only the owner's own chat, resolved from the allowlist at delivery.
	scheduler, err := schedule.NewService(schedule.Config{
		Zone: in.Zone, TickInterval: in.Core.ScheduleTick, Now: in.Core.Now,
		Cards: cards, Photos: in.Chat, Reminders: in.Reminders, Sessions: in.Sessions,
		Travel: trip.NewTravel(in.Store), Telemetry: telemetry, SafetyChecks: safetyChecks,
		Feeds: tabs.Feeds, Models: a.Models, Usage: a.ChatGPT, ChatModel: a.ChatModel, TaskModel: a.TaskModel, HeadsUpModel: in.Core.HeadsUpModel,
		Projects: projectReader, Traces: in.Store, Placeholders: in.Store, Languages: in.Store,
	}, in.Store, in.Store, in.Chat, approvals, in.Logger)
	if err != nil {
		return fmt.Errorf("initialize scheduler: %w", err)
	}
	a.Scheduler = scheduler
	if err := scheduler.RegisterAnchor(schedule.AnchorTrip, trip.NewAnchors(in.Store)); err != nil {
		return err
	}
	if a.Locations != nil {
		if err := scheduler.RegisterAnchor(schedule.AnchorPlace, placeAnchors{locations: a.Locations}); err != nil {
			return err
		}
	}
	tripService, err := trip.NewService(trip.Config{Now: in.Core.Now, Tabs: tabs.Trips}, in.Store, trip.NewScheduleReminders(scheduler), in.Logger)
	if err != nil {
		return fmt.Errorf("initialize trips: %w", err)
	}
	a.Trips = tripService
	projects, err := project.NewService(project.Config{
		Now: in.Core.Now, Tabs: tabs.Projects, Jobs: in.Store, Collections: in.Store,
	}, in.Store, approvals, in.Logger)
	if err != nil {
		return fmt.Errorf("initialize projects: %w", err)
	}
	var conversationHistory conversation.History
	// The weekly review reads the replies the user marked 👎 from the same files.
	var exchanges usermemory.Exchanges
	// The daily notes read each day's messages from them too; without them every run is quiet.
	var days usermemory.DayReader
	// The user's own messages are kept nowhere else, so without the files trip messages stay English.
	var written trip.Messages
	if in.SessionFiles != nil {
		reader, err := history.NewService(in.Store, in.SessionFiles, placeholderText{vault: placeholderVault{store: in.Store}}, a.location, telemetry)
		if err != nil {
			return fmt.Errorf("initialize conversation history: %w", err)
		}
		if err := broker.Register(reader); err != nil {
			return err
		}
		conversationHistory, exchanges, written, days = reader, reader, reader, reader
	}
	notices := conversation.Notices{approvals}
	// Trip updates are written by a model from mail and web pages, so a turn told of one has read
	// outside content; only the next turn in the trip's tab is told of it. Flight messages are
	// written by code from the provider's data, so a turn told of one has not. The loop that sends
	// them is built later.
	tripUpdateNotices, flightNotices := trip.NewUpdateNotices(tabs.Trips), trip.NewFlightNotices()
	notices = append(notices, conversation.OutsideNotice{Notice: tripUpdateNotices}, flightNotices)
	if in.AssistantMail != nil && in.AssistantMail.Mailbox.Enabled {
		// A mail notice shows strangers' names and subjects, so a turn told of one has read outside
		// content. The mailbox that sends them is built with the connectors.
		a.mailNotices = assistantmail.NewNotices()
		notices = append(notices, conversation.OutsideNotice{Notice: a.mailNotices})
	}
	var reports conversation.Reports = scheduler
	if in.Core.Tasks != nil {
		taskConfig := *in.Core.Tasks
		taskConfig.Cards, taskConfig.Photos = cards, in.Chat
		taskConfig.TaskModel, taskConfig.ChatModel = a.TaskModel, a.ChatModel
		taskConfig.Models, taskConfig.Usage = a.Models, a.ChatGPT
		taskConfig.Proposer, taskConfig.Exposure, taskConfig.Telemetry, taskConfig.Traces = approvals, exposures, telemetry, in.Store
		taskConfig.Runner = engine
		tasks, err := task.NewService(taskConfig, in.Store, in.Store, in.TaskMessages, in.Chat, in.Logger)
		if err != nil {
			return fmt.Errorf("initialize background tasks: %w", err)
		}
		if err := broker.Register(tasks); err != nil {
			return err
		}
		if err := approvals.RegisterExecutor(tasks); err != nil {
			return err
		}
		notices = append(notices, conversation.OutsideNotice{Notice: tasks})
		a.Tasks = tasks
	}
	if in.Core.Watches {
		// Alerts reach only the owner's own chat, resolved from the allowlist at delivery.
		watches, err := watch.NewService(watch.Config{Zone: in.Zone, Now: in.Core.Now, Travel: trip.NewTravel(in.Store), Telemetry: telemetry, Rewriter: engine, Languages: in.Store, Feeds: tabs.Feeds, Tabs: tabs.Watches, Traces: in.Store}, in.Store, in.Store, in.Alerts, approvals, in.Logger)
		if err != nil {
			return fmt.Errorf("initialize watches: %w", err)
		}
		if err := a.Registry.Register(watches); err != nil {
			return err
		}
		if err := broker.Register(watches); err != nil {
			return err
		}
		if err := approvals.RegisterExecutor(watches); err != nil {
			return err
		}
		// Alerts are written by code from transit data and Home Assistant names and states, which
		// no tool marks as outside content, so retelling one does not withhold search or make
		// home actions wait. An agent watch's alert is written by a model from web pages or mail,
		// so it reaches the next turn as outside content, like a scheduled report.
		notices = append(notices, watches, conversation.OutsideNotice{Notice: watches.AgentNotices()})
		// A reply to an alert quotes it, marked as the alert's own content is.
		reports = conversation.ReportSources{scheduler, watches}
		// A job's condition is checked by the evaluator of its kind of watch.
		scheduler.SetConditions(watches)
		a.Watches = watches
	}
	if in.Events != nil {
		// Events reach only their source's owner, in the owner's own chat resolved from the
		// allowlist at delivery, and are assessed on the owner's own subscription.
		eventsService, err := events.NewService(events.Config{
			Now: in.Core.Now, Location: a.location, BodyTimeout: in.Core.EventBodyTimeout, AssessTimeout: in.Core.EventAssessTimeout, Feeds: tabs.Feeds, Telemetry: telemetry, Traces: in.Store,
		}, in.Store, in.Store, in.Events, engine, in.Logger)
		if err != nil {
			return fmt.Errorf("initialize inbound events: %w", err)
		}
		if err := broker.Register(eventsService); err != nil {
			return err
		}
		// Event text is written by the user's systems, which may repeat text from anywhere, so a
		// turn told of a delivered event has read outside content.
		notices = append(notices, conversation.OutsideNotice{Notice: eventsService})
		a.Events = eventsService
	}
	var transcripts conversation.Transcripts
	if runtime, ok := in.Runtime.(conversation.Transcripts); ok {
		transcripts = runtime
	}
	conversationService, err := conversation.NewService(
		conversation.Config{
			Engine:        engine,
			ChatModel:     a.ChatModel,
			TaskModel:     a.TaskModel,
			Models:        a.Models,
			Languages:     in.Store,
			Conversations: in.Store,
			// The engine writes a chat turn's trace off the reply's path and holds a link until it is written.
			Traces:             engine,
			FollowUp:           approvals,
			Notice:             notices,
			Reports:            reports,
			Attachments:        attachments,
			Transcripts:        transcripts,
			Cards:              cards,
			Photos:             in.Chat,
			Recent:             recent,
			ToolHint:           toolHint,
			SafetyChecks:       safetyChecks,
			Now:                in.Core.Now,
			Memory:             memoryService,
			Exposure:           exposures,
			History:            conversationHistory,
			Reactions:          reactions,
			TabReplies:         tabs.Replies,
			Projects:           projectReader,
			TypingInterval:     in.Core.TypingInterval,
			DraftDelay:         in.Core.DraftDelay,
			DraftInterval:      in.Core.DraftInterval,
			DeliveryRetryDelay: in.Core.DeliveryRetryDelay,
		},
		in.Store,
		in.Chat,
		in.Logger,
		telemetry,
	)
	if err != nil {
		return fmt.Errorf("initialize conversation service: %w", err)
	}
	if err := scheduler.Register(scheduler.ModelTurn(engine)); err != nil {
		return err
	}
	if err := scheduler.Register(schedule.Reminder(scheduler.Now)); err != nil {
		return err
	}
	if err := broker.Register(scheduler); err != nil {
		return err
	}
	if err := approvals.RegisterExecutor(scheduler); err != nil {
		return err
	}
	if err := broker.Register(memoryService); err != nil {
		return err
	}
	if err := approvals.RegisterExecutor(memoryService); err != nil {
		return err
	}
	a.Memory = memoryService
	if err := broker.Register(collections); err != nil {
		return err
	}
	if err := approvals.RegisterExecutor(collections); err != nil {
		return err
	}
	a.Collections = collections
	if err := broker.Register(projects); err != nil {
		return err
	}
	if err := approvals.RegisterExecutor(projects); err != nil {
		return err
	}
	a.Projects = projects
	if err := broker.Register(intakeService); err != nil {
		return err
	}
	if err := approvals.RegisterExecutor(intakeService); err != nil {
		return err
	}
	a.Intake = intakeService
	tripTools, err := trip.NewTools(trip.ToolsConfig{Zone: scheduler.DefaultZone()}, tripService, approvals, in.Logger)
	if err != nil {
		return fmt.Errorf("initialize trip tools: %w", err)
	}
	if err := broker.Register(tripTools); err != nil {
		return err
	}
	if err := approvals.RegisterExecutor(tripTools); err != nil {
		return err
	}
	a.tripState = &tripScanState{schedules: scheduler, web: webSearch}
	tripTools.SetScanState(a.tripState)
	tripLanguage, err := trip.NewLanguage(tabs.Trips, written, engine, in.Store, in.Logger)
	if err != nil {
		return fmt.Errorf("initialize trip language: %w", err)
	}
	tripLanguage.SetLanguages(in.Store)
	tripSender := tripLanguage.Sender(tabs.Trips)
	tripUpdates, err := trip.NewUpdates(trip.UpdatesConfig{Zone: a.location, Now: in.Core.Now, Language: tripLanguage, Scans: a.tripState, Arrived: parcelExtractor{engine}},
		in.Store, in.Store, tripScanChecker{engine}, a.tripState, tripSender, tripUpdateNotices, in.Logger)
	if err != nil {
		return fmt.Errorf("initialize trip updates: %w", err)
	}
	if err := scheduler.Register(trip.ScanJobType(tripScanChecker{engine}, in.Store, a.tripState, tripService, in.Store, tabs.Trips, tripSender, tripUpdates, scheduler.Now, in.Logger)); err != nil {
		return err
	}
	paused := []trip.Paused{scheduler}
	if a.Watches != nil {
		paused = append(paused, a.Watches)
	}
	loopConfig := trip.LoopConfig{Now: in.Core.Now, Updates: tripUpdates}
	if a.Flights != nil {
		// Flight messages are rewritten without their source line, which follows untranslated, so
		// they go to the tabs as they are.
		loopConfig.Flights, err = trip.NewFlights(trip.FlightsConfig{Now: in.Core.Now, Language: tripLanguage, Attribution: flights.Attribution},
			in.Store, in.Store, in.Store, tripFlights{service: a.Flights}, a.tripState, tabs.Trips, flightNotices, in.Logger)
		if err != nil {
			return fmt.Errorf("initialize flight tracking: %w", err)
		}
	}
	tripLoop, err := trip.NewLoop(loopConfig, tripService, paused, tripSender, in.Logger)
	if err != nil {
		return fmt.Errorf("initialize trip loop: %w", err)
	}
	if err := a.Registry.Register(tripLoop); err != nil {
		return err
	}
	a.TripLoop = tripLoop
	if err := a.buildLooseEndTools(ctx); err != nil {
		return err
	}
	reviewJob, err := memoryService.ReviewJobType(usermemory.ReviewConfig{
		Checker: reviewChecker{engine: engine, model: a.ChatModel}, Signals: in.Store, Exchanges: exchanges,
		Offers: approvals, Chats: in.Store, Tasks: reviewTasks{a: a}, Details: in.Store,
	})
	if err != nil {
		return fmt.Errorf("initialize the weekly review: %w", err)
	}
	if err := scheduler.Register(reviewJob); err != nil {
		return err
	}
	dailyNotesJob, err := memoryService.DailyNotesJobType(usermemory.DailyNotesConfig{
		Checker: reviewChecker{engine: engine, model: a.ChatModel}, Notes: in.Store, Days: days, Jobs: scheduler, Now: scheduler.Now,
	})
	if err != nil {
		return fmt.Errorf("initialize the daily notes: %w", err)
	}
	if err := scheduler.Register(dailyNotesJob); err != nil {
		return err
	}
	if err := a.buildDutchPhrase(engine); err != nil {
		return fmt.Errorf("initialize the Dutch phrase: %w", err)
	}
	// The inbox check reads mail on the principal's own subscription with read-only tools, and code
	// offers what it found; a nil watch service must reach it as a nil interface.
	inboxConfig := intake.ScanConfig{Checker: tripScanChecker{engine}, Mail: a.tripState, Approvals: in.Store, Offers: approvals, Chats: in.Store, Reminders: scheduler, Details: in.Store}
	if a.Watches != nil {
		inboxConfig.Watches = a.Watches
	}
	inboxJob, err := intakeService.ScanJobType(inboxConfig)
	if err != nil {
		return fmt.Errorf("initialize the inbox check: %w", err)
	}
	if err := scheduler.Register(inboxJob); err != nil {
		return err
	}
	if err := a.buildLooseEnds(scheduler); err != nil {
		return err
	}
	if err := a.buildResearch(scheduler); err != nil {
		return err
	}
	if a.Watches != nil {
		agent, err := watch.NewAgentEvaluator(engine, watch.AgentConfig{Now: in.Core.Now, Finished: a.Watches.Wake, Details: in.Store, Logger: in.Logger})
		if err != nil {
			return fmt.Errorf("initialize agent watches: %w", err)
		}
		if err := a.register(ctx, Connector{Watches: map[string]watch.Evaluator{watch.KindAgent: agent}}); err != nil {
			return err
		}
		if a.Web != nil {
			var positions watch.Positions
			if a.Locations != nil {
				positions = sharedPositions{locations: a.Locations}
			}
			weather, err := watch.NewWeatherEvaluator(weatherForecasts{web: a.Web}, positions, in.Core.Now)
			if err != nil {
				return fmt.Errorf("initialize weather watches: %w", err)
			}
			if err := a.register(ctx, Connector{Watches: map[string]watch.Evaluator{watch.KindWeather: weather}}); err != nil {
				return err
			}
		}
		if a.Locations != nil {
			place, err := watch.NewPlaceEvaluator(watchPlaces{locations: a.Locations})
			if err != nil {
				return fmt.Errorf("initialize place watches: %w", err)
			}
			if err := a.register(ctx, Connector{Watches: map[string]watch.Evaluator{watch.KindPlace: place}}); err != nil {
				return err
			}
		}
	}
	if a.Locations != nil {
		// Arrivals and leavings reach only the jobs and watches of the principal whose live share
		// showed them.
		a.Locations.SetPlaceListener(placeEvents{scheduler: scheduler, watches: a.Watches, logger: in.Logger})
		a.Locations.SetPlaceTools(approvals, placeDependents{scheduler: scheduler, watches: a.Watches})
	}
	// An explanation reads only its asker's own traces and runs on their own subscription.
	why, err := provenance.New(provenance.Config{Store: in.Store, Recent: recent, History: exchanges, Explainer: engine, Sender: in.Chat, Logger: in.Logger, Location: a.location})
	if err != nil {
		return fmt.Errorf("initialize reply provenance: %w", err)
	}
	a.Why = why
	a.Connections = connections
	a.Conversation = conversationService
	return nil
}

// buildConnectors builds the connectors the operator configured and the routes and watches that
// read them.
func (a *Assembly) buildConnectors(ctx context.Context) error {
	in := a.in
	if in.Notion != nil {
		notionConfig := *in.Notion
		notionConfig.CredentialsDir = cmp.Or(notionConfig.CredentialsDir, filepath.Join(in.DataDir, "integrations"))
		notionConfig.Location = cmp.Or(notionConfig.Location, a.location)
		if notionConfig.DisplayNames == nil {
			notionConfig.DisplayNames = a.displayNames
		}
		notionService, err := notion.NewService(notionConfig, in.Store, a.Approvals, in.Logger)
		if err != nil {
			return fmt.Errorf("initialize Notion connector: %w", err)
		}
		if err := a.register(ctx, Connector{Module: notionService, Tools: []tools.Provider{notionService}, Executor: notionService}); err != nil {
			return err
		}
		a.Notion = notionService
	}
	if in.NAS != nil {
		nasService, err := nas.NewService(*in.NAS, in.Store, a.Approvals, a.Attachments, a.files, in.Logger)
		if err != nil {
			return fmt.Errorf("initialize NAS connector: %w", err)
		}
		if err := a.register(ctx, Connector{Module: nasService, Tools: []tools.Provider{nasService}, Executor: nasService}); err != nil {
			return err
		}
		a.NAS = nasService
	}
	if in.Google != nil {
		accounts := in.Google.Accounts
		accounts.CredentialsDir = cmp.Or(accounts.CredentialsDir, filepath.Join(in.DataDir, "integrations"))
		googleService, err := google.NewService(accounts, in.Store, in.Logger)
		if err != nil {
			return fmt.Errorf("initialize Google connector: %w", err)
		}
		gmailService, err := gmail.NewService(in.Google.Mail, googleService, in.Logger)
		if err != nil {
			return fmt.Errorf("initialize Gmail connector: %w", err)
		}
		calendarConfig := in.Google.Calendar
		calendarConfig.Location = cmp.Or(calendarConfig.Location, a.location)
		calendarService, err := calendar.NewService(calendarConfig, googleService, in.Logger)
		if err != nil {
			return fmt.Errorf("initialize Calendar connector: %w", err)
		}
		if err := a.register(ctx, Connector{Module: googleService, Tools: []tools.Provider{gmailService, calendarService}}); err != nil {
			return err
		}
		for _, kind := range []string{schedule.AnchorCalendarEvent, schedule.AnchorCalendarMatch} {
			if err := a.Scheduler.RegisterAnchor(kind, calendarService); err != nil {
				return err
			}
		}
		a.tripState.google, a.tripState.gmail, a.tripState.calendar = googleService, gmailService, calendarService
		a.gmail = gmailService
		a.Google = googleService
	}
	if err := a.buildAssistantMail(ctx); err != nil {
		return err
	}
	if a.NS != nil {
		if err := a.register(ctx, Connector{Module: a.NS, Tools: []tools.Provider{a.NS}, Switch: &SwitchSettings{Switch: ns.Switch}}); err != nil {
			return err
		}
	}
	if a.Flights != nil {
		if err := a.register(ctx, Connector{Module: a.Flights, Tools: []tools.Provider{a.Flights}, Switch: &SwitchSettings{Switch: flights.Switch, Unavailable: a.Flights.Unavailable}}); err != nil {
			return err
		}
	}
	if in.HA != nil {
		homeAssistantService, err := homeassistant.NewService(*in.HA, a.Switches, a.Approvals, in.Logger)
		if err != nil {
			return fmt.Errorf("initialize Home Assistant connector: %w", err)
		}
		homeAssistantService.SetExposure(a.exposures)
		if err := a.register(ctx, Connector{
			Module:   homeAssistantService,
			Tools:    []tools.Provider{homeAssistantService},
			Executor: homeAssistantService,
			Watches:  map[string]watch.Evaluator{watch.KindHome: homeAssistantService},
			Switch:   &SwitchSettings{Switch: homeassistant.Switch, Exposure: homeExposure(homeAssistantService)},
		}); err != nil {
			return err
		}
		a.HomeAssistant = homeAssistantService
	}
	if in.Grafana != nil {
		grafanaConfig := *in.Grafana
		grafanaConfig.Location = cmp.Or(grafanaConfig.Location, a.location)
		grafanaService, err := grafana.NewService(grafanaConfig, in.Logger)
		if err != nil {
			return fmt.Errorf("initialize Grafana connector: %w", err)
		}
		if err := a.register(ctx, Connector{
			Module: grafanaService,
			Tools:  []tools.Provider{grafanaService},
			Switch: &SwitchSettings{Switch: grafana.Switch, Allowed: grafanaService.Allowed},
		}); err != nil {
			return err
		}
		a.Grafana = grafanaService
	}
	// Typed nils would hide a missing source, so only the configured ones are passed.
	chartConfig := chart.Config{Images: a.Outbox, Switches: a.Switches, Location: a.location}
	if a.HomeAssistant != nil {
		chartConfig.Home = a.HomeAssistant
	}
	if a.Grafana != nil {
		chartConfig.Metrics = a.Grafana
	}
	charts, err := chart.NewService(chartConfig, in.Logger)
	if err != nil {
		return fmt.Errorf("initialize charts: %w", err)
	}
	charts.SetTelemetry(in.Telemetry)
	if err := a.register(ctx, Connector{Tools: []tools.Provider{charts}}); err != nil {
		return err
	}
	if in.Bus != nil {
		busService, err := bus.NewService(*in.Bus, a.Switches, in.Logger)
		if err != nil {
			return fmt.Errorf("initialize bus connector: %w", err)
		}
		if err := a.register(ctx, Connector{Module: busService, Tools: []tools.Provider{busService}, Switch: &SwitchSettings{Switch: bus.Switch}}); err != nil {
			return err
		}
		a.Bus = busService
	}
	if in.MCP != nil {
		credentials, err := integration.NewCredentials(filepath.Join(in.DataDir, "integrations"))
		if err != nil {
			return fmt.Errorf("initialize MCP credentials: %w", err)
		}
		mcpConfig := *in.MCP
		mcpConfig.Credentials, mcpConfig.Repository, mcpConfig.Switches, mcpConfig.Logger = credentials, in.Store, a.Switches, in.Logger
		mcpConfig.Grants, mcpConfig.Clients = in.Store, in.Store
		mcpConfig.ClientName = mcpClientName
		mcpConfig.Proposer, mcpConfig.Projects = a.Approvals, in.Store
		mcpService, err := mcp.NewService(mcpConfig)
		if err != nil {
			return fmt.Errorf("initialize MCP connector: %w", err)
		}
		mcpService.SetTelemetry(in.Telemetry)
		if err := a.register(ctx, Connector{Module: mcpService, Tools: mcpService.Providers()}); err != nil {
			return err
		}
		for _, executor := range mcpService.Executors() {
			if err := a.Approvals.RegisterExecutor(executor); err != nil {
				return err
			}
		}
		a.MCP = mcpService
	}
	// Typed nils would hide a missing connector, so only the configured ones are passed.
	routeConfig := routes.Config{Location: a.location, Now: in.Core.Now}
	if a.NS != nil {
		routeConfig.Trains = a.NS
	}
	if a.Bus != nil {
		routeConfig.Buses = a.Bus
	}
	routeService, err := routes.NewService(routeConfig, in.Store, a.Approvals, in.Logger)
	if err != nil {
		return fmt.Errorf("initialize routes: %w", err)
	}
	if err := a.register(ctx, Connector{Tools: []tools.Provider{routeService}, Executor: routeService}); err != nil {
		return err
	}
	a.Routes = routeService
	transitWatches, err := a.transitWatches()
	if err != nil {
		return err
	}
	if err := a.register(ctx, Connector{Watches: transitWatches}); err != nil {
		return err
	}
	return a.buildParcels()
}

// mcpClientName is the name an MCP OAuth client registers under, as the published client metadata
// document names it.
const mcpClientName = "Home assistant"

// MCPServicesAvailable reports whether a principal sees the Services page: they may use a catalog
// server, or they hold an orphan grant that only the page can disconnect. Orphan grants that cannot
// be read are logged and count as none.
func MCPServicesAvailable(service *mcp.Service, servers []config.MCPServer, logger *slog.Logger) func(principalID string) bool {
	return func(principalID string) bool {
		if slices.ContainsFunc(servers, func(server config.MCPServer) bool { return server.Allows(principalID) }) {
			return true
		}
		ctx := context.Background()
		orphans, err := service.OrphanGrants(ctx, principalID)
		if err != nil {
			logger.WarnContext(ctx, "mcp.oauth.orphans.unreadable", "principal_id", principalID, "error", err)
			return false
		}
		return len(orphans) > 0
	}
}

// transitWatches are the kinds of watch the configured transit connectors can check; each check
// still runs under its owner's own trains or buses switch.
func (a *Assembly) transitWatches() (map[string]watch.Evaluator, error) {
	if a.NS == nil && a.Bus == nil {
		return nil, nil
	}
	// A nil connector must reach the evaluator as a nil interface, not a typed nil.
	var trainDepartures, busDepartures transit.Departures
	if a.NS != nil {
		trainDepartures = a.NS
	}
	if a.Bus != nil {
		busDepartures = a.Bus
	}
	departures, err := watch.NewDepartureEvaluator(trainDepartures, busDepartures)
	if err != nil {
		return nil, fmt.Errorf("initialize departure watches: %w", err)
	}
	route, err := watch.NewRouteEvaluator(a.Routes)
	if err != nil {
		return nil, fmt.Errorf("initialize route watches: %w", err)
	}
	evaluators := map[string]watch.Evaluator{watch.KindDeparture: departures, watch.KindRoute: route}
	if a.NS != nil {
		disruptions, err := watch.NewDisruptionsEvaluator(a.NS)
		if err != nil {
			return nil, fmt.Errorf("initialize disruption watches: %w", err)
		}
		evaluators[watch.KindDisruptions] = disruptions
	}
	return evaluators, nil
}

// homeExposure hands the Home Assistant connector's exposure check to the home settings page.
func homeExposure(home *homeassistant.Service) func(context.Context) (bool, []string) {
	return func(ctx context.Context) (bool, []string) {
		exposure := home.Exposure(ctx)
		return exposure.Checked, exposure.Conflicts
	}
}

// hintRoutes hands the tool hint each saved route's name and weekdays, and none of its legs.
type hintRoutes struct{ repository routes.Repository }

func (h hintRoutes) RouteNames(ctx context.Context, principalID string) ([]string, error) {
	saved, err := h.repository.ListRoutes(ctx, principalID)
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(saved))
	for _, route := range saved {
		names = append(names, route.Name+" ("+route.DescribeDays()+")")
	}
	return names, nil
}
