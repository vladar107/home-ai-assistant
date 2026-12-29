package telegram

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"time"

	"github.com/vladar107/home-ai-assistant/internal/attachment"
	"github.com/vladar107/home-ai-assistant/internal/locale"
)

const (
	defaultMediaQuiet = 3 * time.Second
	// The wait is bounded because every other update waits with it.
	maximumMediaQuiets = 3
	// Nothing in a typed text tells that a forward follows it, so each one waits, but for this share
	// of the time.
	textQuietShare = 3

	// The files of one turn are held in memory until it is stored. This fits an album of ten files
	// of the largest size.
	maximumRunBytes = 10 * attachment.MaximumFileBytes

	maximumSkippedNameRunes = 60
)

var (
	imageTooLargeReply = locale.T("That image is too large for me to hold; images must stay under 5 MB.", "Это изображение слишком большое, я не могу его сохранить; изображения должны быть меньше 5 МБ.")
	videoName          = locale.T("video", "видео")
	stickerName        = locale.T("sticker", "стикер")
	recordingName      = locale.T("recording", "запись")
	fileTooLargeReply  = locale.T("That file is too large for me to hold; files must stay under 20 MB.", "Этот файл слишком большой, я не могу его сохранить; файлы должны быть меньше 20 МБ.")
)

// Any other image type is kept as a file the model can be told about but cannot look at.
var inlineImageTypes = map[string]struct{}{
	"image/jpeg": {},
	"image/png":  {},
	"image/gif":  {},
	"image/webp": {},
}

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

// Telegram lists renditions from smallest to largest and may omit the size, which is then
// discovered by the download itself.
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

// The second and third results name the file that cannot be taken and why. An error is a failure
// that should be retried with the update.
func (s *Service) fetchMedia(ctx context.Context, message *Message) ([]attachment.Incoming, string, string, error) {
	items, unsupported := classifyMedia(message)
	if unsupported != "" {
		return nil, unsupportedMediaName(ctx, unsupported), unsupportedMediaReply(ctx, unsupported), nil
	}
	var files []attachment.Incoming
	for _, item := range items {
		if s.attachments == nil {
			return nil, item.name, UnsupportedAttachmentReply.Format(ctx), nil
		}
		file, refusal, err := s.fetchFile(ctx, item)
		if err != nil || refusal != "" {
			return nil, item.name, refusal, err
		}
		file.Forwarded = message.Forwarded()
		files = append(files, file)
	}
	return files, "", "", nil
}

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

// A photo has no name, so the download path supplies its extension.
func fileName(item media, filePath string) string {
	if item.kind != attachment.KindImage || item.name != "photo.jpg" {
		return item.name
	}
	if extension := filepath.Ext(filePath); extension != "" {
		return "photo" + extension
	}
	return item.name
}

func attachmentTooLargeReply(ctx context.Context, item media) string {
	if item.kind == attachment.KindImage {
		return imageTooLargeReply.Format(ctx)
	}
	return fileTooLargeReply.Format(ctx)
}

func unsupportedMediaName(ctx context.Context, reason string) string {
	switch reason {
	case "audio":
		return recordingName.Format(ctx)
	case "video":
		return videoName.Format(ctx)
	default:
		return stickerName.Format(ctx)
	}
}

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
