package main

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestExecutablePathResolvesPathsAndLeavesCommandNames(t *testing.T) {
	for setting, want := range map[string]string{"": "", "pi": "pi", "node": "node"} {
		if got, err := executablePath(setting); err != nil || got != want {
			t.Errorf("executablePath(%q) = %q, %v; want %q", setting, got, err, want)
		}
	}
	got, err := executablePath("./bin/pi")
	if err != nil {
		t.Fatal(err)
	}
	if !filepath.IsAbs(got) || filepath.Base(got) != "pi" {
		t.Errorf("executablePath(./bin/pi) = %q, want an absolute path", got)
	}
}

func TestTheJudgeModelDefaultsToTheTaskModelAndIsRequiredWithout(t *testing.T) {
	settings := map[string]string{}
	setting := func(name string) string { return settings[name] }
	if _, err := resolveJudgeModel("", setting); err == nil || !strings.Contains(err.Error(), "--judge-model is required") {
		t.Fatalf("without a task model: %v", err)
	}
	settings["HOME_AGENT_PI_TASK_MODEL"] = "task-model:high"
	if got, err := resolveJudgeModel("", setting); err != nil || got.Model != "task-model" || got.Effort != "high" {
		t.Fatalf("task model default = %+v, %v", got, err)
	}
	if got, err := resolveJudgeModel("judge-model", setting); err != nil || got.Model != "judge-model" {
		t.Fatalf("flag = %+v, %v", got, err)
	}
}
