package personal_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/vladar107/home-ai-assistant/internal/personal"
)

func savedDetails(t *testing.T) personal.Details {
	t.Helper()
	address, err := personal.ParseAddress("Exampleweg 12B\n1234 AB Sampleton")
	if err != nil {
		t.Fatal(err)
	}
	return personal.Details{Email: "pat.doe@example.com", Phone: "+31612345678", Address: address}
}

func found(details personal.Details, kind personal.Kind, text string) []string {
	var values []string
	for _, match := range details.Find(text) {
		if match.Kind == kind {
			values = append(values, text[match.Start:match.End])
		}
	}
	return values
}

func TestFindPhone(t *testing.T) {
	t.Parallel()
	details := savedDetails(t)
	matches := map[string]string{
		"+31 6 1234 5678":                              "+31 6 1234 5678",
		"0031 6 12345678":                              "0031 6 12345678",
		"06 12345678":                                  "06 12345678",
		"06-12345678":                                  "06-12345678",
		"06.12.34.56.78":                               "06.12.34.56.78",
		"+31 (0)6 1234 5678":                           "+31 (0)6 1234 5678",
		"(+31) 6 12345678":                             "(+31) 6 12345678",
		"tel:+31612345678":                             "+31612345678",
		"<a href=\"tel:0612345678\">call</a>":          "0612345678",
		"31612345678":                                  "31612345678",
		"https://wa.me/31612345678?text=hello":         "31612345678",
		"https://example.com/call?to=%2B31612345678":   "%2B31612345678",
		"Call me on 06 1234 5678 tomorrow.":            "06 1234 5678",
		"Ring 612345678 after five":                    "612345678",
		"Order 12 for 06 12345678, thanks":             "06 12345678",
		"+31\u00a06\u00a012345678 today":               "+31\u00a06\u00a012345678",
		"Mobile 06/12345678":                           "06/12345678",
		"Reach me at (06) 12345678 or by mail":         "(06) 12345678",
		"Phones 0687654321 and 06 12345678 both work.": "06 12345678",
		"T +31 20 1234567 06 12345678":                 "06 12345678",
		"Mobile 06 - 12345678":                         "06 - 12345678",
		"+31 6 - 1234 5678":                            "+31 6 - 1234 5678",
		"+31 6  12345678":                              "+31 6  12345678",
		"Call +31 6\t1234 5678 now":                    "+31 6\t1234 5678",
		"Mobile 06\n12345678":                          "06\n12345678",
		"+31 6\r\n1234 5678":                           "+31 6\r\n1234 5678",
		"Mobile 06,12345678":                           "06,12345678",
		"0687654321,0612345678":                        "0612345678",
		"+32470123456\n0612345678":                     "0612345678",
		"+32470123456\n31612345678":                    "31612345678",
		"+32470123456,612345678":                       "612345678",
		"+32 470 12 34 56  612345678":                  "612345678",
		"+32470123456\t0612345678":                     "0612345678",
		"+32 470 12 34 56\t612345678":                  "612345678",
	}
	for text, want := range matches {
		if got := found(details, personal.Phone, text); !slices.Equal(got, []string{want}) {
			t.Errorf("phone in %q = %q; want %q", text, got, want)
		}
	}
	for _, text := range []string{
		"06 87345678",
		"+31 6 8734 5678",
		"+32 612345678",
		"+32 6 12345678",
		"+32 (0)6 12345678",
		"0032612345678",
		"on 05-12-2026 at 10:30",
		"2026-12-05",
		"NL91 ABNA 0417 1643 00",
		"NL91ABNA0417164300",
		"Order 9061234567",
		"Order #106123456789",
		"ref 0612345678901",
		"A0612345678",
		"0612345678B",
		"6 1234",
		"12345678",
		"Code 012345678",
		"06 -- 12345678",
		"Rooms 06, 12345678",
		"Tables 0612 ,345678",
		"06\n\n12345678",
		"06,,12345678",
	} {
		if got := found(details, personal.Phone, text); len(got) != 0 {
			t.Errorf("phone in %q = %q; want none", text, got)
		}
	}
}

