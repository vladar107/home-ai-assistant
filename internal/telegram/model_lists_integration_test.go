package telegram

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/vladar107/home-ai-assistant/internal/connection"
	"github.com/vladar107/home-ai-assistant/internal/modelcatalog"
	"github.com/vladar107/home-ai-assistant/internal/testutil/pifixture"
)

const olderModelList = `{"openai-codex":{"models":[{"id":"older-model","name":"Older","reasoning":true,"contextWindow":200000}]}}`

// newModelListHarness is the application on the Pi stand-in, not started yet, with a list of an
// earlier Pi release in each user's profile.
func newModelListHarness(t *testing.T) *conversationHarness {
	t.Helper()
	profiles := filepath.Join(t.TempDir(), "profiles")
	runtime := newFixtureRuntimeOf(t, profiles, connection.DefaultProvider)
	h := newConversationHarnessWithOptions(t, runtime, harnessOptions{profilesDir: profiles, modelLists: runtime})
	for _, principal := range []string{"alice", "bob"} {
		h.provision(principal, "acct-"+principal)
		if err := os.WriteFile(filepath.Join(profiles, principal, modelcatalog.OfferedFileName), []byte(olderModelList), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return h
}

// waitFor returns once done holds, or fails with the test's own time limit.
func (h *conversationHarness) waitFor(what string, done func() bool) {
	h.t.Helper()
	for !done() {
		select {
		case <-h.ctx.Done():
			h.t.Fatalf("waiting for %s: %v\n%s", what, h.ctx.Err(), h.logs.String())
		case <-time.After(5 * time.Millisecond):
		}
	}
}

func (h *conversationHarness) waitModelList(principal, model string) {
	h.t.Helper()
	h.waitFor(principal+"'s new model list", func() bool {
		data, err := os.ReadFile(filepath.Join(h.profilesDir, principal, modelcatalog.OfferedFileName))
		return err == nil && strings.Contains(string(data), model)
	})
}

// modelsReport reads how Pi was asked for the principal's models, and false when it was not.
func (h *conversationHarness) modelsReport(principal string) (pifixture.Report, bool) {
	h.t.Helper()
	var report pifixture.Report
	data, err := os.ReadFile(pifixture.ModelsReportPath(filepath.Join(h.profilesDir, principal)))
	if errors.Is(err, os.ErrNotExist) {
		return report, false
	}
	if err != nil {
		h.t.Fatal(err)
	}
	if err := json.Unmarshal(data, &report); err != nil {
		h.t.Fatal(err)
	}
	return report, true
}

// wantModels asks /model as the user and compares the models it offers.
func (h *conversationHarness) wantModels(updateID, userID int64, want ...string) {
	h.t.Helper()
	h.push(textUpdate(updateID, userID, "/model"))
	reply := h.nextMessage()
	var offered []string
	for _, data := range buttonData(reply.keyboard) {
		if model, ok := strings.CutPrefix(data, "mdl:m:"); ok {
			offered = append(offered, model)
		}
	}
	if reply.chatID != userID || !slices.Equal(offered, want) {
		h.t.Fatalf("/model offered %v to %d, want %v to %d:\n%s", offered, reply.chatID, want, userID, reply.text)
	}
}

func TestModelListsWhatPiOffersBeforeAnyTurn(t *testing.T) {
	t.Parallel()
	h := newModelListHarness(t)
	// Alice comes first and has a credential, but no account bound to her.
	if _, err := h.db.ExecContext(h.ctx, `DELETE FROM model_connections WHERE principal_id = 'alice'`); err != nil {
		t.Fatal(err)
	}
	h.start()
	h.waitModelList("bob", "fixture-sol")

	h.wantModels(1, 202, "fixture-sol", "fixture-lite")
	if report, _ := h.modelsReport("bob"); !slices.Equal(report.Commands, []string{"get_available_models"}) {
		t.Errorf("Pi was sent %v, want only get_available_models", report.Commands)
	}
	if files, _ := filepath.Glob(filepath.Join(h.profilesDir, "*", "sessions", "*")); len(files) != 0 {
		t.Errorf("sessions left behind: %v", files)
	}
	if _, asked := h.modelsReport("alice"); asked {
		t.Error("Pi was started for a user who is not connected")
	}
}

func TestModelListFailureAtStartupKeepsTheOlderListAndRefreshesTheOthers(t *testing.T) {
	t.Parallel()
	h := newModelListHarness(t)
	if err := pifixture.SetModelsScenario(filepath.Join(h.profilesDir, "alice"), pifixture.ModelsFail); err != nil {
		t.Fatal(err)
	}
	h.start()
	h.waitModelList("bob", "fixture-sol")
	h.waitFor("the logged failure", func() bool { return strings.Contains(h.logs.String(), "pi.models.refresh_failed") })

	h.wantModels(1, 101, "older-model")
	h.wantModels(2, 202, "fixture-sol", "fixture-lite")
	var failures []string
	for _, line := range strings.Split(h.logs.String(), "\n") {
		if strings.Contains(line, "pi.models.refresh_failed") {
			failures = append(failures, line)
		}
	}
	if len(failures) != 1 || !strings.Contains(failures[0], "principal_id=alice") {
		t.Errorf("logged failures = %q, want one for alice", failures)
	}
}

func TestSilentPiAtStartupDelaysNeitherTheStartNorTheShutdown(t *testing.T) {
	t.Parallel()
	h := newModelListHarness(t)
	for _, principal := range []string{"alice", "bob"} {
		if err := pifixture.SetModelsScenario(filepath.Join(h.profilesDir, principal), pifixture.ModelsSilent); err != nil {
			t.Fatal(err)
		}
	}
	h.start()
	var report pifixture.Report
	h.waitFor("Pi to be asked", func() (asked bool) {
		report, asked = h.modelsReport("alice")
		return asked
	})
	h.wantModels(1, 101, "older-model")

	// stop fails the test when a service does not end within its limit.
	h.stop()
	if err := syscall.Kill(report.PID, 0); !errors.Is(err, syscall.ESRCH) {
		t.Errorf("Pi %d still runs after the shutdown: %v", report.PID, err)
	}
}
