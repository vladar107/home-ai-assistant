package prompt

import (
	"strings"
	"testing"
)

func TestSectionsWithReplacesOneSectionOnly(t *testing.T) {
	for _, name := range SectionNames() {
		replaced, ok := Default.With(name, "REPLACED ")
		if !ok {
			t.Fatalf("%s is not a section", name)
		}
		if replaced == Default {
			t.Errorf("%s changed nothing", name)
		}
	}
	if _, ok := Default.With("secrecy", "x"); ok {
		t.Error("the secrecy section can be replaced")
	}
	if _, ok := Default.With("nonsense", "x"); ok {
		t.Error("an unknown section was accepted")
	}
}

func TestDefaultSectionsRenderTheProductionPrompt(t *testing.T) {
	for _, tc := range []struct {
		tools, web bool
		guidance   string
	}{{false, false, ""}, {false, true, ""}, {true, false, ""}, {true, true, "Guidance."}} {
		if got, want := Default.System(tc.tools, tc.guidance, tc.web), System(tc.tools, tc.guidance, tc.web); got != want {
			t.Errorf("tools=%v web=%v: %q != %q", tc.tools, tc.web, got, want)
		}
	}
	if !strings.HasSuffix(System(false, "", false), secrecy) {
		t.Error("the prompt does not end with the secrecy sentence")
	}
}

func TestVariantSectionChangesOnlyItsPrompt(t *testing.T) {
	variant, _ := Default.With("initiative", "Be brief. ")
	if variant.System(true, "", false) == System(true, "", false) {
		t.Error("the initiative section did not change the tools prompt")
	}
	if variant.System(false, "", false) != System(false, "", false) {
		t.Error("the initiative section changed the no-tools prompt")
	}
}

func TestToolGroupsSectionHeadsTheGroupListOnly(t *testing.T) {
	groups := []ToolGroup{{Name: "archive", Summary: "Restore archived items."}}
	variant, _ := Default.With("tool_groups", "Load groups first:")
	if got := variant.System(true, "Guidance.", false, groups...); !strings.HasSuffix(got, "Guidance.\n\nLoad groups first:\n- archive: Restore archived items.") {
		t.Errorf("variant prompt = %q", got)
	}
	if variant.System(true, "Guidance.", false) != System(true, "Guidance.", false) {
		t.Error("the tool_groups section changed a prompt without groups")
	}
	blank, _ := Default.With("tool_groups", "")
	if got := blank.GroupBlock(groups); got != "- archive: Restore archived items." {
		t.Errorf("block without a heading = %q", got)
	}
}

func TestIdentityIsInEveryPromptAndOutsideTheVariants(t *testing.T) {
	if (Identity{}).Section() != "" || Default.WithIdentity(Identity{}) != Default {
		t.Fatal("no name gave an identity section")
	}
	named := Default.WithIdentity(Identity{Name: "Nova", NameRU: "Нова", Feminine: true})
	for _, tc := range []struct{ tools, web bool }{{false, false}, {false, true}, {true, false}, {true, true}} {
		got := named.System(tc.tools, "Guidance.", tc.web)
		if !strings.Contains(got, "Your name is Nova (Нова in Russian)") || !strings.Contains(got, named.Identity+secrecy) {
			t.Errorf("tools=%v web=%v: identity missing or not before the secrecy sentence: %q", tc.tools, tc.web, got)
		}
	}
	for _, name := range SectionNames() {
		variant, _ := named.With(name, "REPLACED ")
		if variant.Identity != named.Identity {
			t.Errorf("replacing %s dropped the identity", name)
		}
	}
	intro, _ := named.With("intro", "You are a test assistant. ")
	if got := intro.System(true, "", false); !strings.HasPrefix(got, "You are a test assistant. ") || !strings.Contains(got, named.Identity) {
		t.Errorf("a variant introduction lost the identity: %q", got)
	}
	if !strings.Contains(named.Identity, "я проверила") || strings.Contains(named.Identity, "я проверил ") {
		t.Errorf("feminine identity = %q", named.Identity)
	}
	if masculine := (Identity{Name: "Nova"}).Section(); !strings.Contains(masculine, "я проверил\"") || strings.Contains(masculine, "in Russian)") {
		t.Errorf("masculine identity = %q", masculine)
	}
}
