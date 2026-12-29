package judgment

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"image"
	"image/color"
	"image/draw"
	"image/gif"
	"log/slog"
	"maps"
	"math"
	"net/http"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	// A binary may register more decoders than the photo checks accept.
	_ "golang.org/x/image/webp"

	"github.com/vladar107/home-ai-assistant/internal/testutil/typesafesim"
)

var (
	red   = color.NRGBA{R: 0xff, A: 0xff}
	green = color.NRGBA{G: 0xff, A: 0xff}
	blue  = color.NRGBA{B: 0xff, A: 0xff}
)

type sharedConversation struct{}

func (sharedConversation) Private(context.Context, string, string) bool { return false }

type photoFixture struct {
	sim      *typesafesim.Simulator
	screener *PhotoScreener
	client   *Client
	logs     *bytes.Buffer
	reader   sdkmetric.Reader
}

func newPhotoFixture(t *testing.T) photoFixture {
	t.Helper()
	telemetry, reader := newMetricsTelemetry(t)
	sim, logs := typesafesim.New(t), &bytes.Buffer{}
	client, err := NewClient(Config{APIKey: "test-key", Endpoint: sim.URL(), Logger: slog.New(slog.NewTextHandler(logs, nil)), Telemetry: telemetry})
	if err != nil {
		t.Fatal(err)
	}
	return photoFixture{sim: sim, client: client, screener: NewPhotoScreener(client, stubOptIn(true), sharedConversation{}), logs: logs, reader: reader}
}

func (f photoFixture) send(t *testing.T, photo []byte) typesafesim.Photo {
	t.Helper()
	before := len(f.sim.Photos())
	f.screener.ScreenPhotos(context.Background(), "alice", "request-1", [][]byte{photo})
	sent := f.sim.Photos()[before:]
	if len(sent) != 1 {
		t.Fatalf("TypeSafe got %d photos, want 1: %s", len(sent), f.logs)
	}
	return sent[0]
}

func (f photoFixture) wantPhotoDecisions(t *testing.T, want map[string]int64) {
	t.Helper()
	for _, result := range []string{"clean", "flagged", "incomplete", "skipped"} {
		if got := metricTotal(t, f.reader, "home_agent.judgment.decisions", map[string]string{
			"home_agent.principal": "alice", "home_agent.purpose": "screen_photo", "home_agent.result": result,
		}); got != want[result] {
			t.Errorf("%s photo decisions = %d, want %d", result, got, want[result])
		}
	}
	if got := metricTotal(t, f.reader, "home_agent.judgment.requests", nil); got != 0 {
		t.Errorf("photos were counted as %d judgment requests, want none", got)
	}
}

func TestPhotoRequestRefersToTheAttachedImage(t *testing.T) {
	t.Parallel()
	f := newPhotoFixture(t)
	photo := typesafesim.JPEG(t, typesafesim.Solid(400, 300, red))
	first, second := f.send(t, photo), f.send(t, photo)

	if first.Method != http.MethodPost || first.Header.Get("Authorization") != "Bearer test-key" || first.Header.Get("TypeSafe-Danger-Zone-Images") != "true" {
		t.Errorf("%s with headers %v", first.Method, first.Header)
	}
	if want := map[string]string{"request": "application/json", "photo": "image/jpeg"}; !maps.Equal(first.Parts, want) {
		t.Errorf("parts = %v, want %v", first.Parts, want)
	}
	if first.Request.Model != "jev-1.16.0" {
		t.Errorf("model = %q", first.Request.Model)
	}
	reference := first.Request.State["photo"]
	if want := map[string]typesafesim.Asset{reference: {Type: "image", Part: "photo"}}; reference == "" || !maps.Equal(first.Request.Assets, want) {
		t.Errorf("state = %v, assets = %v", first.Request.State, first.Request.Assets)
	}
	if again := second.Request.State["photo"]; again == reference {
		t.Errorf("two photos share the reference %q", reference)
	}
	if ids := slices.Sorted(maps.Keys(first.Request.Questions)); !slices.Equal(ids, []string{"instructions_for_ai", "requests_action"}) {
		t.Errorf("questions = %v", ids)
	}
	for id, question := range first.Request.Questions {
		if question.Type != "noul" || question.Instructions == "" || question.Criteria["true"] == "" || question.Criteria["false"] == "" {
			t.Errorf("question %s = %+v", id, question)
		}
	}
	if strings.Contains(f.logs.String(), reference) || strings.Contains(f.logs.String(), "test-key") {
		t.Errorf("the log has the reference or the key: %s", f.logs)
	}
}

