package telegram

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/vladar107/home-ai-assistant/internal/conversation"
	"github.com/vladar107/home-ai-assistant/internal/locale/localetest"
	agentruntime "github.com/vladar107/home-ai-assistant/internal/runtime"
)

var attachmentIDPattern = regexp.MustCompile(`id ([0-9a-f]{8})`)

func TestPhotoReachesTheModelAsAnImage(t *testing.T) {
	t.Parallel()
	runtime := newControlledRuntime()
	h := newConversationHarness(t, runtime)
	h.provision("alice", "acct-alice")
	h.start()

	picture := []byte("\xff\xd8\xff\xe0 pretend JPEG bytes")
	h.addFile("photo-1", "photos/file_1.jpg", picture)
	h.push(photoUpdate(1, 101, "what is on this label?", "photo-1", int64(len(picture))))

	call := receive(t, h.ctx, runtime.calls)
	if len(call.request.Images) != 1 {
		t.Fatalf("images = %d, want 1", len(call.request.Images))
	}
	image := call.request.Images[0]
	if !bytes.Equal(image.Data, picture) || image.MimeType != "image/jpeg" || image.Name != "photo.jpg" {
		t.Fatalf("image = {name:%q mime:%q bytes:%d}, want photo.jpg as image/jpeg with %d bytes",
			image.Name, image.MimeType, len(image.Data), len(picture))
	}
	if !strings.Contains(call.request.Message, "what is on this label?") ||
		!strings.Contains(call.request.Message, "attached to this message") {
		t.Fatalf("turn message = %q, want the caption and the image note", call.request.Message)
	}

	call.answer <- agentruntime.RunResult{Response: "a jar of amber honey"}
	h.wantReply(101, 1, "a jar of amber honey")
	h.waitState(1, "delivered")
}

func TestPhotoWithoutCaptionStillStartsATurn(t *testing.T) {
	t.Parallel()
	runtime := newControlledRuntime()
	h := newConversationHarness(t, runtime)
	h.provision("alice", "acct-alice")
	h.start()

	picture := []byte("\xff\xd8\xff\xe0 another photo")
	h.addFile("photo-2", "photos/file_2.jpg", picture)
	h.push(photoUpdate(1, 101, "", "photo-2", int64(len(picture))))

	call := receive(t, h.ctx, runtime.calls)
	if len(call.request.Images) != 1 {
		t.Fatalf("images = %d, want 1", len(call.request.Images))
	}
	if strings.TrimSpace(call.request.Message) == "" {
		t.Fatal("a photo without a caption must still describe itself to the model")
	}
	call.answer <- agentruntime.RunResult{Response: "a photo of a jar"}
	h.wantReply(101, 1, "a photo of a jar")
}

func TestDocumentIsReadOnlyWhenTheModelAsksForIt(t *testing.T) {
	t.Parallel()
	runtime := newControlledRuntime()
	h := newConversationHarness(t, runtime)
	h.provision("alice", "acct-alice")
	h.start()

	content := []byte("# Notes\n\nbuy amber honey\n")
	h.addFile("doc-1", "documents/file_3.md", content)
	h.push(documentUpdate(1, 101, "file this for me", MediaFile{
		FileID: "doc-1", FileName: "notes.md", MimeType: "text/markdown", FileSize: int64(len(content)),
	}))

	call := receive(t, h.ctx, runtime.calls)
	if len(call.request.Images) != 0 {
		t.Fatalf("images = %d, want none for a document", len(call.request.Images))
	}
	if strings.Contains(call.request.Message, "buy amber honey") {
		t.Fatalf("document content reached the turn message: %q", call.request.Message)
	}
	if !strings.Contains(call.request.Message, "notes.md") || !strings.Contains(call.request.Message, "read_attachment") {
		t.Fatalf("turn message = %q, want the file named and its tool offered", call.request.Message)
	}
	matches := attachmentIDPattern.FindStringSubmatch(call.request.Message)
	if matches == nil {
		t.Fatalf("turn message = %q, want an attachment id", call.request.Message)
	}
	if call.request.Tools.Empty() {
		t.Fatal("a conversation holding a file must offer the reading tools")
	}

	listed := executeTool(t, h.ctx, call.request.Tools, "list_attachments", `{}`)
	if listed.IsError || !strings.Contains(listed.Text, "notes.md") {
		t.Fatalf("list_attachments = %+v, want the stored file", listed)
	}
	read := executeTool(t, h.ctx, call.request.Tools, "read_attachment", `{"attachment_id":"`+matches[1]+`"}`)
	if read.IsError || !strings.Contains(read.Text, "buy amber honey") {
		t.Fatalf("read_attachment = %+v, want the file content", read)
	}
	missing := executeTool(t, h.ctx, call.request.Tools, "read_attachment", `{"attachment_id":"deadbeef"}`)
	if !missing.IsError {
		t.Fatalf("read_attachment of an unknown id = %+v, want an error", missing)
	}

	call.answer <- agentruntime.RunResult{Response: "filed"}
	h.wantReply(101, 1, "filed")
	h.waitState(1, "delivered")
}