func TestFindEmail(t *testing.T) {
	t.Parallel()
	details := savedDetails(t)
	matches := map[string]string{
		"Write to Pat.Doe@Example.COM today":                         "Pat.Doe@Example.COM",
		"mailto:pat.doe@example.com":                                 "pat.doe@example.com",
		"<a href=\"mailto:PAT.DOE@example.com?subject=Hi\">mail</a>": "PAT.DOE@example.com",
		"https://example.org/unsubscribe?to=pat.doe%40example.com&x": "pat.doe%40example.com",
		"mailto:pat%2Edoe%40example%2Ecom":                           "pat%2Edoe%40example%2Ecom",
		"to=%3Cpat.doe%40example.com%3E":                             "pat.doe%40example.com",
		"Mail pat.doe@example.com.":                                  "pat.doe@example.com",
		"From: Pat <pat.doe@example.com>":                            "pat.doe@example.com",
	}
	for text, want := range matches {
		if got := found(details, personal.Email, text); !slices.Equal(got, []string{want}) {
			t.Errorf("email in %q = %q; want %q", text, got, want)
		}
	}
	for _, text := range []string{
		"spat.doe@example.com",
		"kim.pat.doe@example.com",
		"pat-doe@example.com",
		"pat.doe@example.community",
		"pat.doe@example.com.other.example",
		"pat.doe@example.co",
		"pat.doe%2B@example.com",
	} {
		if got := found(details, personal.Email, text); len(got) != 0 {
			t.Errorf("email in %q = %q; want none", text, got)
		}
	}
}

func TestFindAddress(t *testing.T) {
	t.Parallel()
	details := savedDetails(t)
	for _, text := range []string{
		"Exampleweg 12B\n1234 AB Sampleton",
		"Exampleweg 12 B\n1234 AB Sampleton",
		"Exampleweg 12\nB\n1234 AB Sampleton",
		"> Delivery address:\n> Exampleweg 12\n> B\n> 1234 AB\n> SAMPLETON",
		">> Exampleweg 12\r\n>> 1234AB",
		"Your parcel goes to EXAMPLEWEG 12B, 1234AB SAMPLETON today.",
		"Exampleweg 12-B, 1234 ab Sampleton",
		"Delivered to 12 B, 1234 AB",
		"Postcode 1234 AB, house number 12",
		"Exampleweg 12, Sampleton",
		"exampleweg, 12b",
		"P. Doe, Example-weg 12",
		"Example weg 12",
	} {
		if got := found(details, personal.Address, text); len(got) != 1 {
			t.Errorf("address in %q = %q; want one match", text, got)
		}
	}
	for _, text := range []string{
		"1234 AB Sampleton",
		"Exampleweg 14\n1234 AB Sampleton",
		"Exampleweg 112, 1234 AB Sampleton",
		"Exampleweg 120",
		"Exampleweg in Sampleton",
		"Exampleweg 1, 2 bags",
		"Order 12 " + strings.Repeat("of the parcels ", 5) + "for 1234 AB",
		"1234 AB Sampleton, delivery window 13-14, " + strings.Repeat("x", 30) + " 12",
		"Exampleweg 14, 1234 ABC",
		"Room 12 at 51234 AB",
		"Delivery 12:30 to 1234 AB",
		"Price 12.50 EUR, 1234 AB",
		"Total 3,12 for 1234 AB",
	} {
		if got := found(details, personal.Address, text); len(got) != 0 {
			t.Errorf("address in %q = %q; want none", text, got)
		}
	}
}