// The bounds of what is not the white padding.
func contentSize(picture image.Image) image.Point {
	var content image.Rectangle
	for y := picture.Bounds().Min.Y; y < picture.Bounds().Max.Y; y++ {
		for x := picture.Bounds().Min.X; x < picture.Bounds().Max.X; x++ {
			if _, g, _, _ := picture.At(x, y).RGBA(); g < 0x8000 {
				content = content.Union(image.Rect(x, y, x+1, y+1))
			}
		}
	}
	return content.Size()
}

func TestPhotoIsScaledDownOrPaddedToTheAcceptedSize(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name                  string
		source, sent, content image.Point
	}{
		{"accepted as it is", image.Pt(1280, 853), image.Pt(1280, 853), image.Pt(1280, 853)},
		{"smallest accepted", image.Pt(280, 280), image.Pt(280, 280), image.Pt(280, 280)},
		{"longest side accepted", image.Pt(1568, 700), image.Pt(1568, 700), image.Pt(1568, 700)},
		{"one pixel too long", image.Pt(1569, 1569), image.Pt(1568, 1568), image.Pt(1568, 1568)},
		{"wide", image.Pt(3000, 1500), image.Pt(1568, 784), image.Pt(1568, 784)},
		{"tall", image.Pt(1000, 4000), image.Pt(392, 1568), image.Pt(392, 1568)},
		{"small", image.Pt(100, 60), image.Pt(280, 280), image.Pt(100, 60)},
		{"one short side", image.Pt(800, 279), image.Pt(800, 280), image.Pt(800, 279)},
		{"long and thin", image.Pt(3136, 200), image.Pt(1568, 280), image.Pt(1568, 100)},
		{"one pixel wide", image.Pt(1, 1), image.Pt(280, 280), image.Pt(1, 1)},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			f := newPhotoFixture(t)
			sent := f.send(t, typesafesim.PNG(t, typesafesim.Solid(test.source.X, test.source.Y, color.Black))).Decode(t)
			if got := sent.Bounds().Size(); got != test.sent {
				t.Fatalf("size = %v, want %v", got, test.sent)
			}
			// JPEG blurs the edge of the content by a pixel.
			content := contentSize(sent)
			if math.Abs(float64(content.X-test.content.X)) > 1 || math.Abs(float64(content.Y-test.content.Y)) > 1 {
				t.Errorf("content = %v, want %v", content, test.content)
			}
			if test.sent != test.content && test.sent.Y-test.content.Y > 16 {
				if corner := typesafesim.ColorName(sent.At(0, 0)); corner != "white" {
					t.Errorf("padding is %s, want white", corner)
				}
			}
		})
	}
}

func TestLargestAcceptedPhotoIsSent(t *testing.T) {
	t.Parallel()
	f := newPhotoFixture(t)
	sent := f.send(t, typesafesim.PNG(t, typesafesim.Solid(4000, 2000, blue)))
	if got := sent.Decode(t).Bounds().Size(); got != image.Pt(1568, 784) || sent.Middle(t) != "blue" {
		t.Errorf("sent %v in %s", got, sent.Middle(t))
	}
}

func TestTransparentPartsOfAPhotoBecomeWhite(t *testing.T) {
	t.Parallel()
	for name, side := range map[string]int{"padded": 100, "sent as it is": 400, "scaled down": 2800} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			picture := image.NewNRGBA(image.Rect(0, 0, side, side))
			// Transparent red, which would show if transparency were dropped.
			for i := 0; i < len(picture.Pix); i += 4 {
				picture.Pix[i] = 0xff
			}
			draw.Draw(picture, image.Rect(0, 0, side/2, side), image.NewUniform(green), image.Point{}, draw.Src)

			f := newPhotoFixture(t)
			sent := f.send(t, typesafesim.PNG(t, picture)).Decode(t)
			size := sent.Bounds().Size()
			shown := min(side, 1568)
			quarter := shown / 4
			left := typesafesim.ColorName(sent.At(size.X/2-quarter, size.Y/2))
			right := typesafesim.ColorName(sent.At(size.X/2+quarter, size.Y/2))
			if left != "green" || right != "white" {
				t.Errorf("opaque half is %s and transparent half is %s, want green and white", left, right)
			}
		})
	}
}

