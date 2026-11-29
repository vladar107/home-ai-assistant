package telegram

import (
	"context"
	"log/slog"

	"github.com/vladar107/home-ai-assistant/internal/locale"
	"github.com/vladar107/home-ai-assistant/internal/thread"
)

const languageSectionPrefix = "language"

// activeChats finds the private chat of a principal, whose slash menu follows their language.
type activeChats interface {
	ResolveActiveChat(ctx context.Context, principalID string) (int64, bool, error)
}

// languageChoices are the buttons of the Language page, each written in its own language so a
// user who cannot read the current one can still find theirs.
var languageChoices = []struct {
	language locale.Language
	label    string
}{
	{locale.English, "English"},
	{locale.Russian, "Русский"},
}

var (
	languageSettingLine = locale.T(
		"Setting: %s. My buttons, menus, and notices are written in it, and every new conversation starts in it.",
		"Настройка: %s. На нём написаны мои кнопки, меню и уведомления, и с него начинается каждый новый разговор.",
	)
	languageConversationLine = locale.T(
		"This conversation: %s. My replies, cards, and buttons follow the language you write in.",
		"Этот разговор: %s. Мои ответы, карточки и кнопки идут на том языке, на котором ты пишешь.",
	)
	languageNames = map[locale.Language]locale.Text{
		locale.English: locale.T("English", "английский"),
		locale.Russian: locale.T("Russian", "русский"),
	}
)

// languageLabel names a language of the catalog in the page's language.
func languageLabel(ctx context.Context, language locale.Language) string {
	return languageNames[language].Format(ctx)
}

// chosenLanguage is the principal's saved choice, English when none was saved.
func (l *languageSection) chosenLanguage(ctx context.Context, principalID string) (locale.Language, error) {
	language, chosen, err := l.service.languages.LoadLanguage(ctx, principalID)
	if err != nil || !chosen {
		return locale.English, err
	}
	return language, nil
}

// conversationLabel names the language of the tab's conversation, and a tag the catalog does not
// have as itself; a tab without a conversation reads as the choice its next conversation starts from.
func (l *languageSection) conversationLabel(ctx context.Context, principalID string, choice locale.Language) (string, error) {
	var held locale.ConversationLanguage
	if l.service.conversations != nil {
		var err error
		if held, err = l.service.conversations.LaneLanguage(ctx, principalID, thread.From(ctx)); err != nil {
			return "", err
		}
	}
	if held.Tag == "" {
		return languageLabel(ctx, choice), nil
	}
	if language, ok := locale.TagLanguage(held.Tag); ok {
		return languageLabel(ctx, language), nil
	}
	return held.Tag, nil
}

// languageSection is the Language page, at the top of /settings. The service sets its own
// pointer, because choosing a language also sets the chat's slash menu.
type languageSection struct {
	service *Service
}

func withLanguageSection(sections []Section, language *languageSection) []Section {
	if language == nil {
		return sections
	}
	return append([]Section{language}, sections...)
}

func (l *languageSection) prefix() string { return languageSectionPrefix }

func (l *languageSection) summary(ctx context.Context, principalID string) (settingsSummary, error) {
	choice, err := l.chosenLanguage(ctx, principalID)
	if err != nil {
		return settingsSummary{}, err
	}
	return settingsSummary{name: locale.T("Language", "Язык").Format(ctx), state: languageLabel(ctx, choice)}, nil
}

func (l *languageSection) render(ctx context.Context, principalID string) (settingsView, error) {
	choice, err := l.chosenLanguage(ctx, principalID)
	if err != nil {
		return settingsView{}, err
	}
	conversation, err := l.conversationLabel(ctx, principalID, choice)
	if err != nil {
		return settingsView{}, err
	}
	buttons := make([]InlineButton, 0, len(languageChoices))
	for _, choice := range languageChoices {
		buttons = append(buttons, InlineButton{Text: choice.label, CallbackData: languageSectionPrefix + ":" + choice.language.String()})
	}
	lines := []string{languageSettingLine.Format(ctx, languageLabel(ctx, choice)), languageConversationLine.Format(ctx, conversation)}
	return settingsView{lines: lines, buttons: buttons}, nil
}

