package telegram

import (
	"cmp"
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/vladar107/home-ai-assistant/internal/attachment"
	"github.com/vladar107/home-ai-assistant/internal/clip"
	"github.com/vladar107/home-ai-assistant/internal/locale"
)

const (
	// defaultMediaQuiet is how long the poller waits after a photo or a file for the next one.
	defaultMediaQuiet = 3 * time.Second
	// maximumMediaQuiets bounds that wait, since every other update waits with it.
	maximumMediaQuiets = 3

	// maximumRunBytes bounds the files of one turn, which are held in memory until it is stored. It
	// fits an album of ten files of the largest size.
	maximumRunBytes = 10 * attachment.MaximumFileBytes

	maximumSkippedNameRunes = 60
)

var (
	imageTooLargeReply = locale.T("That image is too large for me to hold; images must stay under 5 MB.", "Это изображение слишком большое, я не могу его сохранить; изображения должны быть меньше 5 МБ.")
	videoName          = locale.T("video", "видео")
	fileTooLargeReply  = locale.T("That file is too large for me to hold; files must stay under 20 MB.", "Этот файл слишком большой, я не могу его сохранить; файлы должны быть меньше 20 МБ.")
)

// inlineImageTypes are the picture formats worth sending to the model as an image. Any other
// image type is kept as a file the model can be told about but cannot look at.
var inlineImageTypes = map[string]struct{}{
	"image/jpeg": {},
	"image/png":  {},
	"image/gif":  {},
	"image/webp": {},
}

// media is one attachment a message carried, before it has been downloaded.
type media struct {
	fileID   string
	kind     attachment.Kind
	name     string
	mimeType string
	size     int64
}

func (m media) limit() int64 {
	if m.kind == attachment.KindImage {
		return attachment.MaximumImageBytes
	}
	return attachment.MaximumFileBytes
}

// classifyMedia reports what a message carried: the files that can be downloaded, or the reason
// the message holds something this application cannot pass to a model at all.
func classifyMedia(message *Message) ([]media, string) {
	switch {
	case message.Voice != nil, message.Audio != nil:
		return nil, "audio"
	case message.Video != nil, message.VideoNote != nil, message.Animation != nil:
		return nil, "video"
	case message.Sticker != nil:
		return nil, "sticker"
	}

	if size := largestPhoto(message.Photo); size != nil {
		return []media{{
			fileID:   size.FileID,
			kind:     attachment.KindImage,
			name:     "photo.jpg",
			mimeType: "image/jpeg",
			size:     size.FileSize,
		}}, ""
	}
	if document := message.Document; document != nil {
		return []media{documentMedia(document)}, ""
	}
	return nil, ""
}

// largestPhoto picks the best rendition the size limit allows. Telegram lists renditions from
// smallest to largest and may omit the size, which is then discovered by the download itself.
func largestPhoto(sizes []PhotoSize) *PhotoSize {
	var chosen *PhotoSize
	for index := range sizes {
		size := &sizes[index]
		if size.FileID == "" || size.FileSize > attachment.MaximumImageBytes {
			continue
		}
		if chosen == nil || size.FileSize >= chosen.FileSize {
			chosen = size
		}
	}
	if chosen == nil && len(sizes) > 0 {
		// Every rendition is too large, which the caller reports rather than silently ignoring.
		return &PhotoSize{FileID: sizes[0].FileID, FileSize: sizes[0].FileSize}
	}
	return chosen
}

func documentMedia(document *MediaFile) media {
	name := strings.TrimSpace(document.FileName)
	if name == "" {
		name = "file"
	}
	mimeType := strings.TrimSpace(document.MimeType)
	if mimeType == "" {
		mimeType = "application/octet-stream"
	}
	kind := attachment.KindFile
	if _, inline := inlineImageTypes[strings.ToLower(mimeType)]; inline && document.FileSize <= attachment.MaximumImageBytes {
		kind = attachment.KindImage
	}
	return media{fileID: document.FileID, kind: kind, name: name, mimeType: mimeType, size: document.FileSize}
}

// joinsMedia reports whether an update carries only a photo or a file and may share a turn with the
// ones sent next to it. A video joins too, so the one in an album does not split it. A caption
// that starts with "/" stands alone, since /restore is read from one.
func joinsMedia(update Update) bool {
	if !newPrivateMessage(update) {
		return false
	}
	message := update.Message
	if len(message.Photo) == 0 && message.Document == nil && message.Video == nil && message.Animation == nil {
		return false
	}
	return message.Text == "" && message.Location == nil && message.Venue == nil &&
		message.Voice == nil && message.Audio == nil && message.VideoNote == nil && message.Sticker == nil &&
		!strings.HasPrefix(strings.TrimSpace(message.Caption), "/")
}

// mediaBytes is the declared size of what a message carries and would be downloaded.
func mediaBytes(message *Message) int64 {
	var total int64
	items, _ := classifyMedia(message)
	for _, item := range items {
		if item.size <= item.limit() {
			total += item.size
		}
	}
	return total
}

