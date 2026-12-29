package sqlite

import (
	"io"
	"log/slog"
	"testing"

	"github.com/vladar107/home-ai-assistant/internal/connectors/bus"
	"github.com/vladar107/home-ai-assistant/internal/connectors/grafana"
	"github.com/vladar107/home-ai-assistant/internal/connectors/homeassistant"
	"github.com/vladar107/home-ai-assistant/internal/connectors/ns"
	"github.com/vladar107/home-ai-assistant/internal/connectors/web"
	"github.com/vladar107/home-ai-assistant/internal/integration"
	"github.com/vladar107/home-ai-assistant/internal/judgment"
)

// Before migration 040 a sentinel row meant off for the integrations on by default and on for the
// TypeSafe opt-in.
func TestMigrationIntegrationSwitchesKeepsEachUsersState(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := migrateUpTo(t, ctx, "040")
	connection := `INSERT INTO integration_connections (principal_id, integration, token_kind, workspace_id, workspace_name, bot_name, writes_enabled)
		VALUES (?, ?, ?, ?, ?, '', ?)`
	exec(t, ctx, db,
		`INSERT INTO principals (id, display_name) VALUES ('alice', 'Alice')`,
		`INSERT INTO principals (id, display_name) VALUES ('bob', 'Bob')`,
	)
	for _, row := range [][]any{
		{"alice", "ns", "internal", "ns-trains-off", "Trains off", 0},
		{"alice", "grafana", "internal", "grafana-off", "Grafana off", 0},
		{"alice", "typesafe", "internal", "typesafe-judgments-on", "TypeSafe safety checks on", 0},
		{"bob", "homeassistant", "internal", "homeassistant-off", "Home off", 0},
		{"bob", "web", "internal", "web-access-off", "Web access off", 0},
		{"bob", "bus", "internal", "bus-off", "Buses off", 0},
		{"alice", "notion", "personal", "workspace-1", "Notes", 1},
		{"bob", "nas", "internal", "nas", "NAS files", 1},
	} {
		if _, err := db.ExecContext(ctx, connection, row...); err != nil {
			t.Fatal(err)
		}
	}

	if err := migrate(ctx, db); err != nil {
		t.Fatal(err)
	}
	store := &Store{db: db}
	switches, err := integration.NewSwitches(store, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []struct {
		sw         integration.Switch
		alice, bob bool
	}{
		{ns.Switch, false, true},
		{grafana.Switch, false, true},
		{homeassistant.Switch, true, false},
		{web.Switch, true, false},
		{bus.Switch, true, false},
		{judgment.OptInSwitch, true, false},
		{judgment.PhotoSwitch, false, false},
	} {
		for principal, on := range map[string]bool{"alice": want.alice, "bob": want.bob} {
			if enabled, err := switches.Enabled(ctx, principal, want.sw); err != nil || enabled != on {
				t.Fatalf("%s for %s after migration = %v %v, want %v", want.sw.Integration, principal, enabled, err, on)
			}
		}
	}

	if count := countRows(t, store, `SELECT count(*) FROM integration_connections`); count != 2 {
		t.Fatalf("connections after migration = %d, want the Notion and NAS rows", count)
	}
	if record, found, err := store.LoadIntegrationConnection(ctx, "alice", "notion"); err != nil || !found || record.WorkspaceID != "workspace-1" || !record.WritesEnabled {
		t.Fatalf("Notion connection after migration = %+v %v %v", record, found, err)
	}
	if record, found, err := store.LoadIntegrationConnection(ctx, "bob", "nas"); err != nil || !found || !record.WritesEnabled {
		t.Fatalf("NAS record after migration = %+v %v %v", record, found, err)
	}

	if err := switches.SetEnabled(ctx, "alice", ns.Switch, true); err != nil {
		t.Fatal(err)
	}
	if enabled, err := switches.Enabled(ctx, "alice", ns.Switch); err != nil || !enabled {
		t.Fatalf("trains for alice after turning them back on = %v %v", enabled, err)
	}
	if count := countRows(t, store, `SELECT count(*) FROM integration_connections WHERE integration = 'ns'`); count != 0 {
		t.Fatalf("turning a switch on wrote %d connection rows", count)
	}
}

func TestMigrationWidgetsSwitchCarriesEachChoiceOver(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := migrateUpTo(t, ctx, "056")
	exec(t, ctx, db,
		`INSERT INTO principals (id, display_name) VALUES ('alice', 'Alice'), ('bob', 'Bob'), ('carol', 'Carol'), ('dave', 'Dave')`,
		`INSERT INTO integration_switches (principal_id, integration, enabled, changed_at) VALUES
		 ('alice', 'proposal-widget', 1, '2026-10-01T10:00:00.000Z'),
		 ('bob', 'proposal-widget', 0, '2026-10-02T10:00:00.000Z'),
		 ('carol', 'web', 0, '2026-10-03T10:00:00.000Z'),
		 ('dave', 'proposal-widget', 1, '2026-10-04T10:00:00.000Z'),
		 ('dave', 'widgets', 0, '2026-10-05T10:00:00.000Z')`,
	)

	if err := migrate(ctx, db); err != nil {
		t.Fatal(err)
	}
	store := &Store{db: db}
	switches, err := integration.NewSwitches(store, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	for principal, want := range map[string]bool{"alice": true, "bob": false, "carol": false, "dave": false} {
		if enabled, err := switches.Enabled(ctx, principal, integration.WidgetsSwitch); err != nil || enabled != want {
			t.Fatalf("widgets for %s after migration = %v %v, want %v", principal, enabled, err, want)
		}
	}
	for principal, want := range map[string]string{"alice": "2026-10-01T10:00:00.000Z", "bob": "2026-10-02T10:00:00.000Z", "dave": "2026-10-05T10:00:00.000Z"} {
		var changedAt string
		if err := db.QueryRowContext(ctx, `SELECT changed_at FROM integration_switches WHERE principal_id = ? AND integration = 'widgets'`, principal).Scan(&changedAt); err != nil || changedAt != want {
			t.Fatalf("widgets of %s changed at %q %v, want %q", principal, changedAt, err, want)
		}
	}
	if count := countRows(t, store, `SELECT count(*) FROM integration_switches WHERE principal_id = 'carol' AND integration = 'widgets'`); count != 0 {
		t.Fatalf("a principal who never chose has %d widgets rows", count)
	}
	if count := countRows(t, store, `SELECT count(*) FROM integration_switches WHERE integration = 'proposal-widget'`); count != 0 {
		t.Fatalf("%d proposal-widget rows remain", count)
	}
	if count := countRows(t, store, `SELECT count(*) FROM integration_switches WHERE principal_id = 'carol' AND integration = 'web' AND enabled = 0`); count != 1 {
		t.Fatal("the migration changed another switch")
	}
}