func TestPDFIsReadAsTextFromACacheThatNewRemoves(t *testing.T) {
	t.Parallel()
	runtime := newControlledRuntime()
	h := newConversationHarness(t, runtime)
	h.provision("alice", "acct-alice")
	h.start()

	handbook, err := os.ReadFile(filepath.Join("..", "pdftext", "testdata", "handbook.pdf"))
	if err != nil {
		t.Fatal(err)
	}
	h.addFile("doc-pdf", "documents/file_5.pdf", handbook)
	h.push(documentUpdate(1, 101, "what does page 5 say?", MediaFile{
		FileID: "doc-pdf", FileName: "handbook.pdf", MimeType: "application/pdf", FileSize: int64(len(handbook)),
	}))

	call := receive(t, h.ctx, runtime.calls)
	if !strings.Contains(call.request.Message, "handbook.pdf") || !strings.Contains(call.request.Message, "read_attachment") ||
		strings.Contains(call.request.Message, "cannot be read") {
		t.Fatalf("turn message = %q, want the PDF offered as readable", call.request.Message)
	}
	id := attachmentIDPattern.FindStringSubmatch(call.request.Message)[1]

	first := executeTool(t, h.ctx, call.request.Tools, "read_attachment", `{"attachment_id":"`+id+`"}`)
	next := regexp.MustCompile(`of the extracted text; continue with offset_bytes (\d+)`).FindStringSubmatch(first.Text)
	if first.IsError || next == nil || !strings.Contains(first.Text, "Household handbook, page 1") {
		t.Fatalf("first window = %+v", first)
	}
	caches, err := filepath.Glob(filepath.Join(h.attachmentsDir, "*", id+".txt"))
	if err != nil || len(caches) != 1 {
		t.Fatalf("text caches = %v %v, want one beside the PDF", caches, err)
	}
	if info, err := os.Stat(caches[0]); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("text cache = %v %v, want mode 0600", info, err)
	}
	rest := executeTool(t, h.ctx, call.request.Tools, "read_attachment", `{"attachment_id":"`+id+`","offset_bytes":`+next[1]+`}`)
	if rest.IsError || !strings.Contains(rest.Text, "Household handbook, page 5") || strings.Contains(rest.Text, "continue with offset_bytes") {
		t.Fatalf("second window = %+v", rest)
	}
	// Later windows come from the cache rather than from parsing the PDF again.
	if err := os.WriteFile(caches[0], []byte("text served from the cache"), 0o600); err != nil {
		t.Fatal(err)
	}
	if cached := executeTool(t, h.ctx, call.request.Tools, "read_attachment", `{"attachment_id":"`+id+`"}`); !strings.Contains(cached.Text, "text served from the cache") {
		t.Fatalf("read after caching = %+v, want the cached text", cached)
	}

	call.answer <- agentruntime.RunResult{Response: "page 5 is about the budget"}
	h.wantReply(101, 1, "page 5 is about the budget")
	h.waitState(1, "delivered")

	h.push(textUpdate(2, 101, "/new"))
	h.wantReply(101, 2, localetest.English(NewSessionReply))
	if files := countFiles(t, h.attachmentsDir); files != 0 {
		t.Fatalf("attachment files on disk = %d after /new, want neither the PDF nor its text", files)
	}
}

