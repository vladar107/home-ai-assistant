package locale

import "context"

type Preferences interface {
	LoadLanguage(ctx context.Context, principalID string) (language Language, chosen bool, err error)
	SaveLanguage(ctx context.Context, principalID string, language Language) error
	ChosenLanguages(ctx context.Context) (map[string]Language, error)
}

// A store failure is returned with the unchanged context, so the caller can log it and go on in
// English.
func ForPrincipal(ctx context.Context, preferences Preferences, principalID string) (context.Context, error) {
	if preferences == nil || principalID == "" {
		return ctx, nil
	}
	language, chosen, err := preferences.LoadLanguage(ctx, principalID)
	if err != nil || !chosen {
		return ctx, err
	}
	return With(ctx, language), nil
}
