// Nothing is copied out of Pi's session files: every title, match, and excerpt is read when it is
// asked for.
package history

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/vladar107/home-ai-assistant/internal/clip"
	"github.com/vladar107/home-ai-assistant/internal/conversation"
	"github.com/vladar107/home-ai-assistant/internal/prompt"
)

const (
	maximumSessions = 200
	// The bytes of photos do not count, since they are never held in memory. A longer entry is
	// skipped.
	maximumFileBytes = 32 << 20
	maximumLineBytes = 4 << 20
	titleRunes       = 60
)

type Sessions interface {
	ConversationSessions(ctx context.Context, principalID string, limit int) ([]conversation.SessionRecord, error)
}

type Directories interface {
	SessionDirectory(principalID string) (string, error)
}

type Placeholders interface {
	ResolveText(ctx context.Context, principalID, text string) (string, error)
}

type Telemetry interface {
	RecordConversationSearch(ctx context.Context, principal, outcome string)
}

type Service struct {
	sessions     Sessions
	directories  Directories
	placeholders Placeholders
	location     *time.Location
	telemetry    Telemetry
}

var _ conversation.History = (*Service)(nil)

// A nil location means UTC.
func NewService(sessions Sessions, directories Directories, placeholders Placeholders, location *time.Location, telemetry Telemetry) (*Service, error) {
	if sessions == nil {
		return nil, fmt.Errorf("conversation history sessions are required")
	}
	if directories == nil {
		return nil, fmt.Errorf("conversation history directories are required")
	}
	if placeholders == nil {
		return nil, fmt.Errorf("conversation history placeholders are required")
	}
	if telemetry == nil {
		return nil, fmt.Errorf("conversation history telemetry is required")
	}
	if location == nil {
		location = time.UTC
	}
	return &Service{sessions: sessions, directories: directories, placeholders: placeholders, location: location, telemetry: telemetry}, nil
}

func (s *Service) Title(ctx context.Context, principalID, runtimeSessionID string) (string, error) {
	var title string
	err := s.messages(ctx, principalID, runtimeSessionID, func(message message) bool {
		if message.role != roleUser {
			return true
		}
		title = clip.Runes(oneLine(message.text), titleRunes)
		return false
	})
	return title, err
}

// Found is false when the reply was not recorded.
type Exchange struct {
	User  string
	Reply string
	Found bool
}

// Pi records no request IDs, so a reply is found by time. When the last message by then is the
// user's, the turn failed and nothing is found rather than an older reply.
func (s *Service) Exchanges(ctx context.Context, principalID, runtimeSessionID string, sentAt []time.Time) ([]Exchange, error) {
	var recorded []message
	if err := s.messages(ctx, principalID, runtimeSessionID, func(current message) bool {
		recorded = append(recorded, current)
		return true
	}); err != nil {
		return nil, err
	}
	exchanges := make([]Exchange, len(sentAt))
	for index, at := range sentAt {
		var lastUser string
		var last message
		for _, current := range recorded {
			if current.at.After(at) {
				break
			}
			if last.role == roleUser {
				lastUser = last.text
			}
			last = current
		}
		if last.role == roleAssistant {
			exchanges[index] = Exchange{User: lastUser, Reply: last.text, Found: true}
		}
	}
	return exchanges, nil
}

// A forwarded message is someone else's text, and the caller hands the result to turns that are not
// private, so neither forwarded messages nor private conversations count.
func (s *Service) LatestMessage(ctx context.Context, principalID string, threadID int64, anywhere bool) (string, bool, error) {
	sessions, err := s.sessions.ConversationSessions(ctx, principalID, maximumSessions)
	if err != nil {
		return "", false, err
	}
	for _, session := range sessions {
		if session.Private || !anywhere && session.ThreadID != threadID {
			continue
		}
		var latest string
		if err := s.messages(ctx, principalID, session.RuntimeSessionID, func(current message) bool {
			if current.role == roleUser && !current.forwarded {
				latest = current.text
			}
			return true
		}); err != nil {
			return "", false, err
		}
		if latest != "" {
			return latest, true, nil
		}
	}
	return "", false, nil
}

const (
	roleUser      = "user"
	roleAssistant = "assistant"
)

// Holds only what the user saw: no [system] lines, tool calls, tool results, or reasoning.
type message struct {
	role      string
	at        time.Time
	text      string
	forwarded bool
}

type sessionEntry struct {
	Type      string `json:"type"`
	ID        string `json:"id"`
	Timestamp string `json:"timestamp"`
	Message   *struct {
		Role       string          `json:"role"`
		Content    json.RawMessage `json:"content"`
		StopReason string          `json:"stopReason"`
	} `json:"message"`
}

// A session can span several files, because each working directory once got its own; they are read
// oldest first by their timestamped names.
func (s *Service) messages(ctx context.Context, principalID, runtimeSessionID string, visit func(message) bool) error {
	return s.entries(ctx, principalID, runtimeSessionID, false, visit)
}

