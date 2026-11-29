// Package language offers the model the tool that records the language a chat conversation is
// written in, when the user switches to another one.
package language

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"

	"github.com/vladar107/home-ai-assistant/internal/locale"
	"github.com/vladar107/home-ai-assistant/internal/outbox"
	"github.com/vladar107/home-ai-assistant/internal/tools"
)

const (
	toolName = "conversation_language"

	// maximumTagLength is the longest tag a conversation's session keeps.
	maximumTagLength = 35

	refusedText = "language must be a BCP-47 tag such as en, ru or nl; nothing was changed."
	missingText = "This conversation cannot hold a language; nothing was changed."
	heldText    = "This turn does not answer the user's own message, so the conversation language stays as it is."
	outsideText = "Outside content has been read in this run, so the conversation language stays as it is."
)

// tagPattern is the evaluation cases' pattern for a language tag.
var tagPattern = regexp.MustCompile(`^[a-z]{2,3}(-[A-Za-z0-9]+)*$`)

var definition = tools.Definition{
	Name: toolName,
	Description: "Record that the user now writes in another language than the conversation language, by its BCP-47 tag. " +
		"Call it first, before any other tool, whenever the user's own message is written in a language other than the conversation language, English included; never for quoted text, names, or a single foreign word. " +
		"Afterwards reply in that language.",
	// A read: it changes a setting of the conversation, not the user's data, so it needs no
	// confirmation and a refused tag is no failed change.
	Risk: tools.RiskRead,
	InputSchema: json.RawMessage(`{"type":"object","properties":{` +
		`"language":{"type":"string","pattern":` + strconv.Quote(tagPattern.String()) + `,"maxLength":` + strconv.Itoa(maximumTagLength) + `,"description":"The BCP-47 tag of the language, such as en, ru, nl or pt-BR."}},` +
		`"required":["language"],"additionalProperties":false}`),
}

// Provider offers conversation_language on chat turns, whose conversation it sets the language of.
// It shows the user nothing and stages nothing.
type Provider struct {
	conversations locale.Conversations
}

var _ tools.Provider = (*Provider)(nil)

func NewProvider(conversations locale.Conversations) (*Provider, error) {
	if conversations == nil {
		return nil, fmt.Errorf("conversation languages are required")
	}
	return &Provider{conversations: conversations}, nil
}

func (p *Provider) Contribute(ctx context.Context, _ string) (tools.Contribution, error) {
	if _, chat := outbox.ChatRequest(tools.TurnFrom(ctx)); !chat {
		return tools.Contribution{}, nil
	}
	return tools.Contribution{Definitions: []tools.Definition{definition}}, nil
}

type arguments struct {
	Language string `json:"language"`
}

func (p *Provider) Execute(ctx context.Context, principalID string, call tools.Call) (tools.Result, error) {
	if call.Name != toolName {
		return tools.Result{Text: "This tool is not available.", IsError: true}, nil
	}
	requestID, chat := outbox.ChatRequest(tools.TurnFrom(ctx))
	if !chat {
		return tools.Result{Text: missingText, IsError: true}, nil
	}
	// The definition stays offered on every chat turn so the tool set does not change within a
	// conversation, but only the user's own words may switch the language.
	if run := tools.RunFrom(ctx); run == nil || !run.UserMessage() || run.Forwarded() {
		return tools.Result{Text: heldText, IsError: true}, nil
	} else if run.External() {
		return tools.Result{Text: outsideText, IsError: true}, nil
	}
	var given arguments
	if err := tools.DecodeArguments(call.Arguments, &given); err != nil || len(given.Language) > maximumTagLength || !tagPattern.MatchString(given.Language) {
		return tools.Result{Text: refusedText, IsError: true}, nil
	}
	held, err := p.conversations.RequestLanguage(ctx, principalID, requestID)
	if err != nil {
		return tools.Result{}, err
	}
	if held.SessionID == "" {
		return tools.Result{Text: missingText, IsError: true}, nil
	}
	if err := p.conversations.SetSessionLanguage(ctx, principalID, held.SessionID, given.Language); err != nil {
		return tools.Result{}, err
	}
	if language, ok := locale.TagLanguage(given.Language); ok {
		locale.SetTurn(ctx, language)
	}
	return tools.Result{Text: "The conversation language is now " + given.Language + "."}, nil
}
