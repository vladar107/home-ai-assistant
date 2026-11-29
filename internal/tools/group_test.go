package tools

import (
	"context"
	"reflect"
	"strings"
	"testing"

	agentruntime "github.com/vladar107/home-ai-assistant/internal/runtime"
)

// contributionProvider grants every principal the contribution it is given.
type contributionProvider struct{ contribution Contribution }

func (p contributionProvider) Contribute(context.Context, string) (Contribution, error) {
	return p.contribution, nil
}

func (contributionProvider) Execute(context.Context, string, Call) (Result, error) {
	return Result{Text: "ok"}, nil
}

func deferredDefinition(name, group string, risk RiskClass) Definition {
	definition := testDefinition(name, 0)
	definition.Risk = risk
	definition.DeferGroup = group
	return definition
}

// notesProvider offers a direct read tool, a deferred group holding a read and a write tool with
// write guidance of its own, a deferred group of write tools alone, and a group none of its tools
// names.
func notesProvider() contributionProvider {
	return contributionProvider{Contribution{
		Guidance:      "Notes guidance.",
		WriteGuidance: "Notes write guidance.",
		Definitions: []Definition{
			testDefinition("notes_list", 0),
			deferredDefinition("notes_search", "notes_archive", RiskRead),
			deferredDefinition("notes_restore", "notes_archive", RiskWrite),
			deferredDefinition("notes_create", "notes_edit", RiskWrite),
		},
		Groups: []Group{
			{Name: "notes_archive", Summary: " Search or restore archived notes. ", Guidance: " Archive guidance. ", WriteGuidance: " Archive write guidance. "},
			{Name: "notes_edit", Summary: "Write new notes.", Guidance: "Edit guidance."},
			{Name: "notes_unused", Summary: "Nothing offered.", Guidance: "Unused guidance."},
		},
	}}
}

func groupBroker(t *testing.T, providers ...Provider) *Broker {
	t.Helper()
	broker := testBroker(t)
	for _, provider := range providers {
		if err := broker.Register(provider); err != nil {
			t.Fatal(err)
		}
	}
	return broker
}

func definitionGroups(set agentruntime.ToolSet) map[string]string {
	groups := make(map[string]string, len(set.Definitions))
	for _, definition := range set.Definitions {
		groups[definition.Name] = definition.Group
	}
	return groups
}

func TestToolsForDescribesDeferredGroups(t *testing.T) {
	t.Parallel()
	provider := notesProvider()
	set, err := groupBroker(t, provider).ToolsFor(context.Background(), testPrincipal)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"notes_list": "", "notes_search": "notes_archive", "notes_restore": "notes_archive", "notes_create": "notes_edit"}
	if got := definitionGroups(set); !reflect.DeepEqual(got, want) {
		t.Fatalf("definition groups = %v, want %v", got, want)
	}
	wantGroups := []agentruntime.ToolGroup{
		{Name: "notes_archive", Summary: "Search or restore archived notes.", Guidance: "Archive guidance.\nArchive write guidance."},
		{Name: "notes_edit", Summary: "Write new notes.", Guidance: "Edit guidance."},
	}
	if !reflect.DeepEqual(set.Groups, wantGroups) {
		t.Fatalf("groups = %+v, want %+v", set.Groups, wantGroups)
	}
	if want := "Notes guidance.\nNotes write guidance."; set.Guidance != want {
		t.Fatalf("guidance = %q, want %q", set.Guidance, want)
	}
	definitions := provider.contribution.Definitions
	wantBytes := agentruntime.OfferedBytes{
		Definitions:      definitionBytes(definitions[0]),
		Guidance:         len("Notes guidance.") + len("Notes write guidance."),
		Deferred:         definitionBytes(definitions[1]) + definitionBytes(definitions[2]) + definitionBytes(definitions[3]) + len("Archive guidance.\nArchive write guidance.") + len("Edit guidance."),
		DeferredGuidance: len("Archive guidance.\nArchive write guidance.") + len("Edit guidance."),
	}
	if got := set.OfferedBytes[builtinSource]; got != wantBytes {
		t.Fatalf("offered bytes = %+v, want %+v", got, wantBytes)
	}
	if result, err := set.Executor.Execute(context.Background(), agentruntime.ToolCall{Name: "notes_create"}); err != nil || result.IsError {
		t.Fatalf("a deferred tool is not callable through the executor: %+v %v", result, err)
	}
}

