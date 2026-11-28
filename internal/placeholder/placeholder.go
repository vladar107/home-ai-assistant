// Package placeholder replaces email addresses and phone numbers in model-bound text with
// per-principal tokens such as ⟦email-k3f9qa example.com⟧, and resolves tokens the model sends
// back, including address tokens allocated when calendar addresses were hidden too. Tokens live in
// a vault, so the same value always gets the same token, and only the principal's own vault can
// resolve them.
package placeholder

import (
	"context"
	"fmt"
	"strings"
	"unicode"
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
}

// New returns the mapper for principalID over vault.
func New(vault Vault, principalID string) *Mapper {
	return &Mapper{vault: vault, principalID: principalID}
}

var neutralizer = strings.NewReplacer("⟦", "[", "⟧", "]")

// Hide returns text with every email address and phone number found by pattern replaced by its
// token. Literal ⟦ and ⟧ in text become ordinary brackets first, so text cannot carry a forged
// token.
func (m *Mapper) Hide(ctx context.Context, text string) (string, error) {
	text = neutralizer.Replace(text)
	text, err := m.replaceSpans(ctx, text, Email, findEmails(text))
	if err != nil {
		return "", err
	}
	return m.replaceSpans(ctx, text, Phone, findPhones(text))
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
