// The chat is derived from the allowlist rather than from the request, so a file can only ever
// reach the principal it belongs to.
package delivery

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
)

var ErrNoChat = errors.New("principal has no active Telegram chat")

type Chats interface {
	ResolveActiveChat(ctx context.Context, principalID string) (int64, bool, error)
}

type Documents interface {
	SendDocument(ctx context.Context, chatID int64, name string, body io.Reader, size int64) error
	SendPhoto(ctx context.Context, chatID, replyToMessageID int64, image []byte, caption string) error
}

// Telegram's limit for a photo; a larger picture is sent as a document.
const maximumPhotoBytes = 10 << 20

// Body is always closed by SendFile.
type File struct {
	Name string
	Size int64
	Body io.ReadCloser
}

type Service struct {
	chats     Chats
	documents Documents
	logger    *slog.Logger
}

func NewService(chats Chats, documents Documents, logger *slog.Logger) (*Service, error) {
	if chats == nil {
		return nil, fmt.Errorf("delivery chats are required")
	}
	if documents == nil {
		return nil, fmt.Errorf("delivery documents are required")
	}
	if logger == nil {
		return nil, fmt.Errorf("delivery logger is required")
	}
	return &Service{chats: chats, documents: documents, logger: logger}, nil
}

// Owns file.Body from the moment it is called and closes it on every path.
func (s *Service) SendFile(ctx context.Context, principalID string, file File) error {
	if file.Body == nil {
		return fmt.Errorf("delivered file has no content")
	}
	defer file.Body.Close()
	if principalID == "" || file.Name == "" || file.Size <= 0 {
		return fmt.Errorf("delivered file is incomplete")
	}

	chatID, found, err := s.chats.ResolveActiveChat(ctx, principalID)
	if err != nil {
		return fmt.Errorf("resolve chat for delivery: %w", err)
	}
	if !found {
		return ErrNoChat
	}
	if err := s.documents.SendDocument(ctx, chatID, file.Name, file.Body, file.Size); err != nil {
		return fmt.Errorf("upload document to Telegram: %w", err)
	}

	s.logger.InfoContext(ctx, "delivery.file.sent", "principal_id", principalID, "size_bytes", file.Size)
	return nil
}

func (s *Service) SendImage(ctx context.Context, principalID, name string, image []byte) error {
	if principalID == "" || name == "" || len(image) == 0 {
		return fmt.Errorf("delivered image is incomplete")
	}
	chatID, found, err := s.chats.ResolveActiveChat(ctx, principalID)
	if err != nil {
		return fmt.Errorf("resolve chat for delivery: %w", err)
	}
	if !found {
		return ErrNoChat
	}
	if len(image) > maximumPhotoBytes {
		if err := s.documents.SendDocument(ctx, chatID, name, bytes.NewReader(image), int64(len(image))); err != nil {
			return fmt.Errorf("upload image document to Telegram: %w", err)
		}
	} else if err := s.documents.SendPhoto(ctx, chatID, 0, image, ""); err != nil {
		return fmt.Errorf("upload photo to Telegram: %w", err)
	}

	s.logger.InfoContext(ctx, "delivery.image.sent", "principal_id", principalID, "size_bytes", len(image))
	return nil
}