// With empty set it also visits user messages left with no text of the user's own, so a caller can
// still tell where each turn started.
func (s *Service) entries(ctx context.Context, principalID, runtimeSessionID string, empty bool, visit func(message) bool) error {
	directory, err := s.directories.SessionDirectory(principalID)
	if err != nil {
		return err
	}
	info, err := os.Lstat(directory)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("inspect Pi session directory: %w", err)
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("Pi session directory must be a real directory")
	}
	entries, err := os.ReadDir(directory)
	if err != nil {
		return fmt.Errorf("list Pi session files: %w", err)
	}
	suffix := "_" + runtimeSessionID + ".jsonl"
	var names []string
	for _, entry := range entries {
		if entry.Type().IsRegular() && strings.HasSuffix(entry.Name(), suffix) {
			names = append(names, entry.Name())
		}
	}
	sort.Strings(names)
	for _, name := range names {
		more, err := s.readFile(ctx, principalID, filepath.Join(directory, name), runtimeSessionID, empty, visit)
		if err != nil {
			return err
		}
		if !more {
			return nil
		}
	}
	return nil
}

func (s *Service) readFile(ctx context.Context, principalID, path, runtimeSessionID string, empty bool, visit func(message) bool) (bool, error) {
	file, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return true, nil
	}
	if err != nil {
		return false, fmt.Errorf("open Pi session file: %w", err)
	}
	defer file.Close()

	reader := bufio.NewReader(file)
	header := true
	read := 0
	for {
		line, err := readLine(reader)
		if errors.Is(err, io.EOF) {
			return true, nil
		}
		if err != nil {
			return false, fmt.Errorf("read Pi session file: %w", err)
		}
		if read += len(line); read > maximumFileBytes {
			return true, nil
		}
		if line == nil {
			continue
		}
		var entry sessionEntry
		if json.Unmarshal(line, &entry) != nil {
			continue
		}
		if header {
			if entry.Type != "session" || entry.ID != runtimeSessionID {
				return true, nil
			}
			header = false
			continue
		}
		message, ok := s.readMessage(entry, empty)
		if !ok {
			continue
		}
		if message.text, err = s.placeholders.ResolveText(ctx, principalID, message.text); err != nil {
			return false, fmt.Errorf("resolve placeholders in Pi session text: %w", err)
		}
		if !visit(message) {
			return false, nil
		}
	}
}

// Quotes inside a JSON string are escaped, so this never matches text a message quotes.
var imageData = []byte(`"data":"`)

// Returns nil for a line still longer than maximumLineBytes without its image bytes, which is
// skipped.
func readLine(reader *bufio.Reader) ([]byte, error) {
	var line []byte
	oversized, inData, escaped := false, false, false
	for {
		chunk, err := reader.ReadSlice('\n')
		for len(chunk) > 0 && !oversized {
			if inData {
				end := 0
				for ; end < len(chunk) && (escaped || chunk[end] != '"'); end++ {
					escaped = !escaped && chunk[end] == '\\'
				}
				inData = end == len(chunk)
				chunk = chunk[end:]
				continue
			}
			// The marker may straddle two chunks.
			from := max(len(line)-len(imageData)+1, 0)
			kept := len(line)
			line = append(line, chunk...)
			if at := bytes.Index(line[from:], imageData); at >= 0 {
				inData = true
				line = line[:from+at+len(imageData)]
			}
			chunk = chunk[len(line)-kept:]
			if len(line) > maximumLineBytes {
				oversized, line = true, nil
			}
		}
		switch {
		case errors.Is(err, bufio.ErrBufferFull):
			continue
		case errors.Is(err, io.EOF):
			if len(line) == 0 && !oversized {
				return nil, io.EOF
			}
			return line, nil
		case err != nil:
			return nil, err
		}
		return line, nil
	}
}

func (s *Service) readMessage(entry sessionEntry, empty bool) (message, bool) {
	if entry.Type != "message" || entry.Message == nil {
		return message{}, false
	}
	var text string
	var forwarded bool
	switch entry.Message.Role {
	case roleUser:
		written, _, _ := strings.Cut(contentText(entry.Message.Content), prompt.ForwardedAlong)
		text, forwarded = userText(written), strings.Contains(written, prompt.Forwarded)
	case roleAssistant:
		if entry.Message.StopReason == "error" || entry.Message.StopReason == "aborted" {
			return message{}, false
		}
		text = strings.TrimSpace(contentText(entry.Message.Content))
	default:
		return message{}, false
	}
	if text == "" && !(empty && entry.Message.Role == roleUser) {
		return message{}, false
	}
	at, _ := time.Parse(time.RFC3339Nano, entry.Timestamp)
	return message{role: entry.Message.Role, at: at.In(s.location), text: text, forwarded: forwarded}, true
}

// A user message's content may also be a plain string.
func contentText(content json.RawMessage) string {
	var plain string
	if json.Unmarshal(content, &plain) == nil {
		return plain
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(content, &blocks) != nil {
		return ""
	}
	var texts []string
	for _, block := range blocks {
		if block.Type == "text" && strings.TrimSpace(block.Text) != "" {
			texts = append(texts, block.Text)
		}
	}
	return strings.Join(texts, "\n")
}

const attachedPrefix = "[Attached by the user]"

// The application adds [system] paragraphs before the user's message and the list of attached files
// after it.
func userText(text string) string {
	paragraphs := strings.Split(text, "\n\n")
	kept := paragraphs[:0]
	for _, paragraph := range paragraphs {
		trimmed := strings.TrimSpace(paragraph)
		if strings.HasPrefix(trimmed, prompt.Marker) || strings.HasPrefix(trimmed, attachedPrefix) {
			continue
		}
		kept = append(kept, paragraph)
	}
	return strings.TrimSpace(strings.Join(kept, "\n\n"))
}

func oneLine(text string) string {
	return strings.Join(strings.Fields(text), " ")
}
