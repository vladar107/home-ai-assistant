// Every phrase sent is kept for good, so none repeats however long ago it was sent.
package dutchphrase

import (
	"context"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/vladar107/home-ai-assistant/internal/integration"
)

var Switch = integration.Switch{Integration: "dutch-phrase", Name: "Dutch phrase"}

const (
	MaximumPhraseRunes = 120
	MaximumTextRunes   = 200

	DateLayout = "2006-01-02"
)

type Phrase struct {
	PrincipalID      string
	LocalDate        string
	Phrase           string
	Normalized       string
	Usage            string
	Translation      string
	UsageTranslation string
	Note             string
	CreatedAt        time.Time
}

type Repository interface {
	LoadDutchPhrase(ctx context.Context, principalID, localDate string) (Phrase, bool, error)
	// Newest first.
	RecentDutchPhrases(ctx context.Context, principalID string, limit int) ([]string, error)
	SentDutchPhrases(ctx context.Context, principalID string, normalized []string) (map[string]bool, error)
	// inserted is false when the principal already holds a phrase for its date or its normalized
	// form.
	InsertDutchPhrase(ctx context.Context, phrase Phrase) (inserted bool, err error)
}

func Normalize(phrase string) string {
	stripped := strings.Map(func(r rune) rune {
		if unicode.IsPunct(r) {
			return -1
		}
		return unicode.ToLower(r)
	}, phrase)
	return strings.Join(strings.Fields(stripped), " ")
}

// Rejects what would break the block's markup: Telegram turns "://" into a link, and a space, | or
// * at either end would break a spoiler or close it or bold early.
func validText(text string, maximum int, optional bool) bool {
	if text == "" {
		return optional
	}
	return utf8.ValidString(text) && utf8.RuneCountInString(text) <= maximum && strings.TrimSpace(text) == text &&
		!strings.ContainsAny(text, "\n\r\u2028\u2029`[") && !strings.Contains(text, "**") && !strings.Contains(text, "||") && !strings.Contains(text, "://") &&
		!strings.HasPrefix(text, ">") && strings.Trim(text, "|*") == text
}

func (p Phrase) Valid() bool {
	if _, err := time.Parse(DateLayout, p.LocalDate); err != nil {
		return false
	}
	return validText(p.Phrase, MaximumPhraseRunes, false) && p.Normalized != "" && p.Normalized == Normalize(p.Phrase) &&
		validText(p.Usage, MaximumTextRunes, false) && validText(p.Translation, MaximumTextRunes, false) &&
		validText(p.UsageTranslation, MaximumTextRunes, false) && validText(p.Note, MaximumTextRunes, true)
}
