package wiring

import (
	"context"
	"fmt"
	"path/filepath"
	"regexp"

	"github.com/vladar107/home-ai-assistant/internal/connectors/mcp"
	"github.com/vladar107/home-ai-assistant/internal/dutchphrase"
	"github.com/vladar107/home-ai-assistant/internal/events"
	"github.com/vladar107/home-ai-assistant/internal/export"
	"github.com/vladar107/home-ai-assistant/internal/intake"
	"github.com/vladar107/home-ai-assistant/internal/integration"
	"github.com/vladar107/home-ai-assistant/internal/locale"
	userlocation "github.com/vladar107/home-ai-assistant/internal/location"
	"github.com/vladar107/home-ai-assistant/internal/looseend"
	usermemory "github.com/vladar107/home-ai-assistant/internal/memory"
	"github.com/vladar107/home-ai-assistant/internal/parcel"
	"github.com/vladar107/home-ai-assistant/internal/project"
	"github.com/vladar107/home-ai-assistant/internal/research"
	"github.com/vladar107/home-ai-assistant/internal/routes"
	"github.com/vladar107/home-ai-assistant/internal/trip"
	"github.com/vladar107/home-ai-assistant/internal/watch"
)

// ExcludedFromExport names every table with a principal_id column that no export section holds,
// and why. A test holds each such table to being exported or listed here, so a new table cannot be
// left out of the export silently.
var ExcludedFromExport = map[string]string{
	"model_connections":           "a model subscription's credentials",
	"google_accounts":             "a Google account's credentials",
	"integration_connections":     "a Notion workspace's or an MCP server's credentials",
	"mcp_oauth_grants":            "an MCP server's OAuth grant, which is not portable: the user connects again",
	"capability_grants":           "access the operator grants",
	"telegram_allowlist":          "identity the operator configures",
	"conversation_sessions":       "conversation history",
	"conversation_requests":       "conversation history",
	"conversation_attachments":    "conversation history",
	"conversation_reply_messages": "messages of one chat",
	"conversation_lane_models":    "a choice made for one chat's tab",
	"reply_feedback":              "reactions to replies in one chat",
	"reply_reconsiders":           "reactions to replies in one chat",
	"approvals":                   "confirmations of the day they were asked",
	"schedule_runs":               "a record of runs",
	"job_reports":                 "a record of runs",
	"job_report_messages":         "messages of one chat",
	"tasks":                       "a record of background work",
	"watch_states":                "what a watch's checks found",
	"watch_alerts":                "what a watch's checks found",
	"watch_alert_messages":        "messages of one chat",
	"turn_traces":                 "a record of what turns did",
	"turn_trace_calls":            "a record of what turns did",
	"turn_messages":               "messages of one chat",
	"tool_outcome_counts":         "telemetry",
	"memory_daily_floor":          "the earliest time this install's daily notes may cover, from the session files it keeps",
	"user_locations":              "where the user was",
	"place_presence":              "where the user was",
	"ignored_live_locations":      "messages of one chat",
	"telegram_tabs":               "the tabs of one chat",
	"inbound_events":              "a record of what the user's systems posted",
	"event_token_messages":        "messages that show a token",
	"intake_scans":                "how far the inbox check has read",
	"trip_scans":                  "how far the trips check has read",
	"trip_updates_sent":           "what the trip update check has sent",
	"trip_update_states":          "what the trip update check has seen",
	"trip_flights":                "what the flight tracking has seen",
	"trip_flight_pauses":          "what the flight tracking has said",
	"parcel_notices_sent":         "which parcel notices were sent",
	"parcel_mail_cursors":         "how far the parcel mail job has read",
	"parcel_tracking":             "what the parcel loop has settled for the user",
	"mail_routes":                 "references to messages in the household mailbox",
	"mail_sends":                  "a count of the assistant mailbox's sends",
	"mail_switch_states":          "what the assistant mailbox's poller has seen of a switch",
	"mail_contacts":               "whom the assistant mailbox has sent mail to",
	"mail_routine_replies":        "the limits and reports of the assistant mailbox's routine replies",
	"placeholder_values":          "the values behind the placeholders the model saw; exported records hold real values",
	"loose_end_scans":             "how far the loose ends check has read",
	"personal_details":            "the user's own contact details, which the user saves again after a restore",
}

