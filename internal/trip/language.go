package trip

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/vladar107/home-ai-assistant/internal/locale"
)

const (
	rewriteTimeout = 30 * time.Second
	// Telegram counts a message's length in UTF-16 code units.
	maximumMessageUnits = 4096
	// rewriteSlackRunes lets a short message grow past twice its length, as one line of a few
	// words can in another language.
	rewriteSlackRunes = 40
)

// Zero is the main view.
type Destinations interface {
	TripTab(ctx context.Context, principalID, tripID string) (int64, error)
}

type Messages interface {
	// With anywhere, the message comes from whichever tab they wrote in last.
	LatestMessage(ctx context.Context, principalID string, threadID int64, anywhere bool) (string, bool, error)
}

// It uses the owner's own model subscription.
type Rewriter interface {
	RewriteAlertLike(ctx context.Context, principalID, sample, text string) (string, error)
}

type NamedRewriter interface {
	RewriteAlert(ctx context.Context, principalID, language, text string) (string, error)
}

type LanguageSamples interface {
	Sample(ctx context.Context, principalID, tripID string) string
	Chosen(ctx context.Context, principalID string) context.Context
}

// Nothing names the language the user writes in, so their latest message is the sample a rewrite is
// told to follow.
type Language struct {
	destinations Destinations
	messages     Messages
	rewriter     Rewriter
	trips        Repository
	preferences  locale.Preferences
	logger       *slog.Logger
	rewriteLimit time.Duration
}

var _ LanguageSamples = (*Language)(nil)

// Messages may be nil: without them there is no sample, and every message stays in English.
func NewLanguage(destinations Destinations, messages Messages, rewriter Rewriter, trips Repository, logger *slog.Logger) (*Language, error) {
	switch {
	case destinations == nil:
		return nil, fmt.Errorf("trip language destinations are required")
	case rewriter == nil:
		return nil, fmt.Errorf("trip language rewriter is required")
	case trips == nil:
		return nil, fmt.Errorf("trip language repository is required")
	case logger == nil:
		return nil, fmt.Errorf("trip language logger is required")
	}
	return &Language{destinations: destinations, messages: messages, rewriter: rewriter, trips: trips, logger: logger, rewriteLimit: rewriteTimeout}, nil
}

func (l *Language) SetRewriteLimit(limit time.Duration) {
	l.rewriteLimit = limit
}

// Without it, or when the rewriter cannot name a language, messages without a sample stay in
// English.
func (l *Language) SetLanguages(preferences locale.Preferences) {
	l.preferences = preferences
}

// For work that has no sample to follow; a store failure leaves it in English.
func (l *Language) Chosen(ctx context.Context, principalID string) context.Context {
	chosen, err := locale.ForPrincipal(ctx, l.preferences, principalID)
	if err != nil && ctx.Err() == nil {
		l.logger.WarnContext(ctx, "trip.language.failed", "principal_id", principalID, "stage", "language", "error", err)
	}
	return chosen
}

func (l *Language) Sample(ctx context.Context, principalID, tripID string) string {
	if l.messages == nil {
		return ""
	}
	threadID, err := l.destinations.TripTab(ctx, principalID, tripID)
	if err != nil {
		l.failed(ctx, principalID, tripID, "tab", err)
		return ""
	}
	for _, anywhere := range []bool{false, true} {
		sample, found, err := l.messages.LatestMessage(ctx, principalID, threadID, anywhere)
		if err != nil {
			l.failed(ctx, principalID, tripID, "sample", err)
			return ""
		}
		if found && strings.TrimSpace(sample) != "" {
			return sample
		}
	}
	return ""
}

func (l *Language) failed(ctx context.Context, principalID, tripID, stage string, err error) {
	if ctx.Err() == nil {
		l.logger.WarnContext(ctx, "trip.language.failed", "principal_id", principalID, "trip_id", tripID, "stage", stage, "error", err)
	}
}

// Callers keep the English text they passed, which is what they store.
func (l *Language) Sender(next Sender) Sender {
	return localizedSender{language: l, next: next}
}

type localizedSender struct {
	language *Language
	next     Sender
}

func (s localizedSender) Send(ctx context.Context, principalID, tripID, text string) error {
	return s.next.Send(ctx, principalID, tripID, s.language.localize(ctx, principalID, tripID, text))
}

// A rewrite that fails, is late, or is unfaithful falls back to the original, so a message is never
// lost or held back by its translation.
func (l *Language) localize(ctx context.Context, principalID, tripID, text string) string {
	sample := l.Sample(ctx, principalID, tripID)
	named, byName := l.rewriter.(NamedRewriter)
	if sample == "" && (!byName || locale.From(l.Chosen(ctx, principalID)) != locale.Russian) {
		return text
	}
	rewritten, ok := l.rewrite(ctx, principalID, tripID, text, func(rewriteCtx context.Context) (string, error) {
		if sample == "" {
			return named.RewriteAlert(rewriteCtx, principalID, "Russian", text)
		}
		return l.rewriter.RewriteAlertLike(rewriteCtx, principalID, sample, text)
	})
	if !ok {
		return text
	}
	return rewritten
}