func TestReadOnlyToolsForDropsAGroupOfWriteTools(t *testing.T) {
	t.Parallel()
	set, err := groupBroker(t, notesProvider()).ReadOnlyToolsFor(context.Background(), testPrincipal)
	if err != nil {
		t.Fatal(err)
	}
	if len(set.Groups) != 1 || set.Groups[0].Name != "notes_archive" || set.Groups[0].Guidance != "Archive guidance." {
		t.Fatalf("groups = %+v, want the archive group alone, without its write guidance", set.Groups)
	}
	want := map[string]string{"notes_list": "", "notes_search": "notes_archive"}
	if got := definitionGroups(set); !reflect.DeepEqual(got, want) {
		t.Fatalf("definition groups = %v, want %v", got, want)
	}
	if got := set.OfferedBytes[builtinSource].DeferredGuidance; got != len("Archive guidance.") {
		t.Fatalf("deferred guidance bytes = %d, want the archive group's alone", got)
	}
}

func TestToolsForRejectsInvalidGroups(t *testing.T) {
	t.Parallel()
	read := func(name, group string) Definition { return deferredDefinition(name, group, RiskRead) }
	for name, tc := range map[string]struct {
		providers []Provider
		want      string
	}{
		"invalid name": {[]Provider{contributionProvider{Contribution{
			Definitions: []Definition{read("a_tool", "Bad Group")},
			Groups:      []Group{{Name: "Bad Group", Summary: "s"}},
		}}}, "invalid name"},
		"undescribed group": {[]Provider{contributionProvider{Contribution{
			Definitions: []Definition{read("a_tool", "missing")},
			Groups:      []Group{{Name: "present", Summary: "s"}},
		}}}, "does not describe"},
		"group of another provider": {[]Provider{
			contributionProvider{Contribution{Definitions: []Definition{read("a_tool", "shared")}, Groups: []Group{{Name: "shared", Summary: "s"}}}},
			contributionProvider{Contribution{Definitions: []Definition{read("b_tool", "shared")}}},
		}, "does not describe"},
		"name across providers": {[]Provider{
			contributionProvider{Contribution{Definitions: []Definition{read("a_tool", "shared")}, Groups: []Group{{Name: "shared", Summary: "s"}}}},
			contributionProvider{Contribution{Definitions: []Definition{read("b_tool", "shared")}, Groups: []Group{{Name: "shared", Summary: "s"}}}},
		}, "contributed twice"},
		"name within a provider": {[]Provider{contributionProvider{Contribution{
			Definitions: []Definition{read("a_tool", "twice")},
			Groups:      []Group{{Name: "twice", Summary: "s"}, {Name: "twice", Summary: "t"}},
		}}}, "contributed twice"},
		"empty summary": {[]Provider{contributionProvider{Contribution{
			Definitions: []Definition{read("a_tool", "quiet")},
			Groups:      []Group{{Name: "quiet", Summary: " ", Guidance: "g"}},
		}}}, "no summary"},
		"multiline summary": {[]Provider{contributionProvider{Contribution{
			Definitions: []Definition{read("a_tool", "wordy")},
			Groups:      []Group{{Name: "wordy", Summary: "First line.\nSecond line."}},
		}}}, "not one short line"},
		"long summary": {[]Provider{contributionProvider{Contribution{
			Definitions: []Definition{read("a_tool", "wordy")},
			Groups:      []Group{{Name: "wordy", Summary: strings.Repeat("a", maxGroupSummary+1)}},
		}}}, "not one short line"},
		"reserved loader name": {[]Provider{contributionProvider{Contribution{
			Definitions: []Definition{testDefinition("load_tools", 0)},
		}}}, "reserved"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := groupBroker(t, tc.providers...).ToolsFor(context.Background(), testPrincipal)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want an error containing %q", err, tc.want)
			}
		})
	}
}

