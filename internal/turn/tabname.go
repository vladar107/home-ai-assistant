package turn

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/vladar107/home-ai-assistant/internal/modelreply"
	agentruntime "github.com/vladar107/home-ai-assistant/internal/runtime"
)

const (
	tabNameRunes      = 32
	tabNameInputRunes = 1000
)

var errInvalidTabName = errors.New("the model did not answer with a usable tab name")

type TabName struct {
	Name string
	Icon string
}

func (e *Engine) NameTab(ctx context.Context, principalID, message, reply string, icons []string) (TabName, error) {
	connected, err := e.gate.Ready(ctx, principalID)
	if err != nil {
		return TabName{}, err
	}
	if !connected {
		return TabName{}, errNotConnected
	}
	sessionID, err := NewID()
	if err != nil {
		return TabName{}, err
	}
	iconLine := "Choose no icon: leave \"icon\" empty."
	if len(icons) > 0 {
		iconLine = "For \"icon\", choose the one of these emoji that fits the topic best, or leave it empty when none fits: " + strings.Join(icons, " ")
	}
	result, err := e.runtime.Run(ctx, agentruntime.RunRequest{
		PrincipalID: principalID,
		SessionID:   sessionID,
		Message: "[system] Name the chat tab that holds the conversation below. The name says what the conversation is about in at most " +
			"three words and " + strconv.Itoa(tabNameRunes) + " characters, in the language the user writes in, on one line, with no emoji, quotes, or links. " +
			iconLine + "\nReply with only a JSON object: {\"name\":\"…\",\"icon\":\"…\"}\n\n" +
			"User:\n" + capRunes(message, tabNameInputRunes) + "\n\nAssistant:\n" + capRunes(reply, tabNameInputRunes),
	}, discardEvents{})
	if err != nil {
		return TabName{}, err
	}
	return parseTabName(result.Final, icons)
}

func parseTabName(answer string, icons []string) (TabName, error) {
	decoder := json.NewDecoder(strings.NewReader(modelreply.Unfence(answer)))
	decoder.DisallowUnknownFields()
	var chosen struct {
		Name *string `json:"name"`
		Icon string  `json:"icon"`
	}
	if err := decoder.Decode(&chosen); err != nil || chosen.Name == nil || decoder.More() {
		return TabName{}, errInvalidTabName
	}
	name := strings.TrimSpace(*chosen.Name)
	if !validTabName(name) {
		return TabName{}, errInvalidTabName
	}
	named := TabName{Name: name}
	if icon := plainEmoji(chosen.Icon); icon != "" {
		for _, offered := range icons {
			if plainEmoji(offered) == icon {
				named.Icon = offered
				break
			}
		}
	}
	return named, nil
}

// Telegram shows a bare domain such as example.com as a link.
var domainLike = regexp.MustCompile(`[\p{L}\p{N}]\.\p{L}{2,}`)

// The reply a name is chosen from may carry outside text, and Telegram links domains and mentions,
// so those and invisible characters such as bidi overrides are refused.
func validTabName(name string) bool {
	if name == "" || !utf8.ValidString(name) || utf8.RuneCountInString(name) > tabNameRunes {
		return false
	}
	if strings.ContainsFunc(name, func(r rune) bool {
		return r != ' ' && (!unicode.IsPrint(r) || unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp))
	}) {
		return false
	}
	lower := strings.ToLower(name)
	return !strings.Contains(lower, "@") && !domainLike.MatchString(lower) &&
		!strings.Contains(lower, "://") && !strings.Contains(lower, "www.") && !strings.Contains(lower, "t.me/")
}

// Telegram and models add or leave out the variation selector freely.
func plainEmoji(emoji string) string {
	return strings.ReplaceAll(strings.TrimSpace(emoji), "\uFE0F", "")
}

func capRunes(text string, limit int) string {
	if runes := []rune(text); len(runes) > limit {
		return string(runes[:limit])
	}
	return text
}