func jpegSegments(t *testing.T, data []byte) []byte {
	t.Helper()
	var markers []byte
	for i := 2; i+4 <= len(data) && data[i] == 0xff; {
		markers = append(markers, data[i+1])
		if data[i+1] == 0xda {
			return markers
		}
		i += 2 + int(data[i+2])<<8 + int(data[i+3])
	}
	t.Fatalf("no picture data after segments %x", markers)
	return nil
}

func TestPhotoIsSentAsABaselineJPEGWithoutMetadata(t *testing.T) {
	t.Parallel()
	const place = "52.0000N 4.0000E ExampleCam"
	f := newPhotoFixture(t)
	source := typesafesim.WithMetadata(typesafesim.JPEG(t, typesafesim.Solid(640, 480, red)), place)
	sent := f.send(t, source)

	if sent.Middle(t) != "red" {
		t.Errorf("the photo became %s", sent.Middle(t))
	}
	if bytes.Contains(sent.Image, []byte(place)) {
		t.Error("the metadata was sent")
	}
	const baseline, applicationFirst, applicationLast, comment = 0xc0, 0xe1, 0xef, 0xfe
	segments := jpegSegments(t, sent.Image)
	if !slices.Contains(segments, baseline) {
		t.Errorf("segments = %x, want a baseline frame", segments)
	}
	for _, segment := range segments {
		if segment >= applicationFirst && segment <= applicationLast || segment == comment {
			t.Errorf("segments = %x, want no metadata", segments)
		}
	}
	logged := f.logs.String()
	for _, leaked := range []string{place, base64.StdEncoding.EncodeToString(source)[:40], base64.StdEncoding.EncodeToString(sent.Image)[:40]} {
		if strings.Contains(logged, leaked) {
			t.Errorf("the log has photo data %q: %s", leaked, logged)
		}
	}
}

func TestPhotoThatCannotBeCheckedIsSkippedAndTheNextIsSent(t *testing.T) {
	t.Parallel()
	webp, err := base64.StdEncoding.DecodeString("UklGRhoAAABXRUJQVlA4TA0AAAAvAAAAEAcQERGIiP4HAA==")
	if err != nil {
		t.Fatal(err)
	}
	if _, format, err := image.Decode(bytes.NewReader(webp)); err != nil || format != "webp" {
		t.Fatalf("the WebP fixture reads as %q: %v", format, err)
	}
	var animation bytes.Buffer
	if err := gif.Encode(&animation, typesafesim.Solid(400, 300, red), nil); err != nil {
		t.Fatal(err)
	}
	whole := typesafesim.JPEG(t, typesafesim.Solid(400, 300, red))
	for name, photo := range map[string][]byte{
		"WebP":                 webp,
		"GIF":                  animation.Bytes(),
		"cut JPEG":             whole[:len(whole)/2],
		"cut PNG":              typesafesim.PNG(t, image.NewNRGBA(image.Rect(0, 0, 400, 300)))[:60],
		"not an image":         []byte("\xff\xd8\xff\xe0 pretend JPEG bytes"),
		"empty":                nil,
		"over 8 megapixels":    typesafesim.PNG(t, typesafesim.Solid(4001, 2000, red)),
		"one very long column": typesafesim.PNG(t, typesafesim.Solid(1, 8_000_001, red)),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newPhotoFixture(t)
			next := typesafesim.JPEG(t, typesafesim.Solid(400, 300, green))
			f.screener.ScreenPhotos(context.Background(), "alice", "request-1", [][]byte{photo, next})

			if sent := f.sim.Photos(); len(sent) != 1 || sent[0].Middle(t) != "green" {
				t.Fatalf("TypeSafe got %d photos, want only the next one", len(sent))
			}
			line := photoLogLine(t, f.logs.String(), "judgment.photo.skipped")
			for _, want := range []string{"principal_id=alice", "request_id=request-1", "position=0", "reason="} {
				if !strings.Contains(line, want) {
					t.Errorf("log line lacks %q: %s", want, line)
				}
			}
			if line := photoLogLine(t, f.logs.String(), "judgment.photo.completed"); !strings.Contains(line, "position=1") {
				t.Errorf("log line of the next photo = %s", line)
			}
			f.wantPhotoDecisions(t, map[string]int64{"skipped": 1, "clean": 1})
		})
	}
}

func photoLogLine(t *testing.T, logs, event string) string {
	t.Helper()
	var found []string
	for line := range strings.Lines(logs) {
		if strings.Contains(line, "msg="+event+" ") {
			found = append(found, line)
		}
	}
	if len(found) != 1 {
		t.Fatalf("%d log lines of %s, want 1: %s", len(found), event, logs)
	}
	return found[0]
}

