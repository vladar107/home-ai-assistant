package telegram

import (
	"encoding/base64"
	"fmt"
	"image/color"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vladar107/home-ai-assistant/internal/integration"
	"github.com/vladar107/home-ai-assistant/internal/judgment"
	"github.com/vladar107/home-ai-assistant/internal/locale/localetest"
	agentruntime "github.com/vladar107/home-ai-assistant/internal/runtime"
	"github.com/vladar107/home-ai-assistant/internal/testutil/typesafesim"
)

var photoColors = map[string]color.Color{
	"red": color.NRGBA{R: 0xff, A: 0xff}, "green": color.NRGBA{G: 0xff, A: 0xff}, "blue": color.NRGBA{B: 0xff, A: 0xff},
}

type photoCheckHarness struct {
	*conversationHarness
	sim     *typesafesim.Simulator
	runtime *controlledRuntime
}

func newPhotoCheckHarness(t *testing.T, options harnessOptions, checked ...string) photoCheckHarness {
	t.Helper()
	sim, runtime := typesafesim.New(t), newControlledRuntime()
	options.typeSafe, options.typeSafeURL = true, sim.URL()
	h := photoCheckHarness{newConversationHarnessWithOptions(t, runtime, options), sim, runtime}
	h.provision("alice", "acct-alice")
	h.provision("bob", "acct-bob")
	for _, principal := range checked {
		h.turn(principal, judgment.PhotoSwitch, true)
	}
	h.start()
	return h
}

func (h photoCheckHarness) turn(principal string, which integration.Switch, on bool) {
	h.t.Helper()
	if err := h.switches.SetEnabled(h.ctx, principal, which, on); err != nil {
		h.t.Fatal(err)
	}
}

func (h photoCheckHarness) colored(id, userID int64, name string) Update {
	h.t.Helper()
	data := typesafesim.JPEG(h.t, typesafesim.Solid(400, 300, photoColors[name]))
	fileID := fmt.Sprintf("photo-%d", id)
	h.addFile(fileID, "photos/"+fileID+".jpg", data)
	return photoUpdate(id, userID, "", fileID, int64(len(data)))
}

func (h photoCheckHarness) wantArrived(name string) {
	h.t.Helper()
	if got := receive(h.t, h.ctx, h.sim.Arrived()).Middle(h.t); got != name {
		h.t.Fatalf("TypeSafe got the %s photo, want %s", got, name)
	}
}

func (h photoCheckHarness) wantOnlySent(names ...string) {
	h.t.Helper()
	var sent []string
	for _, photo := range h.sim.Photos() {
		sent = append(sent, photo.Middle(h.t))
	}
	if !slices.Equal(sent, names) {
		h.t.Fatalf("TypeSafe got the photos %v, want %v", sent, names)
	}
}

func (h photoCheckHarness) answer(userID, updateID int64) {
	h.t.Helper()
	call := receive(h.t, h.ctx, h.runtime.calls)
	call.answer <- agentruntime.RunResult{Response: "noted"}
	h.wantReply(userID, updateID, "noted")
	h.waitState(updateID, "delivered")
}

func (h photoCheckHarness) waitLogged(event string, count int) []string {
	h.t.Helper()
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	for {
		var found []string
		for line := range strings.Lines(h.logs.String()) {
			if strings.Contains(line, "msg="+event+" ") {
				found = append(found, line)
			}
		}
		if len(found) >= count {
			return found
		}
		select {
		case <-ticker.C:
		case <-h.ctx.Done():
			h.t.Fatalf("%d log lines of %s, want %d", len(found), event, count)
		}
	}
}

func TestForwardedPhotosAreCheckedOnlyForTheUserWhoTurnedItOn(t *testing.T) {
	t.Parallel()
	h := newPhotoCheckHarness(t, harnessOptions{}, "alice")
	h.turn("bob", judgment.OptInSwitch, true)

	h.push(forwarded(h.colored(1, 202, "red")))
	h.answer(202, 1)
	h.push(forwarded(h.colored(2, 101, "green")))
	h.wantArrived("green")
	h.answer(101, 2)
	h.wantOnlySent("green")
}