func TestScannedPDFIsReportedAsHavingNoText(t *testing.T) {
	t.Parallel()
	runtime := newControlledRuntime()
	h := newConversationHarness(t, runtime)
	h.provision("alice", "acct-alice")
	h.start()

	scanned, err := os.ReadFile(filepath.Join("..", "pdftext", "testdata", "scanned.pdf"))
	if err != nil {
		t.Fatal(err)
	}
	h.addFile("doc-scan", "documents/file_6.pdf", scanned)
	h.push(documentUpdate(1, 101, "what does this letter say?", MediaFile{
		FileID: "doc-scan", FileName: "letter.pdf", MimeType: "application/pdf", FileSize: int64(len(scanned)),
	}))

	call := receive(t, h.ctx, runtime.calls)
	id := attachmentIDPattern.FindStringSubmatch(call.request.Message)[1]
	read := executeTool(t, h.ctx, call.request.Tools, "read_attachment", `{"attachment_id":"`+id+`"}`)
	if !read.IsError || !strings.Contains(read.Text, "probably a scanned document") {
		t.Fatalf("read_attachment = %+v, want the PDF reported as scanned", read)
	}

	call.answer <- agentruntime.RunResult{Response: "it is a scan"}
	h.wantReply(101, 1, "it is a scan")
}

func TestUnsupportedAndOversizedMediaAreAnswered(t *testing.T) {
	t.Parallel()
	runtime := newControlledRuntime()
	h := newConversationHarness(t, runtime)
	h.provision("alice", "acct-alice")
	h.start()

	video := textUpdate(1, 101, "")
	video.Message.Video = &MediaFile{FileID: "video-1", MimeType: "video/mp4", FileSize: 4096}
	h.push(video)
	h.wantReply(101, 1, localetest.English(UnsupportedVideoReply))

	h.push(documentUpdate(2, 101, "", MediaFile{
		FileID: "doc-huge", FileName: "backup.zip", MimeType: "application/zip", FileSize: 21 << 20,
	}))
	h.wantReply(101, 2, "That file is too large for me to hold; files must stay under 20 MB.")

	// Neither message may have started a turn, which the next text message proves by arriving first.
	h.push(textUpdate(3, 101, "are you there?"))
	call := receive(t, h.ctx, runtime.calls)
	if call.request.Message != "are you there?" {
		t.Fatalf("runtime received %q, want the only message that could become a turn", call.request.Message)
	}
	call.answer <- agentruntime.RunResult{Response: "still here"}
	h.wantReply(101, 3, "still here")
}

func TestFilesOfARefusedMessageAreNotKept(t *testing.T) {
	t.Parallel()
	runtime := newControlledRuntime()
	h := newConversationHarness(t, runtime)
	h.provision("alice", "acct-alice")
	h.start()

	first := []byte("first note\n")
	h.addFile("doc-a", "documents/file_a.txt", first)
	h.push(documentUpdate(1, 101, "read this", MediaFile{
		FileID: "doc-a", FileName: "a.txt", MimeType: "text/plain", FileSize: int64(len(first)),
	}))
	call := receive(t, h.ctx, runtime.calls)

	// The turn is still running, so the next message is refused as busy and keeps nothing.
	second := []byte("second note\n")
	h.addFile("doc-b", "documents/file_b.txt", second)
	h.push(documentUpdate(2, 101, "and this", MediaFile{
		FileID: "doc-b", FileName: "b.txt", MimeType: "text/plain", FileSize: int64(len(second)),
	}))
	h.wantReply(101, 2, localetest.English(conversation.BusyReply))
	if files := countFiles(t, h.attachmentsDir); files != 1 {
		t.Fatalf("attachment files on disk = %d, want only the accepted one", files)
	}

	call.answer <- agentruntime.RunResult{Response: "read"}
	h.wantReply(101, 1, "read")
}

