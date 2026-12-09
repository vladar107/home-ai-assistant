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