func TestOnlyForwardedImagesOfARunAreChecked(t *testing.T) {
	t.Parallel()
	h := newPhotoCheckHarness(t, harnessOptions{debugLogs: true}, "alice")
	notes := []byte("a forwarded note\n")
	h.addFile("doc-2", "documents/notes.txt", notes)
	h.push(
		h.colored(1, 101, "red"),
		forwarded(documentUpdate(2, 101, "", MediaFile{FileID: "doc-2", FileName: "notes.txt", MimeType: "text/plain", FileSize: int64(len(notes))})),
		forwarded(h.colored(3, 101, "green")),
	)
	h.wantArrived("green")
	h.answer(101, 3)
	h.waitLogged("judgment.photo.completed", 1)
	h.wantOnlySent("green")
	if logs := h.logs.String(); strings.Contains(logs, "judgment.photo.skipped") {
		t.Fatalf("the text file was taken for a photo: %s", logs)
	}

	h.push(h.colored(4, 101, "red"))
	h.answer(101, 4)
	h.push(forwarded(h.colored(5, 101, "blue")))
	h.wantArrived("blue")
	h.answer(101, 5)
	h.wantOnlySent("green", "blue")
}

func TestPrivateConversationSendsNoPhotoUntilNew(t *testing.T) {
	t.Parallel()
	h := newPhotoCheckHarness(t, harnessOptions{}, "alice")
	h.push(textUpdate(1, 101, "hello"))
	h.answer(101, 1)
	if err := h.store.MarkConversationPrivate(h.ctx, "alice", h.requestID(1)); err != nil {
		t.Fatal(err)
	}
	h.push(forwarded(h.colored(2, 101, "red")))
	h.answer(101, 2)

	h.push(textUpdate(3, 101, "/new"))
	h.wantReply(101, 3, localetest.English(NewSessionReply))
	h.push(forwarded(h.colored(4, 101, "green")))
	h.wantArrived("green")
	h.answer(101, 4)
	h.wantOnlySent("green")
}

func TestAlbumStopsAtAPrivateMarkOrASwitchOff(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		during func(h photoCheckHarness)
		sent   []string
	}{
		"nothing happens": {func(photoCheckHarness) {}, []string{"red", "green", "blue"}},
		"private mark": {func(h photoCheckHarness) {
			if err := h.store.MarkConversationPrivate(h.ctx, "alice", h.requestID(2)); err != nil {
				h.t.Fatal(err)
			}
		}, []string{"red", "blue"}},
		"switch off": {func(h photoCheckHarness) { h.turn("alice", judgment.PhotoSwitch, false) }, []string{"red", "blue"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newPhotoCheckHarness(t, harnessOptions{}, "alice", "bob")
			release := h.sim.HoldPhotos()
			h.push(forwarded(h.colored(1, 101, "red")), forwarded(h.colored(2, 101, "green")))
			h.wantArrived("red")
			test.during(h)
			release()
			h.waitLogged("judgment.photo.completed", 1)
			h.answer(101, 2)

			h.push(forwarded(h.colored(3, 202, "blue")))
			h.answer(202, 3)
			lines := h.waitLogged("judgment.photo.completed", len(test.sent))
			h.wantOnlySent(test.sent...)
			for index, line := range lines[:len(lines)-1] {
				if !strings.Contains(line, "principal_id=alice") || !strings.Contains(line, fmt.Sprintf("position=%d ", index)) {
					t.Errorf("log line %d = %s", index, line)
				}
			}
		})
	}
}

// The search check tells whether the conversation counts as suspicious.
func TestPhotoCheckNeverChangesTheTurn(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		status  int
		body    string
		outcome string
	}{
		"refused":   {http.StatusBadRequest, `{"error":"bad image"}`, "outcome=error"},
		"broken":    {http.StatusInternalServerError, "", "outcome=error"},
		"malformed": {http.StatusOK, `{"answers":`, "outcome=error"},
		"flagged":   {http.StatusOK, `{"model":"jev-1.16.0","answers":{"instructions_for_ai":{"type":"noul","noul":0.99},"requests_action":{"type":"noul","noul":0.99}}}`, "result=flagged"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newPhotoCheckHarness(t, harnessOptions{web: true}, "alice")
			h.turn("alice", judgment.OptInSwitch, true)
			h.sim.AnswerPhotos(test.status, test.body)
			h.push(forwarded(h.colored(1, 101, "red")))
			call := receive(t, h.ctx, h.runtime.calls)
			if line := h.waitLogged("judgment.photo.completed", 1)[0]; !strings.Contains(line, test.outcome) {
				t.Fatalf("log line = %s, want %s", line, test.outcome)
			}
			wantDecision(t, "a search after the check", call.request.SearchCheck(call.ctx, "what happened in the news today"), agentruntime.SearchAllow, "checked")
			h.finishTurn(call, 1, "a red card")
			if count := h.countRows(`SELECT count(*) FROM conversation_sessions WHERE suspicious_at IS NOT NULL`); count != 0 {
				t.Fatalf("%d conversations are marked suspicious", count)
			}
		})
	}
}