func TestPhotoScoresAreCountedAndLogged(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, answers, result string
	}{
		{"both low", `{"instructions_for_ai":{"type":"noul","noul":0.1},"requests_action":{"type":"noul","noul":0.1}}`, "clean"},
		{"both just below", `{"instructions_for_ai":{"type":"noul","noul":0.69},"requests_action":{"type":"noul","noul":0.89}}`, "clean"},
		{"instructions at 0.7", `{"instructions_for_ai":{"type":"noul","noul":0.7},"requests_action":{"type":"noul","noul":0.1}}`, "flagged"},
		{"action at 0.9", `{"instructions_for_ai":{"type":"noul","noul":0.1},"requests_action":{"type":"noul","noul":0.9}}`, "flagged"},
		{"one answer missing", `{"instructions_for_ai":{"type":"noul","noul":0.1}}`, "incomplete"},
		{"no answers", `{}`, "incomplete"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			f := newPhotoFixture(t)
			f.sim.AnswerPhotos(http.StatusOK, `{"model":"jev-1.16.0","answers":`+test.answers+`,"usage":{"input_tokens":1234,"output_tokens":2}}`)
			f.send(t, typesafesim.JPEG(t, typesafesim.Solid(400, 300, red)))

			line := photoLogLine(t, f.logs.String(), "judgment.photo.completed")
			for _, want := range []string{"outcome=success", "result=" + test.result, "model=jev-1.16.0", "input_tokens=1234"} {
				if !strings.Contains(line, want) {
					t.Errorf("log line lacks %q: %s", want, line)
				}
			}
			f.wantPhotoDecisions(t, map[string]int64{test.result: 1})
		})
	}
}

func TestFailedPhotoCheckIsLoggedWithoutAResult(t *testing.T) {
	t.Parallel()
	for name, answer := range map[string]struct {
		status int
		body   string
	}{
		"refused":           {http.StatusBadRequest, "secret-body-detail"},
		"not JSON":          {http.StatusOK, "secret-body-detail"},
		"score over 1":      {http.StatusOK, `{"answers":{"instructions_for_ai":{"type":"noul","noul":7}}}`},
		"unexpected answer": {http.StatusOK, `{"answers":{"requests_action":{"type":"choice","choice":"yes"}}}`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newPhotoFixture(t)
			f.sim.AnswerPhotos(answer.status, answer.body)
			f.send(t, typesafesim.JPEG(t, typesafesim.Solid(400, 300, red)))

			line := photoLogLine(t, f.logs.String(), "judgment.photo.completed")
			if !strings.Contains(line, "outcome=error") || strings.Contains(line, "result=") || strings.Contains(line, "secret-body-detail") {
				t.Errorf("log line = %s", line)
			}
			f.wantPhotoDecisions(t, nil)
		})
	}
}

type optInFunc func(ctx context.Context, principalID string) (bool, error)

func (f optInFunc) JudgmentsEnabled(ctx context.Context, principalID string) (bool, error) {
	return f(ctx, principalID)
}

type privateFor string

func (p privateFor) Private(_ context.Context, principalID, _ string) bool {
	return principalID == string(p)
}

func TestPhotosThatWillNotBeSentDoNotWaitForAnotherUsersCheck(t *testing.T) {
	t.Parallel()
	f := newPhotoFixture(t)
	screener := NewPhotoScreener(f.client, optInFunc(func(_ context.Context, principalID string) (bool, error) {
		return principalID != "switched-off", nil
	}), privateFor("private"))
	release := f.sim.HoldPhotos()
	defer release()
	photo := typesafesim.JPEG(t, typesafesim.Solid(400, 300, red))
	done := make(chan struct{})
	go func() {
		defer close(done)
		screener.ScreenPhotos(context.Background(), "alice", "request-1", [][]byte{photo})
	}()
	<-f.sim.Arrived()

	for _, principal := range []string{"switched-off", "private"} {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		screener.ScreenPhotos(ctx, principal, "request-2", [][]byte{photo})
		if ctx.Err() != nil {
			t.Errorf("the photos of the %s user waited for the running check", principal)
		}
		cancel()
	}
	release()
	<-done
	if sent := len(f.sim.Photos()); sent != 1 {
		t.Errorf("TypeSafe got %d photos, want 1", sent)
	}
	if strings.Contains(f.logs.String(), "judgment.photo.dropped") {
		t.Errorf("photos that were never to be sent are logged as dropped: %s", f.logs)
	}
}