func TestFlattenDeclaresEveryToolAndJoinsGroupGuidance(t *testing.T) {
	t.Parallel()
	set, err := groupBroker(t, notesProvider()).ToolsFor(context.Background(), testPrincipal)
	if err != nil {
		t.Fatal(err)
	}
	flat := set.Flatten()
	if flat.Groups != nil {
		t.Fatalf("flattened groups = %+v", flat.Groups)
	}
	want := map[string]string{"notes_list": "", "notes_search": "", "notes_restore": "", "notes_create": ""}
	if got := definitionGroups(flat); !reflect.DeepEqual(got, want) {
		t.Fatalf("flattened definition groups = %v, want %v", got, want)
	}
	if want := "Notes guidance.\nNotes write guidance.\nArchive guidance.\nArchive write guidance.\nEdit guidance."; flat.Guidance != want {
		t.Fatalf("flattened guidance = %q, want %q", flat.Guidance, want)
	}
	wantBytes := agentruntime.OfferedBytes{
		Definitions: len(`{"name":"notes_list","description":"A test tool.","parameters":{"type":"object"}}`) +
			len(`{"name":"notes_search","description":"A test tool.","parameters":{"type":"object"}}`) +
			len(`{"name":"notes_restore","description":"A test tool.","parameters":{"type":"object"}}`) +
			len(`{"name":"notes_create","description":"A test tool.","parameters":{"type":"object"}}`),
		Guidance: len("Notes guidance.") + len("Notes write guidance.") + len("Archive guidance.\nArchive write guidance.") + len("Edit guidance."),
	}
	if got := flat.OfferedBytes[builtinSource]; got != wantBytes {
		t.Fatalf("flattened offered bytes = %+v, want %+v", got, wantBytes)
	}
	if definitionGroups(set)["notes_search"] != "notes_archive" || len(set.Groups) != 2 || set.OfferedBytes[builtinSource].Deferred == 0 {
		t.Fatal("Flatten changed the set it was called on")
	}
}

func TestGuidanceOverrideDropsGroupGuidanceButKeepsGroups(t *testing.T) {
	t.Parallel()
	broker := groupBroker(t, notesProvider())
	broker.SetGuidanceOverrides(map[string]string{"notes_list": "Replaced guidance."})
	set, err := broker.ToolsFor(context.Background(), testPrincipal)
	if err != nil {
		t.Fatal(err)
	}
	wantGroups := []agentruntime.ToolGroup{
		{Name: "notes_archive", Summary: "Search or restore archived notes."},
		{Name: "notes_edit", Summary: "Write new notes."},
	}
	if !reflect.DeepEqual(set.Groups, wantGroups) {
		t.Fatalf("groups = %+v, want %+v", set.Groups, wantGroups)
	}
	if size := set.OfferedBytes[builtinSource]; size.DeferredGuidance != 0 || size.Guidance != len("Replaced guidance.") {
		t.Fatalf("offered bytes = %+v, want no group guidance", size)
	}
	if flat := set.Flatten(); flat.Guidance != "Replaced guidance." {
		t.Fatalf("flattened guidance = %q, want the override alone", flat.Guidance)
	}
}

func TestDisabledDeferralOffersTheFlattenedSet(t *testing.T) {
	t.Parallel()
	broker := groupBroker(t, notesProvider())
	deferred, err := broker.ToolsFor(context.Background(), testPrincipal)
	if err != nil {
		t.Fatal(err)
	}
	broker.SetDeferral(false)
	flat, err := broker.ToolsFor(context.Background(), testPrincipal)
	if err != nil {
		t.Fatal(err)
	}
	if want := withoutExecutor(deferred.Flatten()); !reflect.DeepEqual(withoutExecutor(flat), want) {
		t.Fatalf("set without deferral = %+v, want %+v", withoutExecutor(flat), want)
	}
	if result, err := flat.Executor.Execute(context.Background(), agentruntime.ToolCall{Name: "notes_create"}); err != nil || result.IsError {
		t.Fatalf("a flattened tool is not callable: %+v %v", result, err)
	}
}

func TestFlattenLeavesASetWithoutGroupsAsItIs(t *testing.T) {
	t.Parallel()
	broker := groupBroker(t, &otherProvider{})
	set, err := broker.ToolsFor(context.Background(), testPrincipal)
	if err != nil {
		t.Fatal(err)
	}
	broker.SetDeferral(false)
	flat, err := broker.ToolsFor(context.Background(), testPrincipal)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(withoutExecutor(flat), withoutExecutor(set)) || !reflect.DeepEqual(withoutExecutor(set.Flatten()), withoutExecutor(set)) {
		t.Fatalf("a set without groups changed: %+v, want %+v", withoutExecutor(flat), withoutExecutor(set))
	}
}

func withoutExecutor(set agentruntime.ToolSet) agentruntime.ToolSet {
	set.Executor = nil
	return set
}
