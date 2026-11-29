package conversation

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"unicode"

	"github.com/vladar107/home-ai-assistant/internal/locale"
)

// minimumScriptLetters is how many letters a text needs before its script is told.
const minimumScriptLetters = 20

// Scripts a text is plainly written in, as RecordLanguageMismatch labels them.
const (
	ScriptLatin    = "latin"
	ScriptCyrillic = "cyrillic"
)

// cyrillicLanguages are the primary subtags of the languages written in Cyrillic; every other tag
// counts as Latin script.
var cyrillicLanguages = []string{"ru", "uk", "be", "bg", "sr", "mk", "kk", "ky", "tg", "mn"}

// textScript returns the script at least 80% of a text's letters are written in, Latin or
// Cyrillic, and "" for a text of fewer than minimumScriptLetters letters or of mixed or other
// scripts.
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

// tagScript returns the script a language is written in by its tag's primary subtag, and "" for
// no tag.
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

// conversationLanguage returns the tag of the language a chat request's conversation is written
// in, for the turn's line. When the user's own message is plainly Cyrillic while that language is
// not written in Cyrillic, it first switches the conversation and the rest of the request to
// Russian. Only the user's message is read, so a wrong reply can never set the language, and no
// other switch is made here: the model makes it with conversation_language. Without the
// conversations' store it returns "" and the turn gets no line.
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
	if held.SessionID == "" || ownMessage(request.Message) || request.Forwarded ||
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

// recordLanguageMismatch counts a chat reply written plainly in another script than its
// conversation's language, read after the turn so a switch the model made counts, with the
// turn's fixed language standing in for a missing tag as on the turn's line. It changes nothing.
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