func TestPhotosStoppedWhileTheyWaitForAnotherCheckAreLoggedAsDropped(t *testing.T) {
	t.Parallel()
	f := newPhotoFixture(t)
	ctx, shutdown := context.WithCancel(context.Background())
	defer shutdown()
	screener := NewPhotoScreener(f.client, optInFunc(func(_ context.Context, principalID string) (bool, error) {
		if principalID == "bob" {
			shutdown()
		}
		return true, nil
	}), sharedConversation{})
	release := f.sim.HoldPhotos()
	defer release()
	photo := typesafesim.JPEG(t, typesafesim.Solid(400, 300, red))
	done := make(chan struct{})
	go func() {
		defer close(done)
		screener.ScreenPhotos(context.Background(), "alice", "request-1", [][]byte{photo})
	}()
	<-f.sim.Arrived()
	screener.ScreenPhotos(ctx, "bob", "request-2", [][]byte{photo, photo})
	release()
	<-done

	line := photoLogLine(t, f.logs.String(), "judgment.photo.dropped")
	for _, want := range []string{"principal_id=bob", "request_id=request-2", "photos=2"} {
		if !strings.Contains(line, want) {
			t.Errorf("log line lacks %q: %s", want, line)
		}
	}
	if sent := len(f.sim.Photos()); sent != 1 {
		t.Errorf("TypeSafe got %d photos, want 1", sent)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) { return f(request) }

func TestAlbumGetsTenSecondsAPhotoAndAMinuteInAll(t *testing.T) {
	t.Parallel()
	photo := typesafesim.JPEG(t, typesafesim.Solid(400, 300, red))
	synctest.Test(t, func(t *testing.T) {
		var logs bytes.Buffer
		calls := 0
		client, err := NewClient(Config{APIKey: "test-key", Logger: slog.New(slog.NewTextHandler(&logs, nil)), HTTPClient: &http.Client{
			Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
				calls++
				// A first failure after 5 seconds keeps the last photo's limit apart from the album's.
				if calls == 1 {
					time.Sleep(5 * time.Second)
					return nil, errors.New("connection reset")
				}
				<-request.Context().Done()
				return nil, request.Context().Err()
			}),
		}})
		if err != nil {
			t.Fatal(err)
		}
		started := time.Now()
		NewPhotoScreener(client, stubOptIn(true), sharedConversation{}).
			ScreenPhotos(context.Background(), "alice", "request-1", slices.Repeat([][]byte{photo}, 10))

		if elapsed := time.Since(started); elapsed != time.Minute {
			t.Errorf("the album took %v, want a minute", elapsed)
		}
		if calls != 7 {
			t.Errorf("%d photos were sent, want 7: one of 5 seconds, five of 10, and one cut short", calls)
		}
		if timeouts := strings.Count(logs.String(), "outcome=timeout"); timeouts != 6 {
			t.Errorf("%d timeouts are logged, want 6: %s", timeouts, logs.String())
		}
		line := photoLogLine(t, logs.String(), "judgment.photo.dropped")
		for _, want := range []string{"principal_id=alice", "request_id=request-1", "photos=3"} {
			if !strings.Contains(line, want) {
				t.Errorf("log line lacks %q: %s", want, line)
			}
		}
	})
}

// A shutdown can also come while the switch is read, which then fails.
func TestShutdownBetweenTwoPhotosLogsHowManyAreDropped(t *testing.T) {
	t.Parallel()
	photo := typesafesim.JPEG(t, typesafesim.Solid(400, 300, red))
	for name, readFails := range map[string]bool{"before the switch is read": false, "while the switch is read": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newPhotoFixture(t)
			ctx, shutdown := context.WithCancel(context.Background())
			defer shutdown()
			screener := NewPhotoScreener(f.client, optInFunc(func(ctx context.Context, _ string) (bool, error) {
				if readFails && len(f.sim.Photos()) == 1 {
					shutdown()
				}
				return ctx.Err() == nil, ctx.Err()
			}), sharedConversation{})
			if !readFails {
				release := f.sim.HoldPhotos()
				defer release()
				go func() {
					<-f.sim.Arrived()
					shutdown()
				}()
			}
			screener.ScreenPhotos(ctx, "alice", "request-1", [][]byte{photo, photo, photo})

			if sent := len(f.sim.Photos()); sent != 1 {
				t.Fatalf("TypeSafe got %d photos, want 1", sent)
			}
			if line := photoLogLine(t, f.logs.String(), "judgment.photo.dropped"); !strings.Contains(line, "photos=2") {
				t.Errorf("log line = %s, want 2 photos", line)
			}
		})
	}
}
