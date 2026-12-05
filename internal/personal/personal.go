// Package personal holds a user's own contact details, saved in /settings: one email address, one
// phone number and one postal address. It normalizes and validates them, and finds them in text
// however they are written, so hiding, the tool gate, the mail card and the settings section agree
// on what counts as the user's own detail.
package personal

import (
	"context"
	"errors"
	"fmt"
	"net/mail"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Kind is the kind of a saved detail.
type Kind string

const (
	Email   Kind = "email"
	Phone   Kind = "phone"
	Address Kind = "address"
)

// PostalAddress is a saved address: the text as the user typed it and the parts parsed from it.
type PostalAddress struct {
	Text        string
	Street      string
	HouseNumber string
	Addition    string
	// Postcode is four digits and two capital letters, without a space.
	Postcode string
}

// Details is one principal's saved details. A field is empty when that detail is not saved. Email
// is lowercased and Phone is + and digits.
type Details struct {
	Email   string
	Phone   string
	Address PostalAddress
}

// Has reports whether the detail of the kind is saved.
func (d Details) Has(kind Kind) bool {
	switch kind {
	case Email:
		return d.Email != ""
	case Phone:
		return d.Phone != ""
	case Address:
		return d.Address.Postcode != ""
	}
	return false
}

// Value returns the saved detail of the kind as it is shared, the address as typed, or "" when it
// is not saved.
func (d Details) Value(kind Kind) string {
	switch kind {
	case Email:
		return d.Email
	case Phone:
		return d.Phone
	case Address:
		return d.Address.Text
	}
	return ""
}

// Reader returns a principal's saved details, the zero Details when none are saved.
type Reader interface {
	PersonalDetails(ctx context.Context, principalID string) (Details, error)
}

// The validation errors. Their text can be shown to the user as a hint.
var (
	ErrInvalidEmail   = errors.New("this is not one plain email address such as name@example.com")
	ErrInvalidPhone   = errors.New("this is not a phone number")
	ErrNoCountryCode  = errors.New("the phone number needs its country code, written as + or 00, such as +31 6 12345678")
	ErrNoPostcode     = errors.New("the address needs a postcode of four digits and two letters, such as 1234 AB")
	ErrNoHouseNumber  = errors.New("the address needs a street with a house number, such as Examplestreet 12B")
	ErrAddressTooLong = errors.New("the address is too long")
	ErrUnknownKind    = errors.New("unknown kind of personal detail")
)

const (
	maximumEmailBytes   = 254
	maximumAddressRunes = 300
	minimumPhoneDigits  = 9
	maximumPhoneDigits  = 15
)

// Normalize validates text as a detail of the kind and returns the value to store: an email
// lowercased, a phone as + and digits, an address as typed without surrounding space.
func Normalize(kind Kind, text string) (string, error) {
	switch kind {
	case Email:
		return NormalizeEmail(text)
	case Phone:
		return NormalizePhone(text)
	case Address:
		address, err := ParseAddress(text)
		return address.Text, err
	}
	return "", fmt.Errorf("%w %q", ErrUnknownKind, kind)
}

// NormalizeEmail returns the lowercased address of text, which must be one plain addr-spec, with
// or without angle brackets.
func NormalizeEmail(text string) (string, error) {
	text = strings.TrimSpace(text)
	if strings.ContainsFunc(text, unicode.IsControl) {
		return "", ErrInvalidEmail
	}
	parsed, err := mail.ParseAddress(text)
	if err != nil || parsed.Name != "" || (text != parsed.Address && text != "<"+parsed.Address+">") ||
		len(parsed.Address) > maximumEmailBytes || strings.ContainsAny(parsed.Address, " \"") {
		return "", ErrInvalidEmail
	}
	return strings.ToLower(parsed.Address), nil
}

// NormalizePhone returns text as + and digits. The number must start with its country code,
// written as + or 00, optionally after tel:, and may group its digits with spaces, dots, dashes, one
// slash or brackets; a (0) after the country code is dropped.
func NormalizePhone(text string) (string, error) {
	text = strings.TrimSpace(text)
	text = trimPrefixFold(text, "tel:")
	if text == "" || strings.ContainsFunc(text, func(r rune) bool { return !isPhoneRune(r) }) {
		return "", ErrInvalidPhone
	}
	groups := digitGroups(text)
	if len(groups) == 0 {
		return "", ErrInvalidPhone
	}
	runs := phoneRuns(text, groups)
	if len(runs) != 1 {
		return "", ErrInvalidPhone
	}
	number, ok := readPhone(text, runs[0])
	if !ok || number.start != 0 || number.end != len(text) {
		return "", ErrInvalidPhone
	}
	if !number.international {
		return "", ErrNoCountryCode
	}
	if len(number.digits) < minimumPhoneDigits || len(number.digits) > maximumPhoneDigits || number.digits[0] == '0' {
		return "", ErrInvalidPhone
	}
	return "+" + number.digits, nil
}

func isPhoneRune(r rune) bool {
	return r >= '0' && r <= '9' || r == '+' || isPhoneSeparator(r) || r == '(' || r == ')'
}

var (
	postcodePattern = regexp.MustCompile(`(?i)(?:^|[^\p{L}\p{N}])([0-9]{4})[ \x{00a0}]?([a-z]{2})(?:[^\p{L}\p{N}]|$)`)
	streetPattern   = regexp.MustCompile(`(?i)(?:^|[^\p{L}\p{N}])(\p{N}{0,3}\p{L}[\p{L}\p{N}.'’ -]*?)[ ,]*([1-9][0-9]{0,4})(?:[ -]?(\p{L}{1,3})|[ ]?-[ ]?([0-9]{1,4}))?(?:[^\p{L}\p{N}]|$)`)
	spaceRuns       = regexp.MustCompile(`\s+`)
)

// ParseAddress parses one or more lines into a street with a house number, an optional addition and
// a postcode. The addition is a letter or a few, written attached as in 12B, apart as in 12 B, or
// after a dash, or a number after a dash, as in 12-2. The postcode is four digits and two letters in
// either case, with or without a space. A town and a name line may be present and are not parsed.
func ParseAddress(text string) (PostalAddress, error) {
	text = strings.TrimSpace(text)
	if utf8.RuneCountInString(text) > maximumAddressRunes {
		return PostalAddress{}, ErrAddressTooLong
	}
	postcodes := postcodePattern.FindAllStringSubmatchIndex(text, -1)
	if len(postcodes) == 0 {
		return PostalAddress{}, ErrNoPostcode
	}
	// The postcode follows the street line in the usual order, so the last one is taken; a house
	// number with a two-letter addition can look like a postcode too.
	postcode := postcodes[len(postcodes)-1]
	rest := text[:postcode[2]] + "\n" + text[postcode[5]:]
	street, ok := parseStreet(rest)
	if !ok {
		return PostalAddress{}, ErrNoHouseNumber
	}
	street.Text = text
	street.Postcode = text[postcode[2]:postcode[3]] + strings.ToUpper(text[postcode[4]:postcode[5]])
	return street, nil
}

// parseStreet finds the street and house number on one line first, so a name line before it is not
// read as part of the street, and then over all lines, for a number written on its own line.
func parseStreet(text string) (PostalAddress, bool) {
	for line := range strings.Lines(text) {
		if address, ok := matchStreet(line); ok {
			return address, true
		}
	}
	return matchStreet(spaceRuns.ReplaceAllString(text, " "))
}

func matchStreet(text string) (PostalAddress, bool) {
	match := streetPattern.FindStringSubmatchIndex(text)
	if match == nil {
		return PostalAddress{}, false
	}
	address := PostalAddress{
		Street:      strings.TrimRight(strings.TrimSpace(text[match[2]:match[3]]), " -,"),
		HouseNumber: text[match[4]:match[5]],
	}
	switch {
	case match[6] >= 0:
		address.Addition = text[match[6]:match[7]]
	case match[8] >= 0:
		address.Addition = text[match[8]:match[9]]
	}
	return address, address.Street != ""
}

func trimPrefixFold(text, prefix string) string {
	if len(text) >= len(prefix) && strings.EqualFold(text[:len(prefix)], prefix) {
		return text[len(prefix):]
	}
	return text
}