func TestFindReturnsSpansInTheOriginalText(t *testing.T) {
	t.Parallel()
	details := savedDetails(t)
	text := "> Ship to:\n> Exampleweg 12\n> 1234 AB Sampleton\n> Call 06 12345678 or mail pat.doe%40example.com"
	want := []personal.Match{
		{Kind: personal.Address, Start: strings.Index(text, "Exampleweg"), End: strings.Index(text, " Sampleton")},
		{Kind: personal.Phone, Start: strings.Index(text, "06 "), End: strings.Index(text, " or")},
		{Kind: personal.Email, Start: strings.Index(text, "pat."), End: len(text)},
	}
	if got := details.Find(text); !slices.Equal(got, want) {
		t.Fatalf("Find = %+v; want %+v", got, want)
	}
	if kinds := details.KindsIn(text); !slices.Equal(kinds, []personal.Kind{personal.Email, personal.Phone, personal.Address}) {
		t.Fatalf("KindsIn = %v", kinds)
	}
	if kinds := details.KindsIn("Call 06 12345678"); !slices.Equal(kinds, []personal.Kind{personal.Phone}) {
		t.Fatalf("KindsIn = %v", kinds)
	}
	if !details.Contains("tel:+31612345678") || details.Contains("Exampleweg in Sampleton") {
		t.Fatal("Contains disagrees with Find")
	}
}

// The national significant number follows from the saved number's real country code, which can
// be one, two or three digits.
func TestFindPhoneByCountryCode(t *testing.T) {
	t.Parallel()
	cases := []struct {
		saved     string
		matches   []string
		different []string
	}{
		{"+15550100199", []string{"+1 (555) 010-0199", "(555) 010-0199", "555 010 0199", "15550100199"}, []string{"0100199", "50100199", "+7 555 010 0199"}},
		{"+493012345678", []string{"+49 30 - 1234 5678", "+49 (0) 30 - 12345678", "030 - 12345678", "030 \u2013 12345678", "030\u201412345678", "3012345678"}, []string{"012345678", "12345678", "+43 30 12345678"}},
		{"+352621123456", []string{"+352 621 123 456", "00352 621 123 456", "621 123 456", "0621 123 456"}, []string{"21123456", "021123456", "52621123456"}},
		{"+31612345678", []string{"0612345678", "612345678"}, []string{"12345678", "012345678", "1612345678"}},
	}
	for _, c := range cases {
		details := personal.Details{Phone: c.saved}
		for _, text := range c.matches {
			if got := found(details, personal.Phone, text); !slices.Equal(got, []string{text}) {
				t.Errorf("%s in %q = %q; want the whole text", c.saved, text, got)
			}
		}
		for _, text := range c.different {
			if got := found(details, personal.Phone, text); len(got) != 0 {
				t.Errorf("%s in %q = %q; want none", c.saved, text, got)
			}
		}
	}
}

// Most text the matcher reads holds no saved detail, such as a long mail. Searching it costs a few
// allocations at most, however long the text is, even when it names the saved street.
func TestFindIsCheapOnTextWithoutADetail(t *testing.T) {
	const cheap = 20
	details := savedDetails(t)
	for _, sentences := range []int{200, 2000} {
		prose := strings.Repeat("The parcel left the depot this morning and arrives later today. ", sentences)
		for _, text := range []string{prose, prose + "Exampleweg is closed for works."} {
			details.Contains(text)
			if allocations := testing.AllocsPerRun(10, func() { details.Contains(text) }); allocations > cheap {
				t.Fatalf("searching %d sentences made %.0f allocations, want at most %d", sentences, allocations, cheap)
			}
		}
	}
}

func TestFindSkipsDetailsThatAreNotSaved(t *testing.T) {
	t.Parallel()
	text := "pat.doe@example.com, 06 12345678, Exampleweg 12B, 1234 AB"
	if got := (personal.Details{}).Find(text); len(got) != 0 {
		t.Fatalf("empty details found %+v", got)
	}
	phoneOnly := personal.Details{Phone: "+31612345678"}
	if kinds := phoneOnly.KindsIn(text); !slices.Equal(kinds, []personal.Kind{personal.Phone}) {
		t.Fatalf("KindsIn = %v", kinds)
	}
}
