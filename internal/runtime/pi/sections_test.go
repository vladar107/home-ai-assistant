package pi_test

import (
	"context"
	"strings"
	"testing"

	"github.com/vladar107/home-ai-assistant/internal/prompt"
)

func TestSystemPromptSectionsReachPiOnlyWhenTheRequestSetsThem(t *testing.T) {
	cfg := config(t)
	r := newRuntime(t, cfg)
	if _, err := r.Run(context.Background(), request("default-sections", "hello"), &eventSink{}); err != nil {
		t.Fatal(err)
	}
	if got, want := readReport(t, cfg, testPrincipal, "default-sections").SystemPrompt, prompt.System(false, "", false); got != want {
		t.Errorf("default prompt = %q, want %q", got, want)
	}

	variant, ok := prompt.Default.With("no_tools", "Variant text. ")
	if !ok {
		t.Fatal("no_tools is not a section")
	}
	changed := request("variant-sections", "hello")
	changed.PromptSections = &variant
	changed.Memory = "Memory line."
	if _, err := r.Run(context.Background(), changed, &eventSink{}); err != nil {
		t.Fatal(err)
	}
	want := prompt.WithSections(variant.System(false, "", false), "Memory line.")
	if got := readReport(t, cfg, testPrincipal, "variant-sections").SystemPrompt; got != want || !strings.Contains(got, "Variant text. ") {
		t.Errorf("variant prompt = %q, want %q", got, want)
	}
}

func TestConfiguredIdentityNamesEveryRequestWithoutSectionsOfItsOwn(t *testing.T) {
	cfg := config(t)
	cfg.Identity = prompt.Identity{Name: "Nova", NameRU: "Нова", Feminine: true}
	r := newRuntime(t, cfg)
	named := prompt.Default.WithIdentity(cfg.Identity)
	if _, err := r.Run(context.Background(), request("identity-default", "hello"), &eventSink{}); err != nil {
		t.Fatal(err)
	}
	if got, want := readReport(t, cfg, testPrincipal, "identity-default").SystemPrompt, named.System(false, "", false); got != want {
		t.Errorf("named prompt = %q, want %q", got, want)
	}
	const other = "other-principal"
	prepareProfile(t, cfg, other)
	if _, err := r.Run(context.Background(), principalRequest(other, "identity-other", "привет"), &eventSink{}); err != nil {
		t.Fatal(err)
	}
	if got, want := readReport(t, cfg, other, "identity-other").SystemPrompt, named.System(false, "", false); got != want {
		t.Errorf("another principal's prompt = %q, want the same named prompt", got)
	}

	judge := prompt.Sections{Intro: "Grade the reply. "}
	own := request("identity-own-sections", "hello")
	own.PromptSections = &judge
	if _, err := r.Run(context.Background(), own, &eventSink{}); err != nil {
		t.Fatal(err)
	}
	if got := readReport(t, cfg, testPrincipal, "identity-own-sections").SystemPrompt; got != "Grade the reply. " {
		t.Errorf("a request with its own sections was named: %q", got)
	}
}