// settleMedia waits for the rest of an album, which Telegram delivers as one message per photo and
// may split between batches. While the batch ends in a photo or a file of an authorized user, it is
// fetched again from the same offset, which confirms nothing, until no more arrives.
func (s *Service) settleMedia(ctx context.Context, offset int64, updates []Update) []Update {
	if s.conversation == nil || s.attachments == nil {
		return updates
	}
	deadline := time.Now().Add(maximumMediaQuiets * s.mediaQuiet)
	for time.Now().Before(deadline) {
		last, found := newestUpdate(updates)
		if !found || last.UpdateID < offset || !joinsMedia(last) || s.mergingPrincipal(ctx, last.Message.From) == "" {
			return updates
		}
		if !waitForRetry(ctx, min(s.mediaQuiet, time.Until(deadline))) {
			return updates
		}
		grown, err := s.client.GetUpdates(ctx, offset)
		if err != nil {
			return updates
		}
		newest, found := newestUpdate(grown)
		if !found || newest.UpdateID <= last.UpdateID {
			return updates
		}
		updates = grown
	}
	return updates
}

func newestUpdate(updates []Update) (Update, bool) {
	if len(updates) == 0 {
		return Update{}, false
	}
	return slices.MaxFunc(updates, func(left, right Update) int {
		return cmp.Compare(left.UpdateID, right.UpdateID)
	}), true
}

// fetchMedia downloads what the messages of one turn carried. It returns the files, a reply about
// those this application refuses to hold, or an error for a failure that should be retried with
// the update.
func (s *Service) fetchMedia(ctx context.Context, messages []*Message) ([]attachment.Incoming, string, error) {
	if s.attachments == nil {
		return nil, UnsupportedAttachmentReply.Format(ctx), nil
	}
	var files []attachment.Incoming
	var refusals []string
	for index, message := range messages {
		name, refusal := videoName.Format(ctx), ""
		items, unsupported := classifyMedia(message)
		if unsupported != "" {
			refusal = unsupportedMediaReply(ctx, unsupported)
		}
		for _, item := range items {
			file, reason, err := s.fetchFile(ctx, item)
			if err != nil {
				return nil, "", err
			}
			if reason != "" {
				name, refusal = item.name, reason
				continue
			}
			files = append(files, file)
		}
		if refusal == "" {
			continue
		}
		if len(messages) > 1 {
			refusal = skippedFileLine.Format(ctx, index+1, len(messages), clip.Runes(name, maximumSkippedNameRunes), refusal)
		}
		refusals = append(refusals, refusal)
	}
	return files, strings.Join(refusals, "\n"), nil
}

// fetchFile downloads one file, or returns the reply that refuses it.
func (s *Service) fetchFile(ctx context.Context, item media) (attachment.Incoming, string, error) {
	if item.fileID == "" {
		return attachment.Incoming{}, AttachmentUnavailableText.Format(ctx), nil
	}
	if item.size > item.limit() {
		return attachment.Incoming{}, attachmentTooLargeReply(ctx, item), nil
	}
	reference, err := s.client.GetFile(ctx, item.fileID)
	if err != nil {
		if isPermanentFileError(err) {
			return attachment.Incoming{}, AttachmentUnavailableText.Format(ctx), nil
		}
		return attachment.Incoming{}, "", err
	}
	data, err := s.client.DownloadFile(ctx, reference.FilePath, item.limit())
	if err != nil {
		var oversized *oversizedFileError
		if errors.As(err, &oversized) {
			return attachment.Incoming{}, attachmentTooLargeReply(ctx, item), nil
		}
		if isPermanentFileError(err) {
			return attachment.Incoming{}, AttachmentUnavailableText.Format(ctx), nil
		}
		return attachment.Incoming{}, "", err
	}
	return attachment.Incoming{
		Kind:     item.kind,
		FileName: fileName(item, reference.FilePath),
		MimeType: item.mimeType,
		Data:     data,
	}, "", nil
}

// fileName prefers the name the sender gave. A photo has none, so the download path supplies its
// extension.
func fileName(item media, filePath string) string {
	if item.kind != attachment.KindImage || item.name != "photo.jpg" {
		return item.name
	}
	if extension := filepath.Ext(filePath); extension != "" {
		return "photo" + extension
	}
	return item.name
}

// attachmentTooLargeReply names the limit the file passed, in the units the sender thinks in.
func attachmentTooLargeReply(ctx context.Context, item media) string {
	if item.kind == attachment.KindImage {
		return imageTooLargeReply.Format(ctx)
	}
	return fileTooLargeReply.Format(ctx)
}

// unsupportedMediaReply answers a message carrying something no model reachable here can read.
func unsupportedMediaReply(ctx context.Context, reason string) string {
	switch reason {
	case "audio":
		return UnsupportedAudioReply.Format(ctx)
	case "video":
		return UnsupportedVideoReply.Format(ctx)
	default:
		return UnsupportedStickerReply.Format(ctx)
	}
}

func isPermanentFileError(err error) bool {
	var permanent interface{ Permanent() bool }
	return errors.As(err, &permanent) && permanent.Permanent()
}
