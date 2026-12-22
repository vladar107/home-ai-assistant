package locale

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
)

type ConversationLanguage struct {
	SessionID string
	Tag       string
	Fixed     Language
	HasFixed  bool
}

type Conversations interface {
	LaneLanguage(ctx context.Context, principalID string, threadID int64) (ConversationLanguage, error)
	// It must still answer once that conversation is closed.
	RequestLanguage(ctx context.Context, principalID, requestID string) (ConversationLanguage, error)
	// A tag of English or Russian also becomes the conversation's fixed language; any other tag
	// keeps the fixed language it had.
	SetSessionLanguage(ctx context.Context, principalID, sessionID, tag string) error
}

func TagLanguage(tag string) (Language, bool) {
	primary, _, _ := strings.Cut(strings.TrimSpace(tag), "-")
	return Parse(strings.ToLower(primary))
}

// Without preferences, or when the choice cannot be read, the context's language stands in for the
// choice, and the error is returned for the caller to log.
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

// A failed read is returned with a context that still carries the fallback.
func ForLane(ctx context.Context, conversations Conversations, preferences Preferences, principalID string, threadID int64) (context.Context, error) {
	var conversation ConversationLanguage
	var err error
	if conversations != nil && principalID != "" {
		conversation, err = conversations.LaneLanguage(ctx, principalID, threadID)
	}
	return withFixed(ctx, preferences, principalID, conversation, err)
}

// A failed read is returned with a context that still carries the fallback.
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

type turnCell struct {
	language atomic.Uint32
}

type turnCellKey struct{}

// From reads the latest value from any goroutine, until a context below this one sets another
// language With.
func WithTurn(ctx context.Context, language Language) context.Context {
	cell := &turnCell{}
	cell.language.Store(uint32(language))
	return context.WithValue(context.WithValue(ctx, turnCellKey{}, cell), languageKey{}, cell)
}

func SetTurn(ctx context.Context, language Language) bool {
	cell, ok := ctx.Value(turnCellKey{}).(*turnCell)
	if !ok {
		return false
	}
	cell.language.Store(uint32(language))
	return true
}
