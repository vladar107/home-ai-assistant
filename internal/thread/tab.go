package thread

import "time"

// A fixed name never follows the tab's topic.
const (
	NamedByBot   = "bot"
	NamedByUser  = "user"
	NamedByFixed = "fixed"
)

type Tab struct {
	ThreadID          int64
	Name              string
	NamedBy           string
	IconCustomEmojiID string
	NamedSessionID    string
	Subject           string
	Confirmed         bool
	CreatedAt         time.Time
}