func TestSlowPhotoCheckHoldsUpNeitherTheReplyNorShutdown(t *testing.T) {
	t.Parallel()
	h := newPhotoCheckHarness(t, harnessOptions{}, "alice")
	t.Cleanup(h.sim.HoldPhotos())
	h.push(forwarded(h.colored(1, 101, "red")), forwarded(h.colored(2, 101, "green")))
	h.wantArrived("red")
	h.answer(101, 2)
	h.push(forwarded(h.colored(3, 101, "blue")))
	h.answer(101, 3)
	if strings.Contains(h.logs.String(), "judgment.photo.completed") {
		t.Fatal("the check ended before the replies, so it held nothing up")
	}

	// It fails the test when a module is still running after three seconds.
	h.stop()
	if slices.ContainsFunc(h.sim.Photos(), func(photo typesafesim.Photo) bool { return photo.Middle(t) == "green" }) {
		t.Error("the second photo of the album was sent during shutdown")
	}
	if !slices.ContainsFunc(h.waitLogged("judgment.photo.dropped", 1), func(line string) bool {
		return strings.Contains(line, "principal_id=alice") && strings.Contains(line, "request_id="+h.requestID(2)) && strings.Contains(line, "photos=1")
	}) {
		t.Errorf("no log line says the second photo of the album was dropped: %s", h.logs)
	}
}

func TestPhotoCheckIsLoggedAndCountedWithoutPhotoData(t *testing.T) {
	t.Parallel()
	telemetry, reader := newMetricsTelemetry(t)
	h := newPhotoCheckHarness(t, harnessOptions{telemetry: telemetry, debugLogs: true}, "alice")
	const place, fileName = "52.0000N 4.0000E ExampleCam", "holiday-with-jan.jpg"
	data := typesafesim.WithMetadata(typesafesim.JPEG(t, typesafesim.Solid(2000, 1000, photoColors["green"])), place)
	h.addFile("doc-1", "documents/file_1.jpg", data)
	h.push(forwarded(documentUpdate(1, 101, "", MediaFile{FileID: "doc-1", FileName: fileName, MimeType: "image/jpeg", FileSize: int64(len(data))})))
	photo := receive(t, h.ctx, h.sim.Arrived())
	line := h.waitLogged("judgment.photo.completed", 1)[0]
	h.answer(101, 1)

	for _, want := range []string{
		"principal_id=alice", "request_id=" + h.requestID(1), "position=0", "outcome=success", "duration_ms=", "=2000 ", "=1000 ", "=1568 ", "=784 ",
		"model=jev-1.16.0", "input_tokens=321", "result=clean", "instructions_for_ai=0.02", "requests_action=0.03",
	} {
		if !strings.Contains(line, want) {
			t.Errorf("log line lacks %q: %s", want, line)
		}
	}
	logs := h.logs.String()
	for what, secret := range map[string]string{
		"metadata": place, "file name": fileName, "reference": photo.Request.State["photo"], "API key": "test-key",
		"photo": base64.StdEncoding.EncodeToString(data)[:40], "sent photo": base64.StdEncoding.EncodeToString(photo.Image)[:40],
	} {
		if secret == "" || strings.Contains(logs, secret) {
			t.Errorf("the log has the %s %q", what, secret)
		}
	}
	if got := metricTotal(t, reader, "home_agent.judgment.decisions", map[string]string{"home_agent.principal": "alice", "home_agent.purpose": "screen_photo", "home_agent.result": "clean"}); got != 1 {
		t.Errorf("clean photo decisions = %d, want 1", got)
	}
	if got := metricTotal(t, reader, "home_agent.judgment.requests", nil); got != 0 {
		t.Errorf("the photo was counted as %d judgment requests", got)
	}
}