// No model call is made where code can tell the language: a mostly Cyrillic sample, or no sample.
func (l *Language) written(ctx context.Context, principalID, tripID string, write func(locale.Language) string) string {
	sample := l.Sample(ctx, principalID, tripID)
	if sample != "" && mostlyCyrillic(sample) {
		return write(locale.Russian)
	}
	chosen := locale.From(l.Chosen(ctx, principalID))
	if sample == "" {
		return write(chosen)
	}
	text := write(locale.English)
	rewritten, ok := l.rewrite(ctx, principalID, tripID, text, func(rewriteCtx context.Context) (string, error) {
		return l.rewriter.RewriteAlertLike(rewriteCtx, principalID, sample, text)
	})
	if !ok {
		return write(chosen)
	}
	return rewritten
}

func (l *Language) rewrite(ctx context.Context, principalID, tripID, text string, run func(context.Context) (string, error)) (string, bool) {
	found, _, err := l.trips.LoadTrip(ctx, principalID, tripID)
	if err != nil {
		l.failed(ctx, principalID, tripID, "trip", err)
		return "", false
	}
	var references []string
	for _, booking := range found.Bookings {
		if booking.Reference != "" {
			references = append(references, booking.Reference)
		}
	}
	rewriteCtx, cancel := context.WithTimeout(ctx, l.rewriteLimit)
	rewritten, err := run(rewriteCtx)
	late := errors.Is(rewriteCtx.Err(), context.DeadlineExceeded)
	cancel()
	rewritten = strings.TrimSpace(rewritten)
	outcome, reason := "rewritten", ""
	switch {
	case ctx.Err() != nil:
		return "", false
	case late:
		outcome = "timeout"
	case err != nil:
		outcome = "failed"
	default:
		if reason = unfaithful(text, rewritten, references); reason != "" {
			outcome = "rejected"
		}
	}
	attributes := []any{"principal_id", principalID, "trip_id", tripID, "outcome", outcome}
	if outcome != "rewritten" {
		if err != nil {
			attributes = append(attributes, "error", err)
		}
		if reason != "" {
			attributes = append(attributes, "reason", reason)
		}
		l.logger.WarnContext(ctx, "trip.language.rewrite", attributes...)
		return "", false
	}
	l.logger.InfoContext(ctx, "trip.language.rewrite", attributes...)
	return rewritten, true
}

// Plan 0179's ratio without its minimum length, since a sample is often one short question.
func mostlyCyrillic(text string) bool {
	letters, cyrillic := 0, 0
	for _, r := range text {
		if !unicode.IsLetter(r) {
			continue
		}
		letters++
		if unicode.Is(unicode.Cyrillic, r) {
			cyrillic++
		}
	}
	return letters > 0 && cyrillic*5 >= letters*4
}

var (
	numberPattern = regexp.MustCompile(`\d+`)
	quotedPattern = regexp.MustCompile(`"[^"\n]+"`)
)

// The original holds text from outside and the same model reads the sample, so the rewrite is held
// both to what it keeps and to what it adds, such as an address, handle, or command Telegram would
// make tappable.
func unfaithful(original, rewritten string, references []string) string {
	switch {
	case rewritten == "":
		return "empty"
	case utf16Units(rewritten) > maximumMessageUnits || utf8.RuneCountInString(rewritten) > 2*utf8.RuneCountInString(original)+rewriteSlackRunes:
		return "length"
	}
	lines, written := strings.Split(original, "\n"), strings.Split(rewritten, "\n")
	if len(lines) != len(written) {
		return "lines"
	}
	for index, line := range lines {
		if !slices.Equal(numberPattern.FindAllString(line, -1), numberPattern.FindAllString(asciiDigits(written[index]), -1)) {
			return "numbers"
		}
	}
	for _, quoted := range quotedPattern.FindAllString(original, -1) {
		if !strings.Contains(rewritten, strings.Trim(quoted, `"`)) {
			return "quoted"
		}
	}
	for _, reference := range references {
		if strings.Contains(original, reference) && !strings.Contains(rewritten, reference) {
			return "reference"
		}
	}
	known := tappable(original)
	for _, word := range tappable(rewritten) {
		if !slices.Contains(known, word) {
			return "address"
		}
	}
	return ""
}

// A language that has digits of its own keeps the numbers by writing them its way.
func asciiDigits(text string) string {
	return strings.Map(func(r rune) rune {
		if r < utf8.RuneSelf || !unicode.IsDigit(r) {
			return r
		}
		for _, block := range unicode.Nd.R16 {
			if rune(block.Lo) <= r && r <= rune(block.Hi) {
				return '0' + (r-rune(block.Lo))%10
			}
		}
		for _, block := range unicode.Nd.R32 {
			if rune(block.Lo) <= r && r <= rune(block.Hi) {
				return '0' + (r-rune(block.Lo))%10
			}
		}
		return r
	}, text)
}

// Telegram makes web addresses, @ handles, mail addresses, and / commands tappable.
func tappable(text string) []string {
	var found []string
	for _, word := range strings.Fields(plain(text)) {
		bare := strings.TrimLeft(word, "(\"'\u00ab\u201c\u2018[")
		if strings.Contains(word, "@") || strings.HasPrefix(bare, "/") || WithoutAddresses(word) == "" {
			found = append(found, word)
		}
	}
	return found
}