func (l *languageSection) act(ctx context.Context, principalID string, chatID int64, action string) (settingsOutcome, error) {
	language, ok := locale.Parse(action)
	if !ok {
		return settingsOutcome{}, errUnknownSettingsAction
	}
	if err := l.service.languages.SaveLanguage(ctx, principalID, language); err != nil {
		return settingsOutcome{}, err
	}
	if err := l.setConversationLanguage(ctx, principalID, language); err != nil {
		return settingsOutcome{}, err
	}
	l.service.telemetry.ContextLogger(ctx, l.service.logger).InfoContext(ctx, "language.changed", "principal_id", principalID, "language", language.String())
	l.service.setChatMenu(ctx, principalID, chatID, language)
	return settingsOutcome{}, nil
}

// setConversationLanguage sets the conversation of the tab the press came from to the chosen
// language; a tab without a conversation only changes the choice, which seeds the next one.
func (l *languageSection) setConversationLanguage(ctx context.Context, principalID string, language locale.Language) error {
	if l.service.conversations == nil {
		return nil
	}
	held, err := l.service.conversations.LaneLanguage(ctx, principalID, thread.From(ctx))
	if err != nil || held.SessionID == "" {
		return err
	}
	return l.service.conversations.SetSessionLanguage(ctx, principalID, held.SessionID, language.String())
}

// withLanguage puts the language of the conversation in the update's tab in the context, as the
// update's sender was just authorized, or the principal's chosen language when it holds none. A
// store failure falls back to the choice, or English, and is logged.
func (s *Service) withLanguage(ctx context.Context, principalID string) context.Context {
	withLanguage, err := locale.ForLane(ctx, s.conversations, s.languages, principalID, thread.From(ctx))
	if err != nil {
		s.telemetry.ContextLogger(ctx, s.logger).WarnContext(ctx, "telegram.language.load_failed", "principal_id", principalID, "error", err)
	}
	return withLanguage
}

// setChatMenu sets the slash menu of one chat in a language; English removes the chat's own list,
// so the chat uses the shared English one. A failed registration is logged and leaves the old menu.
func (s *Service) setChatMenu(ctx context.Context, principalID string, chatID int64, language locale.Language) {
	scope := ChatCommandScope(chatID)
	var err error
	if language == locale.English {
		err = s.client.DeleteMyCommands(ctx, scope)
	} else {
		err = s.client.SetMyCommands(ctx, scope, s.botCommands(language))
	}
	if err != nil {
		s.telemetry.ContextLogger(ctx, s.logger).WarnContext(ctx, "telegram.commands.register_failed", slog.String("scope", "chat"), "principal_id", principalID, "chat_id", chatID, "language", language.String(), "error", err)
	}
}

// ChatMenuChanged sets the menu of a principal's chat after their language changed other than by
// their own press, such as a restore.
func (s *Service) ChatMenuChanged(ctx context.Context, principalID string) {
	if s.languages == nil || s.chats == nil {
		return
	}
	language, _, err := s.languages.LoadLanguage(ctx, principalID)
	if err != nil {
		s.telemetry.ContextLogger(ctx, s.logger).WarnContext(ctx, "telegram.language.load_failed", "principal_id", principalID, "error", err)
		return
	}
	if chatID, found, err := s.chats.ResolveActiveChat(ctx, principalID); err == nil && found {
		s.setChatMenu(ctx, principalID, chatID, language)
	}
}

// registerChosenMenus gives each principal who chose a language other than English their menu in
// their chat; the shared scopes keep the English list.
func (s *Service) registerChosenMenus(ctx context.Context) {
	if s.languages == nil || s.chats == nil {
		return
	}
	chosen, err := s.languages.ChosenLanguages(ctx)
	if err != nil {
		s.telemetry.ContextLogger(ctx, s.logger).WarnContext(ctx, "telegram.language.load_failed", "error", err)
		return
	}
	for principalID, language := range chosen {
		if language == locale.English {
			continue
		}
		chatID, found, err := s.chats.ResolveActiveChat(ctx, principalID)
		if err != nil {
			s.telemetry.ContextLogger(ctx, s.logger).WarnContext(ctx, "telegram.language.chat_failed", "principal_id", principalID, "error", err)
			continue
		}
		if found {
			s.setChatMenu(ctx, principalID, chatID, language)
		}
	}
}