// Photos and files sent together are one turn, whether Telegram delivers them in one batch or splits
// them between several, and a text sent after them stays out of it.
func TestPhotosAndFilesSentTogetherAreOneTurn(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		split bool
	}{{"one batch", false}, {"split between batches", true}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			runtime := newControlledRuntime()
			h := newConversationHarness(t, runtime)
			h.provision("alice", "acct-alice")

			h.addFile("doc-1", "documents/file_1.md", []byte("# Notes\n"))
			updates := []Update{
				h.photo(1, 101, "the front"), h.photo(2, 101, ""),
				documentUpdate(3, 101, "my notes", MediaFile{FileID: "doc-1", FileName: "notes.md", MimeType: "text/markdown", FileSize: 8}),
				h.photo(4, 101, "the back"),
			}
			if tc.split {
				h.push(updates[:2]...)
				h.push(updates[2:]...)
			} else {
				h.push(append(updates, textUpdate(5, 101, "which is best?"))...)
			}
			h.start()

			call := receive(t, h.ctx, runtime.calls)
			wantImages(t, call, 1, 2, 4)
			if !strings.Contains(call.request.Message, "the front\n\nmy notes\n\nthe back") ||
				!strings.Contains(call.request.Message, "notes.md") || strings.Contains(call.request.Message, "which is best?") {
				t.Fatalf("turn message = %q, want the captions joined and the file listed", call.request.Message)
			}
			if !tc.split {
				h.wantReply(101, 5, localetest.English(conversation.BusyReply))
			}
			call.answer <- agentruntime.RunResult{Response: "all four"}
			h.wantReply(101, 4, "all four")
			h.waitState(4, "delivered")
			if requests := h.count(`SELECT count(*) FROM conversation_requests`); requests != 1 {
				t.Fatalf("persisted %d requests, want 1", requests)
			}
		})
	}
}

func TestConversationHoldsAnyNumberOfFiles(t *testing.T) {
	t.Parallel()
	runtime := newControlledRuntime()
	h := newConversationHarness(t, runtime)
	h.provision("alice", "acct-alice")
	h.start()

	var photos []Update
	var ids []int64
	for id := int64(1); id <= 12; id++ {
		photos, ids = append(photos, h.photo(id, 101, "")), append(ids, id)
	}
	h.push(photos...)
	call := receive(t, h.ctx, runtime.calls)
	wantImages(t, call, ids...)
	call.answer <- agentruntime.RunResult{Response: "twelve"}
	h.wantReply(101, 12, "twelve")
	h.waitState(12, "delivered")

	// Eleven files declared as 20 MB each: one turn takes 200 MB of them and leaves the last one out.
	h.push(h.largeFiles(13, 23)...)
	call = receive(t, h.ctx, runtime.calls)
	if !strings.Contains(call.request.Message, "doc-22.txt") || strings.Contains(call.request.Message, "doc-23.txt") {
		t.Fatalf("turn message = %q, want the first ten files", call.request.Message)
	}
	h.wantReply(101, 23, localetest.English(conversation.BusyReply))
	call.answer <- agentruntime.RunResult{Response: "ten more"}
	h.wantReply(101, 22, "ten more")
	if stored := storedAttachments(t, h); stored != 22 {
		t.Fatalf("stored attachments = %d, want 22", stored)
	}
}

func TestMediaThatDoesNotShareATurn(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		second func(h *conversationHarness) Update
	}{
		{"forwarded photo", func(h *conversationHarness) Update {
			update := h.photo(2, 101, "")
			update.Message.ForwardOrigin = &MessageOrigin{Type: "user"}
			return update
		}},
		{"caption starting with a slash", func(h *conversationHarness) Update { return h.photo(2, 101, "/label this") }},
		{"another user", func(h *conversationHarness) Update { return h.photo(2, 202, "") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			runtime := newControlledRuntime()
			h := newConversationHarness(t, runtime)
			h.provision("alice", "acct-alice")
			h.provision("bob", "acct-bob")
			h.start()

			second := tc.second(h)
			h.push(h.photo(1, 101, "the label"), second)
			if second.Message.From.ID != 101 {
				calls := map[string]runtimeCall{}
				for range 2 {
					call := receive(t, h.ctx, runtime.calls)
					calls[call.request.PrincipalID] = call
				}
				wantImages(t, calls["alice"], 1)
				wantImages(t, calls["bob"], 2)
				return
			}
			call := receive(t, h.ctx, runtime.calls)
			wantImages(t, call, 1)
			h.wantReply(101, 2, localetest.English(conversation.BusyReply))
			call.answer <- agentruntime.RunResult{Response: "amber honey"}
			h.wantReply(101, 1, "amber honey")
		})
	}
}

// Someone who keeps sending photos holds the other updates back for a few quiet periods, not for as
// long as the photos come. Each batch here arrives with its own request.
func TestThePollerStopsWaitingForMorePhotos(t *testing.T) {
	t.Parallel()
	runtime := newControlledRuntime()
	h := newConversationHarness(t, runtime)
	h.provision("alice", "acct-alice")
	for id := int64(1); id <= 8; id++ {
		h.push(h.photo(id, 101, ""))
	}
	h.start()

	call := receive(t, h.ctx, runtime.calls)
	if images := len(call.request.Images); images < 2 || images > 1+3 {
		t.Fatalf("images = %d, want the first and those of at most three quiet periods", images)
	}
}

