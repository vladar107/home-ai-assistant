// The same value always gets the same token, and only the principal's own vault can resolve it.
// Address tokens remain from when calendar addresses were hidden too.
package placeholder

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"unicode"

	"github.com/vladar107/home-ai-assistant/internal/personal"
)

type Kind string

const (
	Email   Kind = "email"
	Phone   Kind = "phone"
	Address Kind = "address"
)

// A suffix is six characters of lowercase base32 (a-z, 2-7).
type Vault interface {
	Token(ctx context.Context, principalID string, kind Kind, value string) (string, error)
	Value(ctx context.Context, principalID string, kind Kind, suffix string) (string, bool, error)
}

// Holds no state of its own, so it is safe for concurrent use when its vault is.
type Mapper struct {
	vault       Vault
	principalID string
	details     personal.Details
}

func New(vault Vault, principalID string) *Mapper {
	return &Mapper{vault: vault, principalID: principalID}
}

func (m *Mapper) WithDetails(details personal.Details) *Mapper {
	copied := *m
	copied.details = details
	return &copied
}

var (
	neutralizer = strings.NewReplacer("⟦", "[", "⟧", "]")
	// Text that reads as a fixed token or a near miss.
	forgedFixed = regexp.MustCompile(`(?i)⟦\s*my[-_ ][^⟦⟧]{0,40}⟧?`)
	fixedToken  = map[personal.Kind]string{personal.Email: "⟦my-email⟧", personal.Phone: "⟦my-phone⟧"}
)

// Literal ⟦ and ⟧ become ordinary brackets first, so text cannot carry a forged token.
func (m *Mapper) Hide(ctx context.Context, text string) (string, error) {
	text = m.hideOwn(neutralizer.Replace(text))
	text, err := m.replaceSpans(ctx, text, Email, findEmails(text))
	if err != nil {
		return "", err
	}
	return m.replaceSpans(ctx, text, Phone, findPhones(text))
}

func (m *Mapper) conceal(ctx context.Context, text string, hide bool) (string, error) {
	if hide {
		return m.Hide(ctx, text)
	}
	return m.concealOwn(text), nil
}

// Text that reads as a fixed token becomes ordinary brackets first, so it cannot forge one. Other
// tokens are left as they are, since they resolve whether or not hiding is on.
func (m *Mapper) concealOwn(text string) string {
	return m.hideOwn(forgedFixed.ReplaceAllStringFunc(text, neutralizer.Replace))
}

// The saved address is never replaced: it stays readable.
func (m *Mapper) hideOwn(text string) string {
	own := personal.Details{Email: m.details.Email, Phone: m.details.Phone}
	matches := own.Find(text)
	if len(matches) == 0 {
		return text
	}
	var out strings.Builder
	last := 0
	for i := 0; i < len(matches); {
		current := matches[i]
		// An email and a phone number can overlap, as digits in an address's local part do; the
		// union is hidden behind the longer match's token.
		for i++; i < len(matches) && matches[i].Start < current.End; i++ {
			if matches[i].End-matches[i].Start > current.End-current.Start {
				current.Kind = matches[i].Kind
			}
			current.End = max(current.End, matches[i].End)
		}
		out.WriteString(text[last:current.Start])
		out.WriteString(fixedToken[current.Kind])
		last = current.End
	}
	out.WriteString(text[last:])
	return out.String()
}

func (m *Mapper) replaceSpans(ctx context.Context, text string, kind Kind, spans []span) (string, error) {
	if len(spans) == 0 {
		return text, nil
	}
	suffixes := map[string]string{}
	var out strings.Builder
	last := 0
	for _, s := range spans {
		value := text[s.start:s.end]
		suffix, ok := suffixes[value]
		if !ok {
			var err error
			if suffix, err = m.vault.Token(ctx, m.principalID, kind, value); err != nil {
				return "", fmt.Errorf("placeholder: store %s: %w", kind, err)
			}
			suffixes[value] = suffix
		}
		out.WriteString(text[last:s.start])
		out.WriteString(format(kind, suffix, value))
		last = s.end
	}
	out.WriteString(text[last:])
	return out.String(), nil
}

func format(kind Kind, suffix, value string) string {
	if kind == Email {
		return "⟦email-" + suffix + " " + emailDomain(value) + "⟧"
	}
	return "⟦" + string(kind) + "-" + suffix + "⟧"
}

func emailDomain(value string) string {
	return strings.ToLower(value[strings.LastIndexByte(value, '@')+1:])
}

type span struct{ start, end int }

func isAlnum(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }
