package telegram

import (
	"cmp"
	"context"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/vladar107/home-ai-assistant/internal/locale"
)

var (
	CardGuardReply = locale.T("That held a payment card number. I do not take card details, so I deleted the message and did not send it to the model.", "В сообщении был номер банковской карты. Данные карт я не принимаю, поэтому сообщение удалено и модели не отправлено.")
	cardGuardQuote = locale.T("Here is the rest of it, to send again:", "Вот остальной текст, чтобы отправить его заново:")
)

// cardLayouts are the usual groups of a card number written with separators, the 19-digit Visa
// before the 16-digit one so it is masked whole.
var cardLayouts = [][]int{{4, 4, 4, 4, 3}, {4, 4, 4, 4}, {4, 6, 5}, {4, 4, 4, 1}}

// cardSeparators separate a card number's groups, one kind throughout the number.
var cardSeparators = []rune{' ', '\u00a0', '\u202f', '-'}

// cardDetailPattern is an expiry date or a security code written right after a card number on
// the same line, which the quote masks too.
var cardDetailPattern = regexp.MustCompile(`^[ \t\x{00A0}\x{202F},;-]+(?:\d{1,2}/\d{2}(?:\d{2})?|\d{3,4})`)

// cardGuard keeps payment card numbers out of the model. It belongs to no settings section and is
// always on. others are the secret guards that run after it, so its quote never sends back a
// secret one of them would delete.
type cardGuard struct {
	others []messageInterceptor
}

var _ messageInterceptor = (*cardGuard)(nil)

func (g *cardGuard) intercept(ctx context.Context, principalID, text string) (interception, error) {
	return g.guard(ctx, principalID, text), nil
}

func (g *cardGuard) guard(ctx context.Context, principalID, text string) interception {
	numbers := findCardNumbers(text)
	if len(numbers) == 0 {
		return interception{}
	}
	result := interception{handled: true, remove: true, reply: CardGuardReply.Format(ctx), reason: "card_number_guard"}
	if strings.TrimSpace(maskCardNumbers(text, numbers, false)) == "" || holdsCardLikeNumber(withoutSpans(text, numbers)) {
		return result
	}
	masked := maskCardNumbers(text, numbers, true)
	for _, other := range g.others {
		if other.guard(ctx, principalID, masked).handled {
			return result
		}
	}
	result.quote = cardGuardQuote.Format(ctx) + "\n\n" + masked
	return result
}

// maskCardNumbers shows each card number as its last four digits and hides the expiry date and
// security code after it; without show, it leaves all of them out.
func maskCardNumbers(text string, numbers []textSpan, show bool) string {
	var masked strings.Builder
	last := 0
	for index, number := range numbers {
		masked.WriteString(text[last:number.start])
		limit := len(text)
		if index+1 < len(numbers) {
			limit = numbers[index+1].start
		}
		details := number.end + cardDetailsLength(text[number.end:limit])
		if show {
			digits := strings.Map(func(r rune) rune {
				if r < '0' || r > '9' {
					return -1
				}
				return r
			}, text[number.start:number.end])
			masked.WriteString("•••• " + digits[len(digits)-4:])
			masked.WriteString(strings.Map(func(r rune) rune {
				if r >= '0' && r <= '9' {
					return '•'
				}
				return r
			}, text[number.end:details]))
		}
		last = details
	}
	masked.WriteString(text[last:])
	return masked.String()
}

// withoutSpans breaks text at each span, so the digits on either side never join.
func withoutSpans(text string, spans []textSpan) string {
	var rest strings.Builder
	last := 0
	for _, span := range spans {
		rest.WriteString(text[last:span.start] + "\n")
		last = span.end
	}
	rest.WriteString(text[last:])
	return rest.String()
}

// holdsCardLikeNumber reports whether text holds 13 to 19 digits in a row that pass the Luhn
// check, ignoring single spaces and dashes between digits. It is a card number written in a way
// the guard does not recognise, which the quote must not repeat.
func holdsCardLikeNumber(text string) bool {
	var digits strings.Builder
	for index := 0; index <= len(text); {
		r, width := utf8.DecodeRuneInString(text[index:])
		switch {
		case width > 0 && r >= '0' && r <= '9':
			digits.WriteRune(r)
		case (isSpaceSeparator(r) || r == '-') && digits.Len() > 0 && index+width < len(text) && isASCIIDigit(text[index+width]):
		default:
			if holdsLuhnRun(digits.String()) {
				return true
			}
			digits.Reset()
		}
		index += max(width, 1)
	}
	return false
}

// holdsLuhnRun reports whether any 13 to 19 consecutive digits pass the Luhn check.
func holdsLuhnRun(digits string) bool {
	for length := 13; length <= min(19, len(digits)); length++ {
		for start := 0; start+length <= len(digits); start++ {
			if luhnValid(digits[start : start+length]) {
				return true
			}
		}
	}
	return false
}

// cardDetailsLength is the length of the expiry date and security code, at most two groups, that
// start the text.
func cardDetailsLength(text string) int {
	length := 0
	for range 2 {
		match := cardDetailPattern.FindStringIndex(text[length:])
		if match == nil {
			break
		}
		next, _ := utf8.DecodeRuneInString(text[length+match[1]:])
		if isWordRune(next) {
			break
		}
		length += match[1]
	}
	return length
}

// processEditedText deletes an edited message that now holds a card number. Any other edit is
// ignored, because an edit never starts a turn.
func (s *Service) processEditedText(ctx context.Context, message *Message) (processingResult, string, error) {
	text := cmp.Or(message.Text, message.Caption)
	if len(findCardNumbers(text)) == 0 {
		return ignoredResult("edited_message"), "", nil
	}
	if reason := validatePrivateMessage(message.From, message.Chat, message.MessageID); reason != "" {
		return ignoredResult(reason), "", nil
	}
	authorization, reason, failure, err := s.resolvePrincipal(ctx, message.From)
	if err != nil {
		return processingResult{}, failure, err
	}
	if reason != "" {
		return ignoredResult(reason), "", nil
	}
	ctx = s.withLanguage(ctx, authorization.Principal.ID)
	return s.finishInterception(ctx, message, authorization.Principal.ID, s.guardSecrets(ctx, authorization.Principal.ID, text))
}

type textSpan struct{ start, end int }

// findCardNumbers returns where text holds a card number: a Luhn-valid number with a major
// network's prefix and length, written as one run of digits or in the network's usual groups
// separated by single spaces or dashes, and not part of a longer number or word.
func findCardNumbers(text string) []textSpan {
	runs := digitRuns(text)
	var found []textSpan
	for i := 0; i < len(runs); i++ {
		if count := cardAt(text, runs, i); count > 0 {
			found = append(found, textSpan{runs[i].start, runs[i+count-1].end})
			i += count - 1
		}
	}
	return found
}

// cardAt returns how many digit runs from runs[i] on make up a card number, or 0. A run of 13
// digits is more often a phone number or a barcode than a card, so a 13-digit Visa counts only
// when grouped.
func cardAt(text string, runs []textSpan, i int) int {
	first := text[runs[i].start:runs[i].end]
	if len(first) != 13 && standsAloneBefore(text, runs[i].start, 0) && standsAloneAfter(text, runs[i].end, 0, nil) && isCardNumber(first) {
		return 1
	}
	for _, separator := range cardSeparators {
		if !standsAloneBefore(text, runs[i].start, separator) {
			continue
		}
		for _, layout := range cardLayouts {
			if i+len(layout) > len(runs) {
				continue
			}
			code := isExpiry
			if len(layout) == 3 {
				// Any four digits after an American Express number are its security code.
				code = func(string) bool { return true }
			}
			group := runs[i : i+len(layout)]
			if !laidOut(text, group, layout, separator) || !standsAloneAfter(text, group[len(group)-1].end, separator, code) {
				continue
			}
			var digits strings.Builder
			for _, run := range group {
				digits.WriteString(text[run.start:run.end])
			}
			if isCardNumber(digits.String()) {
				return len(layout)
			}
		}
	}
	return 0
}

func laidOut(text string, group []textSpan, layout []int, separator rune) bool {
	for index, run := range group {
		if run.end-run.start != layout[index] {
			return false
		}
		if index > 0 && text[group[index-1].end:run.start] != string(separator) {
			return false
		}
	}
	return true
}

// standsAloneBefore reports whether a number starting at start is not the end of a longer word,
// number, or dash-joined code, nor a phone number. With a space separator, a digit group just
// before it would make it part of a longer grouped number, such as an IBAN.
func standsAloneBefore(text string, start int, separator rune) bool {
	previous, width := utf8.DecodeLastRuneInString(text[:start])
	switch {
	case width == 0:
		return true
	case isWordRune(previous), previous == '+':
		return false
	case previous == '-':
		before, _ := utf8.DecodeLastRuneInString(text[:start-width])
		return !isWordRune(before)
	case previous == separator && isSpaceSeparator(separator):
		before, _ := utf8.DecodeLastRuneInString(text[:start-width])
		return !unicode.IsDigit(before)
	}
	return true
}

// standsAloneAfter reports whether a grouped number ending at end is not the start of a longer
// word, number, or dash-joined code. A further group joined by its separator makes it a longer
// number, except a group of fewer than four digits after spaces, such as a security code, or a
// last four-digit group that code accepts as an expiry date or a security code.
func standsAloneAfter(text string, end int, separator rune, code func(string) bool) bool {
	next, width := utf8.DecodeRuneInString(text[end:])
	switch {
	case width == 0:
		return true
	case isWordRune(next):
		return false
	case next == separator && separator != 0:
		group := end + width
		for group < len(text) && isASCIIDigit(text[group]) {
			group++
		}
		switch digits := group - end - width; {
		case digits == 0:
			after, _ := utf8.DecodeRuneInString(text[end+width:])
			return isSpaceSeparator(separator) || !isWordRune(after)
		case digits < 4 && isSpaceSeparator(separator):
			return true
		case digits == 4 && code != nil && code(text[end+width:group]):
			return standsAloneAfter(text, group, separator, nil)
		}
		return false
	case next == '-':
		after, _ := utf8.DecodeRuneInString(text[end+width:])
		return !isWordRune(after)
	}
	return true
}

// isExpiry reports whether four digits read as an expiry date, month then year.
func isExpiry(digits string) bool {
	return digits[:2] >= "01" && digits[:2] <= "12"
}

// isCardNumber reports whether digits are a Luhn-valid Visa, Mastercard, Mir, or American Express
// number of its network's length.
func isCardNumber(digits string) bool {
	length := len(digits)
	if length < 13 {
		return false
	}
	var network bool
	switch prefix2, prefix4 := digits[:2], digits[:4]; {
	case digits[0] == '4':
		network = length == 13 || length == 16 || length == 19
	case prefix2 >= "51" && prefix2 <= "55", prefix4 >= "2221" && prefix4 <= "2720", prefix4 >= "2200" && prefix4 <= "2204":
		network = length == 16
	case prefix2 == "34", prefix2 == "37":
		network = length == 15
	}
	return network && luhnValid(digits)
}

func luhnValid(digits string) bool {
	sum := 0
	for index := range len(digits) {
		digit := int(digits[len(digits)-1-index] - '0')
		if index%2 == 1 {
			digit *= 2
			if digit > 9 {
				digit -= 9
			}
		}
		sum += digit
	}
	return sum%10 == 0
}

func digitRuns(text string) []textSpan {
	var runs []textSpan
	for index := 0; index < len(text); {
		if !isASCIIDigit(text[index]) {
			index++
			continue
		}
		start := index
		for index < len(text) && isASCIIDigit(text[index]) {
			index++
		}
		runs = append(runs, textSpan{start, index})
	}
	return runs
}

func isSpaceSeparator(r rune) bool { return r == ' ' || r == '\u00a0' || r == '\u202f' }

func isWordRune(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }

func isASCIIDigit(b byte) bool { return '0' <= b && b <= '9' }