// buildExports registers every section of a user's export, in the order they restore: each after
// every section whose records it refers to. Places, routes, trips, collections, and intake records
// come before the projects that link them, and all of them before the jobs and watches.
func (a *Assembly) buildExports() error {
	exports, err := export.NewService(export.Config{
		KeyPath: filepath.Join(a.in.DataDir, export.KeyFileName), Location: a.location, Now: a.in.Core.Now,
		Lifetime: a.in.Core.Approval.Lifetime,
	}, a.in.Store, a.files, a.Approvals, a.in.Logger)
	if err != nil {
		return fmt.Errorf("initialize export: %w", err)
	}
	// A place watch or a job on a place is written while its places cannot be deleted, as saving one
	// in conversation is.
	if a.Locations != nil {
		locations, store := a.Locations, a.in.Store
		exports.SetGuard(export.RefPlace, func(ctx context.Context, principalID string, ids []string, write func() error) error {
			return locations.GuardPlace(ctx, principalID, ids[0], func() error {
				for _, id := range ids[1:] {
					if _, found, err := store.LoadPlace(ctx, principalID, id); err != nil {
						return err
					} else if !found {
						return userlocation.ErrPlaceGone
					}
				}
				return write()
			})
		})
	}
	available := func(kind string) bool { return a.Watches != nil && a.Watches.KindAvailable(kind) }
	var watchesRestored func(context.Context, string)
	if a.Watches != nil {
		watchesRestored = a.Watches.Restored
	}
	for _, exporter := range []export.Exporter{
		userlocation.PlacesExporter(),
		routes.Exporter(),
		trip.Exporter(),
		a.Collections.Exporter(),
		intake.Exporter(),
		looseend.Exporter(),
		research.Exporter(),
		a.parcelExporter(),
		project.Exporter(),
		usermemory.Exporter(),
		usermemory.DailyNotesExporter(),
		usermemory.SettingsExporter(),
		switchesExporter{},
		mcpProjectsExporter{},
		languageExporter{restored: func(ctx context.Context, principalID string) {
			if a.LanguageRestored != nil {
				a.LanguageRestored(ctx, principalID)
			}
		}},
		events.Exporter(),
		dutchphrase.Exporter(),
		a.Scheduler.Exporter(),
		watch.Exporter(a.in.Core.Now, available, watchesRestored),
	} {
		if err := exports.Register(exporter); err != nil {
			return err
		}
	}
	if err := a.Approvals.RegisterExecutor(exports); err != nil {
		return err
	}
	a.Exports = exports
	return nil
}

const switchesTable = "integration_switches"

// switchesExporter is the integration switches section of a user's export: each integration the
// user turned on or off, MCP servers included. The connections themselves, and their tokens and
// keys, are never in it. A switch already chosen here is left as it is. A restored mcp-<server>
// switch grants nothing while the catalog has no server of that name, but it applies to a server
// the operator later adds under the same name; a server outside the user's principal list refuses
// its tools where they are offered and run, whatever the switch says. A proposal-widget switch, from
// an export made before it became the Widgets switch, is restored as that. It lives here because
// the integration package sits below the approvals that the export package builds on.
type switchesExporter struct{}

// renamedSwitches maps a switch's former name in an older export to its name now.
var renamedSwitches = map[string]string{"proposal-widget": integration.WidgetsSwitch.Integration}

func (switchesExporter) Section() export.Section {
	return export.Section{Name: "switches", Label: "Integration switches", Version: 1, Tables: []export.Table{{Name: switchesTable}}}
}

func (switchesExporter) Keep(string, export.Row) bool { return true }

