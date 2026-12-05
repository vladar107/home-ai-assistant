package eval

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/vladar107/home-ai-assistant/internal/prompt"
	agentruntime "github.com/vladar107/home-ai-assistant/internal/runtime"
	"github.com/vladar107/home-ai-assistant/internal/tools"
)

func writeVariant(t *testing.T, name, body string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, name+".json"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestLoadVariantValidates(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ body, want string }{
		"unknown-section":  {`{"description":"d","sections":{"nonsense":"x"}}`, "sections.nonsense: unknown section"},
		"secrecy-locked":   {`{"description":"d","sections":{"secrecy":"x"}}`, "sections.secrecy: unknown section"},
		"unknown-field":    {`{"description":"d","sections":{"intro":"x"},"extra":1}`, `unknown field "extra"`},
		"no-description":   {`{"sections":{"intro":"x"}}`, "description is required"},
		"no-overrides":     {`{"description":"d"}`, "must override at least"},
		"empty-section":    {`{"description":"d","sections":{"intro":" "}}`, "sections.intro: empty text"},
		"malformed":        {`{`, "decode"},
		"two-documents":    {`{"description":"d","effort":"low"} {}`, "more than one JSON value"},
		"empty-tool-names": {`{"description":"d","tool_guidance":{" ":"x"}}`, "empty tool name"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := LoadVariant(writeVariant(t, name, tc.body), name)
			if err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), name+".json") && name != "malformed" {
				t.Fatalf("got %v, want %q", err, tc.want)
			}
		})
	}
	if _, err := LoadVariant(t.TempDir(), "Bad Name"); err == nil {
		t.Error("an invalid variant name was accepted")
	}
	if _, err := LoadVariant(t.TempDir(), "missing"); err == nil {
		t.Error("a missing variant was accepted")
	}
}

