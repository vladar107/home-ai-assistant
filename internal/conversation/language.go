package conversation

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"unicode"

	"github.com/vladar107/home-ai-assistant/internal/locale"
)

const minimumScriptLetters = 20

const (
	ScriptLatin    = "latin"
	ScriptCyrillic = "cyrillic"
)

// Primary subtags; every other tag counts as Latin script.
var cyrillicLanguages = []string{"ru", "uk", "be", "bg", "sr", "mk", "kk", "ky", "tg", "mn"}

// Needs at least 80% of the letters in one script; "" when the text is too short or mixed.
func textScript(text string) string {
	letters, latin, cyrillic := 0, 0, 0
	for _, r := range text {
		if !unicode.IsLetter(r) {
			continue
		}
		letters++
		switch {
		case unicode.Is(unicode.Cyrillic, r):
			cyrillic++
		case unicode.Is(unicode.Latin, r):
			latin++
		}
	}
	switch {
	case letters < minimumScriptLetters:
		return ""
	case cyrillic*5 >= letters*4:
		return ScriptCyrillic
	case latin*5 >= letters*4:
		return ScriptLatin
	}
	return ""
}

func tagScript(tag string) string {
	primary, _, _ := strings.Cut(strings.TrimSpace(tag), "-")
	if primary == "" {
		return ""
	}
	if slices.Contains(cyrillicLanguages, strings.ToLower(primary)) {
		return ScriptCyrillic
	}
	return ScriptLatin
}

// Only the user's message is read, so a wrong reply can never set the language. Every switch but
// this plain-Cyrillic one is left to the model's conversation_language.
func (s *Service) conversationLanguage(ctx context.Context, request Request) string {
	if s.config.Conversations == nil {
		return ""
	}
	fallback := locale.From(ctx).String()
	held, err := s.config.Conversations.RequestLanguage(ctx, request.PrincipalID, request.ID)
	if err != nil {
		s.telemetry.ContextLogger(ctx, s.logger).WarnContext(ctx, "conversation.language.load_failed", "principal_id", request.PrincipalID, "error", err)
		return fallback
	}
	tag := cmp.Or(held.Tag, fallback)
	// A continuation's or a reconsider's message is the bot's own, and a forwarded one someone
	// else's.
	if held.SessionID == "" || ownMessage(request.Message) || request.onlyForwarded() ||
		tagScript(tag) == ScriptCyrillic || textScript(request.Message) != ScriptCyrillic {
		return tag
	}
	if err := s.config.Conversations.SetSessionLanguage(ctx, request.PrincipalID, held.SessionID, locale.Russian.String()); err != nil {
		s.telemetry.ContextLogger(ctx, s.logger).WarnContext(ctx, "conversation.language.save_failed", "principal_id", request.PrincipalID, "error", err)
		return tag
	}
	locale.SetTurn(ctx, locale.Russian)
	return locale.Russian.String()
}

// Read after the turn so a switch the model made counts.
func (s *Service) recordLanguageMismatch(ctx context.Context, request Request, reply string) {
	written := textScript(reply)
	if s.config.Conversations == nil || written == "" {
		return
	}
	held, err := s.config.Conversations.RequestLanguage(ctx, request.PrincipalID, request.ID)
	if err != nil || held.SessionID == "" || tagScript(cmp.Or(held.Tag, locale.From(ctx).String())) == written {
		return
	}
	s.telemetry.RecordLanguageMismatch(ctx, request.PrincipalID, written)
}