func (switchesExporter) Plan(ctx context.Context, plan *export.Planning, _ int, tables export.Tables) error {
	current, err := plan.Current(ctx, switchesTable)
	if err != nil {
		return err
	}
	chosen := map[string]bool{}
	for _, row := range current {
		chosen[row.Text("integration")] = true
	}
	for _, row := range tables[switchesTable] {
		name := row.Text("integration")
		if renamed, found := renamedSwitches[name]; found {
			row = row.Clone()
			row["integration"], name = renamed, renamed
		}
		if chosen[name] {
			plan.Present()
			continue
		}
		enabled, ok := row.Int("enabled")
		_, changedOK := row.Time("changed_at")
		if !integration.ValidName(name) || !ok || (enabled != 0 && enabled != 1) || !changedOK {
			plan.Skip("a switch", "it could not be read")
			continue
		}
		plan.Add(switchesTable, row.Clone())
		state := "off"
		if enabled == 1 {
			state = "on"
		}
		plan.Adding(name + " " + state)
		chosen[name] = true
	}
	return nil
}

const mcpProjectsTable = "mcp_suggestion_projects"

var mcpServerName = regexp.MustCompile(`^[a-z][a-z0-9]{0,15}$`)

// mcpProjectsExporter is the section of the projects on MCP servers that the assistant's task
// suggestions go to, one per server. A server that already has a project here keeps it. A restored
// project is used only once the user connects that server.
type mcpProjectsExporter struct{}

func (mcpProjectsExporter) Section() export.Section {
	return export.Section{Name: "mcp_projects", Label: "Projects for task suggestions", Version: 1, Tables: []export.Table{{Name: mcpProjectsTable}}}
}

func (mcpProjectsExporter) Keep(string, export.Row) bool { return true }

func (mcpProjectsExporter) Plan(ctx context.Context, plan *export.Planning, _ int, tables export.Tables) error {
	current, err := plan.Current(ctx, mcpProjectsTable)
	if err != nil {
		return err
	}
	chosen := map[string]bool{}
	for _, row := range current {
		chosen[row.Text("server")] = true
	}
	for _, row := range tables[mcpProjectsTable] {
		server := row.Text("server")
		if chosen[server] {
			plan.Present()
			continue
		}
		id, name, valid := mcp.ValidProject(row.Text("project_id"), row.Text("project_name"))
		_, timed := row.Time("changed_at")
		if !mcpServerName.MatchString(server) || !valid || !timed || len(row) != 4 {
			plan.Skip("a project for task suggestions", "it could not be read")
			continue
		}
		row = row.Clone()
		row["project_id"], row["project_name"] = id, name
		plan.Add(mcpProjectsTable, row)
		plan.Adding(server + " project for task suggestions: " + name)
		chosen[server] = true
	}
	return nil
}

const languageTable = "principal_languages"

// languageExporter is the language section of a user's export: the interface language they chose.
// A language already chosen here is left as it is.
type languageExporter struct {
	restored func(ctx context.Context, principalID string)
}

func (e languageExporter) Restored(ctx context.Context, principalID string) {
	e.restored(ctx, principalID)
}

func (languageExporter) Section() export.Section {
	return export.Section{Name: "language", Label: "Interface language", Version: 1, Tables: []export.Table{{Name: languageTable}}}
}

func (languageExporter) Keep(string, export.Row) bool { return true }

func (languageExporter) Plan(ctx context.Context, plan *export.Planning, _ int, tables export.Tables) error {
	current, err := plan.Current(ctx, languageTable)
	if err != nil {
		return err
	}
	for _, row := range tables[languageTable] {
		if len(current) > 0 {
			plan.Present()
			continue
		}
		language, valid := locale.Parse(row.Text("language"))
		if _, timed := row.Time("changed_at"); !valid || !timed || len(row) != 2 {
			plan.Skip("your interface language", "it could not be read")
			continue
		}
		plan.Add(languageTable, row.Clone())
		plan.Adding("interface language: " + languageName(language))
		current = append(current, row)
	}
	return nil
}

func languageName(language locale.Language) string {
	if language == locale.Russian {
		return "Русский"
	}
	return "English"
}

// parcelExporter is the parcels section; a restore starts the loop's silent baseline. Without parcel
// cards the section still restores, and nothing is started.
func (a *Assembly) parcelExporter() export.Exporter {
	if a.ParcelLoop == nil {
		return parcel.Exporter()
	}
	return parcelExporter{Exporter: parcel.Exporter(), loop: a.ParcelLoop, a: a}
}
