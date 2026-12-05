// Package placeholder replaces email addresses and phone numbers in model-bound text with
// per-principal tokens such as ⟦email-k3f9qa example.com⟧, and resolves tokens the model sends
// back, including address tokens allocated when calendar addresses were hidden too. Tokens live in
// a vault, so the same value always gets the same token, and only the principal's own vault can
// resolve them. The user's own saved email address and phone number become the fixed tokens
// ⟦my-email⟧ and ⟦my-phone⟧ instead, and ⟦my-email⟧, ⟦my-phone⟧ and ⟦my-address⟧ resolve to the
// user's saved details.
package placeholder

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"unicode"

	"github.com/vladar107/home-ai-assistant/internal/personal"
)

// Kind is the kind of value a token stands for.
type Kind string

const (
	Email   Kind = "email"
	Phone   Kind = "phone"
	Address Kind = "address"
)

// Vault keeps one principal's values and their token suffixes. Token allocates a suffix for a new
// value and returns the existing one for a known value. A suffix is six characters of lowercase
// base32 (a-z, 2-7).
type Vault interface {
	Token(ctx context.Context, principalID string, kind Kind, value string) (string, error)
	Value(ctx context.Context, principalID string, kind Kind, suffix string) (string, bool, error)
}

// Mapper hides and resolves values for one principal. It holds no state of its own, so it is safe
// for concurrent use when its vault is.
type Mapper struct {
	vault       Vault
	principalID string
	details     personal.Details
}

// New returns the mapper for principalID over vault, for a principal with no saved details.
func New(vault Vault, principalID string) *Mapper {
	return &Mapper{vault: vault, principalID: principalID}
}

// WithDetails returns a copy of the mapper over the principal's saved details: it hides their own
// email and phone behind fixed tokens and resolves the fixed tokens to the details.
func (m *Mapper) WithDetails(details personal.Details) *Mapper {
	copied := *m
	copied.details = details
	return &copied
}

var (
	neutralizer = strings.NewReplacer("⟦", "[", "⟧", "]")
	// forgedFixed is what concealOwn neutralizes: text that reads as a fixed token or a near miss.
	forgedFixed = regexp.MustCompile(`(?i)⟦\s*my[-_ ][^⟦⟧]{0,40}⟧?`)
	fixedToken  = map[personal.Kind]string{personal.Email: "⟦my-email⟧", personal.Phone: "⟦my-phone⟧"}
)

// Hide returns text with the principal's own saved email and phone replaced by ⟦my-email⟧ and
// ⟦my-phone⟧, and every other email address and phone number found by pattern replaced by its
// token. Literal ⟦ and ⟧ in text become ordinary brackets first, so text cannot carry a forged
// token.
func (m *Mapper) Hide(ctx context.Context, text string) (string, error) {
	text = m.hideOwn(neutralizer.Replace(text))
	text, err := m.replaceSpans(ctx, text, Email, findEmails(text))
	if err != nil {
		return "", err
	}
	return m.replaceSpans(ctx, text, Phone, findPhones(text))
}

// conceal is Hide when hide is on, and concealOwn otherwise.
func (m *Mapper) conceal(ctx context.Context, text string, hide bool) (string, error) {
	if hide {
		return m.Hide(ctx, text)
	}
	return m.concealOwn(text), nil
}

// concealOwn returns text with only the principal's own saved email and phone replaced by their
// fixed tokens, for runs that hide nothing else. Text that reads as a fixed token becomes ordinary
// brackets first, so it cannot forge one; other tokens are left as they are, since they resolve
// whether or not hiding is on.
func (m *Mapper) concealOwn(text string) string {
	return m.hideOwn(forgedFixed.ReplaceAllStringFunc(text, neutralizer.Replace))
}

// hideOwn replaces every occurrence of the saved email and phone, however it is written. The
// saved address is never replaced: it stays readable.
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