// Anyone can write to the bot, so a stranger's photo must not hold back the household's messages.
func TestPhotoOfAnUnauthorizedSenderIsNotWaitedOn(t *testing.T) {
	t.Parallel()
	h := newConversationHarness(t, newControlledRuntime())
	h.start()

	h.push(h.photo(1, 303, ""))
	for _, want := range []int64{0, 2} {
		if offset := receive(t, h.ctx, h.offsets); offset != want {
			t.Fatalf("polled from %d, want %d", offset, want)
		}
	}
}

func TestOneUnusableFileDoesNotCostTheOthers(t *testing.T) {
	t.Parallel()
	runtime := newControlledRuntime()
	h := newConversationHarness(t, runtime)
	h.provision("alice", "acct-alice")
	h.start()

	tooLarge := func(id int64) Update {
		return documentUpdate(id, 101, "", MediaFile{FileID: "doc-huge", FileName: "backup.zip", MimeType: "application/zip", FileSize: 21 << 20})
	}
	video := func(id int64) Update {
		update := textUpdate(id, 101, "")
		update.Message.Video = &MediaFile{FileID: "video-1", MimeType: "video/mp4", FileSize: 4096}
		return update
	}
	gone := photoUpdate(4, 101, "", "photo-gone", 2048)
	h.push(h.photo(1, 101, "compare these"), tooLarge(2), video(3), gone, h.photo(5, 101, ""))
	call := receive(t, h.ctx, runtime.calls)
	wantImages(t, call, 1, 5)
	if !strings.Contains(call.request.Message, "compare these") {
		t.Fatalf("turn message = %q, want the caption", call.request.Message)
	}
	h.wantReply(101, 5, strings.Join([]string{
		"File 2 of 5 (backup.zip) was left out. That file is too large for me to hold; files must stay under 20 MB.",
		"File 3 of 5 (video) was left out. " + localetest.English(UnsupportedVideoReply),
		"File 4 of 5 (photo.jpg) was left out. " + localetest.English(AttachmentUnavailableText),
	}, "\n"))
	call.answer <- agentruntime.RunResult{Response: "the second is newer"}
	h.wantReply(101, 5, "the second is newer")
	h.waitState(5, "delivered")

	h.push(tooLarge(6), video(7))
	h.wantReply(101, 7, strings.Join([]string{
		"File 1 of 2 (backup.zip) was left out. That file is too large for me to hold; files must stay under 20 MB.",
		"File 2 of 2 (video) was left out. " + localetest.English(UnsupportedVideoReply),
	}, "\n"))
	h.waitOffset(8)
	if requests := h.count(`SELECT count(*) FROM conversation_requests`); requests != 1 {
		t.Fatalf("persisted %d requests, want none for the unusable files", requests)
	}
}

// failingCursors fails the first advance once the test lets it, as a busy database would.
type failingCursors struct {
	cursorStore
	fail chan struct{}
	once sync.Once
}

func (c *failingCursors) AdvanceTelegramCursor(ctx context.Context, botUserID, updateID int64) error {
	var err error
	c.once.Do(func() {
		select {
		case <-c.fail:
			err = errors.New("synthetic cursor failure")
		case <-ctx.Done():
			err = ctx.Err()
		}
	})
	if err != nil {
		return err
	}
	return c.cursorStore.AdvanceTelegramCursor(ctx, botUserID, updateID)
}

