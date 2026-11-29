package locale

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
)

// ConversationLanguage is the language one conversation is written in. The zero value is a
// conversation that holds none, or one that was not found.
type ConversationLanguage struct {
	// SessionID is the conversation's session, empty when none was found.
	SessionID string
	// Tag is the BCP-47 tag of the language the user writes in, such as "nl"; empty when none was
	// set.
	Tag string
	// Fixed is the last English or Russian language the conversation held, which its fixed texts
	// are written in, when HasFixed is set.
	Fixed    Language
	HasFixed bool
}

// Conversations keeps the language each conversation is written in, on its session.
type Conversations interface {
	// LaneLanguage returns the language of the principal's active conversation in a tab, zero
	// when the tab has none.
	LaneLanguage(ctx context.Context, principalID string, threadID int64) (ConversationLanguage, error)
	// RequestLanguage returns the language of the conversation a chat request was made in, even
	// once that conversation is closed; zero when the request is unknown.
	RequestLanguage(ctx context.Context, principalID, requestID string) (ConversationLanguage, error)
	// SetSessionLanguage records the BCP-47 tag of the language the user writes in on one of the
	// principal's conversations. A tag of English or Russian, see TagLanguage, also becomes the
	// conversation's fixed language; any other tag keeps the fixed language it had.
	SetSessionLanguage(ctx context.Context, principalID, sessionID, tag string) error
}

// TagLanguage returns the language of the catalog a BCP-47 tag names by its primary subtag, such
// as English for "en-GB", and false for a language the catalog does not have.
func TagLanguage(tag string) (Language, bool) {
	primary, _, _ := strings.Cut(strings.TrimSpace(tag), "-")
	return Parse(strings.ToLower(primary))
}

// FixedLanguage returns the language a conversation's fixed texts are written in: its own last
// English or Russian, else the principal's choice, else English. Without preferences, or when the
// choice cannot be read, the context's language stands in for the choice, and the error is
// returned for the caller to log.
func FixedLanguage(ctx context.Context, preferences Preferences, principalID string, conversation ConversationLanguage) (Language, error) {
	if conversation.HasFixed {
		return conversation.Fixed, nil
	}
	if preferences == nil || principalID == "" {
		return From(ctx), nil
	}
	language, chosen, err := preferences.LoadLanguage(ctx, principalID)
	if err != nil {
		return From(ctx), err
	}
	if !chosen {
		return English, nil
	}
	return language, nil
}

// ForLane returns a context that carries the fixed language of the principal's active
// conversation in a tab, as FixedLanguage gives it. A failed read is returned with the context
// that carries the fallback.
func ForLane(ctx context.Context, conversations Conversations, preferences Preferences, principalID string, threadID int64) (context.Context, error) {
	var conversation ConversationLanguage
	var err error
	if conversations != nil && principalID != "" {
		conversation, err = conversations.LaneLanguage(ctx, principalID, threadID)
	}
	return withFixed(ctx, preferences, principalID, conversation, err)
}

// ForRequest returns a context that carries the fixed language of the conversation a chat request
// was made in, as FixedLanguage gives it. A failed read is returned with the context that carries
// the fallback.
func ForRequest(ctx context.Context, conversations Conversations, preferences Preferences, principalID, requestID string) (context.Context, error) {
	var conversation ConversationLanguage
	var err error
	if conversations != nil && principalID != "" && requestID != "" {
		conversation, err = conversations.RequestLanguage(ctx, principalID, requestID)
	}
	return withFixed(ctx, preferences, principalID, conversation, err)
}

func withFixed(ctx context.Context, preferences Preferences, principalID string, conversation ConversationLanguage, loadErr error) (context.Context, error) {
	if principalID == "" {
		return ctx, loadErr
	}
	language, err := FixedLanguage(ctx, preferences, principalID, conversation)
	return With(ctx, language), errors.Join(loadErr, err)
}

// turnCell is the language of one running turn, which the turn changes when the user switches
// language and its goroutines read.
type turnCell struct {
	language atomic.Uint32
}

type turnCellKey struct{}

// WithTurn returns a context for one turn whose language starts as the given one and changes with
// SetTurn. From reads its latest value from any goroutine, until a context below it sets another
// language With.
func WithTurn(ctx context.Context, language Language) context.Context {
	cell := &turnCell{}
	cell.language.Store(uint32(language))
	return context.WithValue(context.WithValue(ctx, turnCellKey{}, cell), languageKey{}, cell)
}

// SetTurn changes the language of the turn the context belongs to, and reports false for a
// context outside a turn.
func SetTurn(ctx context.Context, language Language) bool {
	cell, ok := ctx.Value(turnCellKey{}).(*turnCell)
	if !ok {
		return false
	}
	cell.language.Store(uint32(language))
	return true
}
