package sqlite

import (
	"testing"
	"time"

	"github.com/vladar107/home-ai-assistant/internal/integration"
)

func TestMCPProjectIsKeptPerPrincipalAndServer(t *testing.T) {
	t.Parallel()
	store, ctx := openTestStore(t)
	store.SetClock(func() time.Time { return mcpOAuthBase })

	for _, project := range []integration.MCPProject{
		{PrincipalID: "alice", Server: "board", ProjectID: "p-1", Name: "Ideas"},
		{PrincipalID: "alice", Server: "tracker", ProjectID: "t-1", Name: "Inbox"},
		{PrincipalID: "alice", Server: "board", ProjectID: "p-2", Name: "Assistant", ChangedAt: mcpOAuthBase.Add(-time.Hour)},
	} {
		if err := store.SaveMCPProject(ctx, project); err != nil {
			t.Fatal(err)
		}
	}
	got, found, err := store.LoadMCPProject(ctx, "alice", "board")
	want := integration.MCPProject{PrincipalID: "alice", Server: "board", ProjectID: "p-2", Name: "Assistant", ChangedAt: mcpOAuthBase}
	if err != nil || !found || got != want {
		t.Fatalf("LoadMCPProject = %+v %v %v, want %+v", got, found, err, want)
	}
	if _, found, err := store.LoadMCPProject(ctx, "bob", "board"); err != nil || found {
		t.Fatalf("bob loads alice's project: %v %v", found, err)
	}

	if deleted, err := store.DeleteMCPProject(ctx, "bob", "board"); err != nil || deleted {
		t.Fatalf("deleting bob's missing project = %v %v", deleted, err)
	}
	if deleted, err := store.DeleteMCPProject(ctx, "alice", "board"); err != nil || !deleted {
		t.Fatalf("deleting alice's project = %v %v", deleted, err)
	}
	if _, found, _ := store.LoadMCPProject(ctx, "alice", "board"); found {
		t.Fatal("the deleted project is still there")
	}
	if _, found, _ := store.LoadMCPProject(ctx, "alice", "tracker"); !found {
		t.Fatal("deleting one server's project removed another's")
	}
}

func TestMCPProjectRefusesAnUnknownPrincipalAndBadValues(t *testing.T) {
	t.Parallel()
	store, ctx := openTestStore(t)
	for _, project := range []integration.MCPProject{
		{PrincipalID: "carol", Server: "board", ProjectID: "p-1", Name: "Ideas"},
		{PrincipalID: "alice", Server: "Board", ProjectID: "p-1", Name: "Ideas"},
		{PrincipalID: "alice", Server: "board", ProjectID: "", Name: "Ideas"},
		{PrincipalID: "alice", Server: "board", ProjectID: "p-1", Name: ""},
	} {
		if err := store.SaveMCPProject(ctx, project); err == nil {
			t.Fatalf("saved %+v", project)
		}
	}
}

func TestMCPProjectGoesWithItsPrincipal(t *testing.T) {
	t.Parallel()
	store, ctx := openTestStore(t)
	for _, principalID := range []string{"alice", "bob"} {
		if err := store.SaveMCPProject(ctx, integration.MCPProject{PrincipalID: principalID, Server: "board", ProjectID: "p-1", Name: "Ideas"}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := store.db.ExecContext(ctx, `DELETE FROM principals WHERE id = 'alice'`); err != nil {
		t.Fatal(err)
	}
	if _, found, err := store.LoadMCPProject(ctx, "alice", "board"); err != nil || found {
		t.Fatalf("alice's project outlived her: %v %v", found, err)
	}
	if _, found, err := store.LoadMCPProject(ctx, "bob", "board"); err != nil || !found {
		t.Fatalf("bob's project went with alice's: %v %v", found, err)
	}
}
