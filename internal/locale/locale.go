package locale

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
)

type Language uint8

const (
	English Language = iota
	Russian
)

func (l Language) String() string {
	if l == Russian {
		return "ru"
	}
	return "en"
}

func Parse(code string) (Language, bool) {
	switch code {
	case "en":
		return English, true
	case "ru":
		return Russian, true
	}
	return English, false
}

type languageKey struct{}

func With(ctx context.Context, language Language) context.Context {
	return context.WithValue(ctx, languageKey{}, language)
}

func From(ctx context.Context) Language {
	switch language := ctx.Value(languageKey{}).(type) {
	case Language:
		return language
	case *turnCell:
		return Language(language.language.Load())
	}
	return English
}

type Text struct {
	en, ru string
}

// Russian word order uses explicit argument indexes such as %[2]s. The catalog test requires
// literal, non-empty arguments whose verbs match.
func T(en, ru string) Text { return Text{en: en, ru: ru} }

func (t Text) In(language Language) string {
	if language == Russian {
		return t.ru
	}
	return t.en
}

func (t Text) Format(ctx context.Context, args ...any) string {
	return t.FormatIn(From(ctx), args...)
}

func (t Text) FormatIn(language Language, args ...any) string {
	return sprintf(t.In(language), args)
}

type Count struct {
	enOne, enOther       string
	ruOne, ruFew, ruMany string
}

// The Russian forms follow the CLDR integer rule. Every form takes the number as %[1]d.
func N(enOne, enOther, ruOne, ruFew, ruMany string) Count {
	return Count{enOne: enOne, enOther: enOther, ruOne: ruOne, ruFew: ruFew, ruMany: ruMany}
}

func (c Count) Form(language Language, n int) string {
	if n < 0 {
		n = -n
	}
	if language == Russian {
		switch {
		case n%10 == 1 && n%100 != 11:
			return c.ruOne
		case n%10 >= 2 && n%10 <= 4 && (n%100 < 12 || n%100 > 14):
			return c.ruFew
		}
		return c.ruMany
	}
	if n == 1 {
		return c.enOne
	}
	return c.enOther
}

func (c Count) Format(ctx context.Context, n int, args ...any) string {
	return c.FormatIn(From(ctx), n, args...)
}

func (c Count) FormatIn(language Language, n int, args ...any) string {
	return sprintf(c.Form(language, n), append([]any{n}, args...))
}

var warned sync.Map

// A format error is a catalog bug the catalog test should have caught: tests panic, production logs
// it once per message and shows the text as formatted.
func sprintf(format string, args []any) string {
	out := fmt.Sprintf(format, args...)
	// An argument that itself holds "%!" is the caller's text, not an error of the format.
	if strings.Count(out, "%!") <= strings.Count(fmt.Sprint(args...), "%!") {
		return out
	}
	if testing.Testing() {
		panic(fmt.Sprintf("locale: format %q with %d arguments wrote %q", format, len(args), out))
	}
	if _, seen := warned.LoadOrStore(format, true); !seen {
		slog.Warn("locale format error", "format", format, "arguments", len(args))
	}
	return out
}