func TestPhotosAnsweredBeforeAFailedCursorAdvanceAreNotAnsweredAgain(t *testing.T) {
	t.Parallel()
	runtime := newControlledRuntime()
	fail := make(chan struct{})
	h := newConversationHarnessWithOptions(t, runtime, harnessOptions{deps: func(_ *conversationHarness, deps *Dependencies) {
		deps.Cursors = &failingCursors{cursorStore: deps.Cursors, fail: fail}
	}})
	h.provision("alice", "acct-alice")
	h.start()

	h.push(h.photo(1, 101, "the front"), h.photo(2, 101, ""))
	call := receive(t, h.ctx, runtime.calls)
	wantImages(t, call, 1, 2)
	call.answer <- agentruntime.RunResult{Response: "a jar"}
	h.wantReply(101, 2, "a jar")
	h.waitState(2, "delivered")

	// The next photo arrives with the batch that is fetched again after the failure.
	h.push(h.photo(3, 101, "the back"))
	close(fail)
	call = receive(t, h.ctx, runtime.calls)
	wantImages(t, call, 3)
	if strings.Contains(call.request.Message, "the front") {
		t.Fatalf("turn message = %q, want only the new caption", call.request.Message)
	}
	call.answer <- agentruntime.RunResult{Response: "its back"}
	h.wantReply(101, 3, "its back")
	h.waitOffset(4)
	if requests := h.count(`SELECT count(*) FROM conversation_requests`); requests != 2 {
		t.Fatalf("persisted %d requests, want 2", requests)
	}
}

func TestNewSessionRemovesStoredAttachments(t *testing.T) {
	t.Parallel()
	runtime := newControlledRuntime()
	h := newConversationHarness(t, runtime)
	h.provision("alice", "acct-alice")
	h.start()

	content := []byte("private note\n")
	h.addFile("doc-2", "documents/file_4.txt", content)
	h.push(documentUpdate(1, 101, "keep this", MediaFile{
		FileID: "doc-2", FileName: "note.txt", MimeType: "text/plain", FileSize: int64(len(content)),
	}))
	call := receive(t, h.ctx, runtime.calls)
	call.answer <- agentruntime.RunResult{Response: "kept"}
	h.wantReply(101, 1, "kept")
	h.waitState(1, "delivered")
	if stored := storedAttachments(t, h); stored != 1 {
		t.Fatalf("stored attachments = %d, want 1", stored)
	}

	h.push(textUpdate(2, 101, "/new"))
	h.wantReply(101, 2, localetest.English(NewSessionReply))

	if stored := storedAttachments(t, h); stored != 0 {
		t.Fatalf("stored attachments = %d after /new, want none", stored)
	}
	if files := countFiles(t, h.attachmentsDir); files != 0 {
		t.Fatalf("attachment files on disk = %d after /new, want none", files)
	}
}

// photo is a photo message whose bytes, unlike any other's, the simulator serves.
func (h *conversationHarness) photo(id, userID int64, caption string) Update {
	fileID := fmt.Sprintf("photo-%d", id)
	h.addFile(fileID, "photos/"+fileID+".jpg", photoBytes(id))
	return photoUpdate(id, userID, caption, fileID, int64(len(photoBytes(id))))
}

func photoBytes(id int64) []byte { return fmt.Appendf(nil, "\xff\xd8\xff\xe0 photo %d", id) }

// largeFiles are alice's text files with these update IDs, declared as 20 MB but served as a line.
func (h *conversationHarness) largeFiles(first, last int64) []Update {
	var updates []Update
	for id := first; id <= last; id++ {
		name := fmt.Sprintf("doc-%d.txt", id)
		h.addFile(name, "documents/"+name, []byte("a note\n"))
		updates = append(updates, documentUpdate(id, 101, "", MediaFile{FileID: name, FileName: name, MimeType: "text/plain", FileSize: 20 << 20}))
	}
	return updates
}

// wantImages expects the turn to carry the photos of these updates, in this order.
func wantImages(t *testing.T, call runtimeCall, ids ...int64) {
	t.Helper()
	var got, want []string
	for _, image := range call.request.Images {
		got = append(got, string(image.Data))
	}
	for _, id := range ids {
		want = append(want, string(photoBytes(id)))
	}
	if !slices.Equal(got, want) {
		t.Fatalf("turn images = %q, want %q", got, want)
	}
}

func executeTool(t *testing.T, ctx context.Context, set agentruntime.ToolSet, name, arguments string) agentruntime.ToolResult {
	t.Helper()
	result, err := set.Executor.Execute(ctx, agentruntime.ToolCall{Name: name, Arguments: []byte(arguments)})
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func storedAttachments(t *testing.T, h *conversationHarness) int {
	t.Helper()
	var count int
	if err := h.db.QueryRowContext(h.ctx, `SELECT COUNT(*) FROM conversation_attachments`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func countFiles(t *testing.T, root string) int {
	t.Helper()
	count := 0
	err := filepath.WalkDir(root, func(_ string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !entry.IsDir() {
			count++
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return count
}
