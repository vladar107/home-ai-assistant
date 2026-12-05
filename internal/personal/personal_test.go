package personal_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/vladar107/home-ai-assistant/internal/personal"
)

func TestNormalizeEmail(t *testing.T) {
	t.Parallel()
	valid := map[string]string{
		"pat.doe@example.com":       "pat.doe@example.com",
		"  Pat.Doe@Example.COM \n":  "pat.doe@example.com",
		"<pat.doe@example.com>":     "pat.doe@example.com",
		"pat+news@mail.example.org": "pat+news@mail.example.org",
	}
	for given, want := range valid {
		if got, err := personal.Normalize(personal.Email, given); err != nil || got != want {
			t.Errorf("Normalize(email, %q) = %q, %v; want %q", given, got, err, want)
		}
	}
	for _, given := range []string{"", "pat", "Pat Doe <pat.doe@example.com>", "pat@example.com, kim@example.com", "pat@@example.com", "\"pat doe\"@example.com", "pat@example.com\r\nBcc: x@example.com"} {
		if got, err := personal.Normalize(personal.Email, given); !errors.Is(err, personal.ErrInvalidEmail) {
			t.Errorf("Normalize(email, %q) = %q, %v; want ErrInvalidEmail", given, got, err)
		}
	}
}

func TestNormalizePhone(t *testing.T) {
	t.Parallel()
	valid := map[string]string{
		"+31 6 1234 5678":          "+31612345678",
		"+31612345678":             "+31612345678",
		"0031 6 12345678":          "+31612345678",
		"0031612345678":            "+31612345678",
		"+31 (0)6-12345678":        "+31612345678",
		"(+31) 6 12345678":         "+31612345678",
		"tel:+31612345678":         "+31612345678",
		"+31 6.12.34.56.78":        "+31612345678",
		"+1 (555) 010-0199":        "+15550100199",
		"+44 20 7946 0958 ":        "+442079460958",
		"+31\u00a06\u00a012345678": "+31612345678",
		"+31 6  1234 5678":         "+31612345678",
	}
	for given, want := range valid {
		if got, err := personal.Normalize(personal.Phone, given); err != nil || got != want {
			t.Errorf("Normalize(phone, %q) = %q, %v; want %q", given, got, err, want)
		}
	}
	for _, given := range []string{"06 12345678", "0612345678", "(06) 12345678"} {
		if got, err := personal.Normalize(personal.Phone, given); !errors.Is(err, personal.ErrNoCountryCode) {
			t.Errorf("Normalize(phone, %q) = %q, %v; want ErrNoCountryCode", given, got, err)
		}
	}
	for _, given := range []string{"", "phone", "+31 6 12", "+31 6 1234 5678 9012 34", "+31 6 1234 5678 ext 2", "++31612345678", "+0612345678", "+31 6 1234 5678, +31 6 8765 4321"} {
		if got, err := personal.Normalize(personal.Phone, given); !errors.Is(err, personal.ErrInvalidPhone) {
			t.Errorf("Normalize(phone, %q) = %q, %v; want ErrInvalidPhone", given, got, err)
		}
	}
}

func TestParseAddress(t *testing.T) {
	t.Parallel()
	cases := map[string]personal.PostalAddress{
		"Exampleweg 12B\n1234 AB Sampleton":         {Street: "Exampleweg", HouseNumber: "12", Addition: "B", Postcode: "1234AB"},
		"Exampleweg 12 B, 1234ab Sampleton":         {Street: "Exampleweg", HouseNumber: "12", Addition: "B", Postcode: "1234AB"},
		"Exampleweg 12-b\r\n1234AB":                 {Street: "Exampleweg", HouseNumber: "12", Addition: "b", Postcode: "1234AB"},
		"Long Example Lane 7-2\n1234 AB\nSAMPLETON": {Street: "Long Example Lane", HouseNumber: "7", Addition: "2", Postcode: "1234AB"},
		"P. Doe\nExampleweg 12\n1234 AB Sampleton":  {Street: "Exampleweg", HouseNumber: "12", Postcode: "1234AB"},
		"Exampleweg\n12\nB\n1234 AB":                {Street: "Exampleweg", HouseNumber: "12", Addition: "B", Postcode: "1234AB"},
		"2e Example-straat 5, 1234 AB Sampleton":    {Street: "2e Example-straat", HouseNumber: "5", Postcode: "1234AB"},
		"St. Example's Square 140 hs\n1234 AB":      {Street: "St. Example's Square", HouseNumber: "140", Addition: "hs", Postcode: "1234AB"},
		"1234 AB Sampleton\nExampleweg 12":          {Street: "Exampleweg", HouseNumber: "12", Postcode: "1234AB"},
	}
	for given, want := range cases {
		got, err := personal.ParseAddress(given)
		want.Text = strings.TrimSpace(given)
		if err != nil || got != want {
			t.Errorf("ParseAddress(%q) = %+v, %v; want %+v", given, got, err, want)
		}
	}
	failures := map[string]error{
		"":                                personal.ErrNoPostcode,
		"Exampleweg 12B Sampleton":        personal.ErrNoPostcode,
		"Exampleweg 12, 12345 AB":         personal.ErrNoPostcode,
		"Exampleweg\n1234 AB Sampleton":   personal.ErrNoHouseNumber,
		"12 B\n1234 AB":                   personal.ErrNoHouseNumber,
		"Exampleweg 0\n1234 AB":           personal.ErrNoHouseNumber,
		strings.Repeat("Exampleweg ", 40): personal.ErrAddressTooLong,
	}
	for given, want := range failures {
		if got, err := personal.ParseAddress(given); !errors.Is(err, want) {
			t.Errorf("ParseAddress(%q) = %+v, %v; want %v", given, got, err, want)
		}
	}
}

func TestNormalizeByKind(t *testing.T) {
	t.Parallel()
	if got, err := personal.Normalize(personal.Address, "  Exampleweg 12B\n1234 AB Sampleton\n"); err != nil || got != "Exampleweg 12B\n1234 AB Sampleton" {
		t.Fatalf("address = %q, %v", got, err)
	}
	if got, err := personal.Normalize(personal.Phone, "0031 6 12345678"); err != nil || got != "+31612345678" {
		t.Fatalf("phone = %q, %v", got, err)
	}
	if _, err := personal.Normalize("card", "4111 1111 1111 1111"); err == nil {
		t.Fatalf("a card was accepted: %v", err)
	}
}