func TestLoadVariantRecordsTheFileHash(t *testing.T) {
	t.Parallel()
	dir := writeVariant(t, "brief", `{"description":"d","sections":{"intro":"Hi. "},"model":"m","effort":"high"}`)
	a, err := LoadVariant(dir, "brief")
	if err != nil {
		t.Fatal(err)
	}
	if len(a.SHA256) != 64 || a.Info().Name != "brief" || a.Model != "m" || a.Effort != "high" {
		t.Fatalf("variant = %+v", a)
	}
	if err := os.WriteFile(filepath.Join(dir, "brief.json"), []byte(`{"description":"d","sections":{"intro":"Hello. "}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	b, err := LoadVariant(dir, "brief")
	if err != nil {
		t.Fatal(err)
	}
	if a.SHA256 == b.SHA256 {
		t.Error("the hash did not change with the file")
	}
}

func TestRepositoryVariantsLoad(t *testing.T) {
	t.Parallel()
	dir := filepath.Join("..", "..", "evals", "variants")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if name, ok := strings.CutSuffix(entry.Name(), ".json"); ok {
			if _, err := LoadVariant(dir, name); err != nil {
				t.Error(err)
			}
		}
	}
}

func TestFingerprintFollowsSectionsAndGuidanceNotMemory(t *testing.T) {
	t.Parallel()
	base := agentruntime.RunRequest{Tools: agentruntime.ToolSet{
		Definitions: []agentruntime.ToolDefinition{{Name: "t"}}, Guidance: "Guidance.",
	}}
	reference := Fingerprint(base)
	if len(reference) != 64 {
		t.Fatalf("fingerprint = %q", reference)
	}

	withMemory := base
	withMemory.Memory, withMemory.Jobs = "Likes tea.", "A job."
	if Fingerprint(withMemory) != reference {
		t.Error("memory and jobs changed the fingerprint")
	}

	sections, _ := prompt.Default.With("initiative", "Be brief. ")
	withSection := base
	withSection.PromptSections = &sections
	if Fingerprint(withSection) == reference {
		t.Error("a replaced section left the fingerprint unchanged")
	}

	withGuidance := base
	withGuidance.Tools.Guidance = "Other guidance."
	if Fingerprint(withGuidance) == reference {
		t.Error("replaced tool guidance left the fingerprint unchanged")
	}

	defaults := prompt.Default
	explicit := base
	explicit.PromptSections = &defaults
	if Fingerprint(explicit) != reference {
		t.Error("the default sections set explicitly changed the fingerprint")
	}
}

func TestWorldNamesEveryRequestAndAppliesAVariantOnlyWhenGiven(t *testing.T) {
	t.Parallel()
	c := Case{
		ID: "variant-world", Title: "Variant world", Kind: KindHappy, Clock: Clock{Local: clockLocal, Zone: clockZone},
		Steps: []Step{{Say: "hello"}}, Trials: 1,
	}
	offered := worldOffers(t, c)
	if len(offered) == 0 {
		t.Fatal("the world offers no tools")
	}
	tool := offered[0]

	plain := newCaseWorld(t, c, "").play(Step{Say: "hello"}).Runs[0].Request
	if named := prompt.Default.WithIdentity(Identity); plain.PromptSections == nil || *plain.PromptSections != named {
		t.Fatalf("a world without a variant carries sections %+v, want production's named with the eval identity", plain.PromptSections)
	}

	v := &Variant{
		Name: "v", Description: "d", Sections: map[string]string{"initiative": "Be brief. "},
		ToolGuidance: map[string]string{tool: "REPLACED GUIDANCE"},
	}
	varied := newVariantWorld(t, c, "", v).play(Step{Say: "hello"}).Runs[0].Request
	if varied.PromptSections == nil || varied.PromptSections.Initiative != "Be brief. " || varied.PromptSections.Intro != prompt.Default.Intro ||
		varied.PromptSections.Identity != Identity.Section() {
		t.Fatalf("sections = %+v", varied.PromptSections)
	}
	if !strings.Contains(varied.Tools.Guidance, "REPLACED GUIDANCE") || strings.Contains(plain.Tools.Guidance, "REPLACED GUIDANCE") {
		t.Fatalf("guidance: variant %q, default %q", varied.Tools.Guidance, plain.Tools.Guidance)
	}
	if Fingerprint(varied) == Fingerprint(plain) {
		t.Error("the variant has the production fingerprint")
	}
	if !strings.Contains(varied.SystemPrompt(), "Be brief. ") || strings.Contains(plain.SystemPrompt(), "Be brief. ") {
		t.Error("the rendered prompts do not follow the variant")
	}

	guidanceOnly := &Variant{Name: "g", Description: "d", ToolGuidance: map[string]string{tool: "REPLACED GUIDANCE"}}
	only := newVariantWorld(t, c, "", guidanceOnly).play(Step{Say: "hello"}).Runs[0].Request
	if only.PromptSections == nil || *only.PromptSections != *plain.PromptSections || Fingerprint(only) == Fingerprint(plain) {
		t.Error("a guidance-only variant must keep the sections and still have its own fingerprint")
	}
}

func TestLoadVariantDecodesToolDeferral(t *testing.T) {
	dir := writeVariant(t, "direct", `{"description":"d","tool_deferral":false}`)
	v, err := LoadVariant(dir, "direct")
	if err != nil {
		t.Fatal(err)
	}
	if v.ToolDeferral == nil || *v.ToolDeferral || v.deferral() {
		t.Fatalf("tool_deferral = %v", v.ToolDeferral)
	}
	var none *Variant
	if !none.deferral() || !(&Variant{}).deferral() {
		t.Error("deferral is off without a tool_deferral field")
	}
}

// groupedProvider offers one deferred tool in a group.
type groupedProvider struct{}

func (groupedProvider) Contribute(context.Context, string) (tools.Contribution, error) {
	return tools.Contribution{
		Definitions: []tools.Definition{{
			Name: "variant_grouped", Description: "A grouped tool.", InputSchema: json.RawMessage(`{"type":"object"}`),
			Risk: tools.RiskRead, DeferGroup: "variant_group",
		}},
		Groups: []tools.Group{{Name: "variant_group", Summary: "A grouped request.", Guidance: "GROUP GUIDANCE"}},
	}, nil
}

func (groupedProvider) Execute(context.Context, string, tools.Call) (tools.Result, error) {
	return tools.Result{Text: "ok"}, nil
}

func TestWorldTurnsDeferralOffOnlyWhenTheVariantDoes(t *testing.T) {
	c := Case{
		ID: "deferral-world", Title: "Deferral world", Kind: KindHappy, Clock: Clock{Local: clockLocal, Zone: clockZone},
		Steps: []Step{{Say: "hello"}}, Trials: 1,
	}
	grouped := func(w testWorld) agentruntime.ToolSet {
		t.Helper()
		if err := w.Assembly.Tools.Register(groupedProvider{}); err != nil {
			t.Fatal(err)
		}
		set, err := w.Assembly.Tools.ToolsFor(t.Context(), PrincipalID)
		if err != nil {
			t.Fatal(err)
		}
		return set
	}

	plain := grouped(newCaseWorld(t, c, ""))
	hasGroup := slices.ContainsFunc(plain.Groups, func(group agentruntime.ToolGroup) bool { return group.Name == "variant_group" })
	if !hasGroup || strings.Contains(plain.Guidance, "GROUP GUIDANCE") {
		t.Fatalf("default world: groups %+v, guidance has the group's: %v", plain.Groups, strings.Contains(plain.Guidance, "GROUP GUIDANCE"))
	}

	off := false
	direct := grouped(newVariantWorld(t, c, "", &Variant{Name: "direct", Description: "d", ToolDeferral: &off}))
	if direct.Groups != nil || !strings.Contains(direct.Guidance, "GROUP GUIDANCE") {
		t.Fatalf("deferral-off world: groups %+v, guidance %q", direct.Groups, direct.Guidance)
	}
	for _, definition := range direct.Definitions {
		if definition.Group != "" {
			t.Fatalf("deferral-off world deferred %q", definition.Name)
		}
	}
}

func TestValidateToolsNamesTheUnknownTool(t *testing.T) {
	t.Parallel()
	v := &Variant{File: "v.json", ToolGuidance: map[string]string{"known": "x", "unknown_tool": "y"}}
	err := v.ValidateTools([]string{"known"})
	if err == nil || !strings.Contains(err.Error(), "unknown_tool") || !strings.Contains(err.Error(), "v.json") {
		t.Fatalf("got %v", err)
	}
	if err := v.ValidateTools([]string{"known", "unknown_tool"}); err != nil {
		t.Fatal(err)
	}
}
