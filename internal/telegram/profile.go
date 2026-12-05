package telegram

import "context"

// Profile is the assistant's name in each language the bot's Telegram profile is written in. The
// zero value, with no Name, leaves the profile as it is.
type Profile struct {
	Name   string
	NameRU string
}

type profileTexts struct {
	languageCode     string
	name             string
	shortDescription string
	description      string
}

func (p Profile) texts() []profileTexts {
	return []profileTexts{
		{
			name:             p.Name,
			shortDescription: "A personal AI assistant.",
			description:      p.Name + " is a personal AI assistant: calendar, mail, the home, trips and reminders. Only invited people can use it.",
		},
		{
			languageCode:     "ru",
			name:             p.NameRU,
			shortDescription: "Личный ИИ-ассистент.",
			description:      p.NameRU + " — личный ИИ-ассистент: календарь, почта, дом, поездки и напоминания. Пользоваться могут только приглашённые.",
		},
	}
}

// syncProfile writes the bot's name, description, and short description in English and Russian, and
// only where they differ from what Telegram holds. A failure, including the long rate limit on
// setMyName, is logged and skipped, never retried: the profile is never worth a failed start. The
// logs carry the field and language, never the texts, because the name is private configuration.
func (s *Service) syncProfile(ctx context.Context) {
	if s.profile.Name == "" {
		return
	}
	for _, texts := range s.profile.texts() {
		s.syncProfileField(ctx, "name", texts.languageCode, texts.name, s.client.GetMyName, s.client.SetMyName)
		s.syncProfileField(ctx, "short_description", texts.languageCode, texts.shortDescription, s.client.GetMyShortDescription, s.client.SetMyShortDescription)
		s.syncProfileField(ctx, "description", texts.languageCode, texts.description, s.client.GetMyDescription, s.client.SetMyDescription)
	}
}

func (s *Service) syncProfileField(ctx context.Context, field, languageCode, want string, get func(context.Context, string) (string, error), set func(context.Context, string, string) error) {
	current, err := get(ctx, languageCode)
	if err == nil && current == want {
		return
	}
	if err == nil {
		err = set(ctx, want, languageCode)
	}
	if err != nil {
		s.telemetry.ContextLogger(ctx, s.logger).WarnContext(ctx, "telegram.profile.sync_failed", "field", field, "language", languageCode, "error", err)
	}
}
