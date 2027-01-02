package tagchars

import "testing"

func TestStripRemovesTagCharactersButKeepsFlagsAndOtherInvisibleCharacters(t *testing.T) {
	t.Parallel()
	const (
		hidden   = "\U000E0069\U000E0067\U000E006E\U000E006F\U000E0072\U000E0065"
		england  = "\U0001F3F4\U000E0067\U000E0062\U000E0065\U000E006E\U000E0067\U000E007F"
		scotland = "\U0001F3F4\U000E0067\U000E0062\U000E0073\U000E0063\U000E0074\U000E007F"
		wales    = "\U0001F3F4\U000E0067\U000E0062\U000E0077\U000E006C\U000E0073\U000E007F"
		joiners  = "\u0645\u06cc\u200c\u062e\u0648\u0627\u0647\u0645 \u0915\u094d\u200d\u0937 \U0001F468\u200d\U0001F469\u200d\U0001F467"
		others   = "a\u200bb\u00adc\u2066d\u2069e\ufe0f\U000E0100"
	)
	for _, test := range []struct{ name, in, want string }{
		{"empty", "", ""},
		{"hidden words", "Opening " + hidden + "hours", "Opening hours"},
		{"ends of the block", "a\U000E0000b\U000E0001c\U000E007Fd", "abcd"},
		{"only hidden", hidden, ""},
		{"flags", england + scotland + wales, england + scotland + wales},
		{"three-character flag", "\U0001F3F4\U000E0075\U000E0073\U000E0031\U000E007F", "\U0001F3F4\U000E0075\U000E0073\U000E0031\U000E007F"},
		{"hidden words around a flag", hidden + scotland + hidden, scotland},
		{"flag without its end", "\U0001F3F4" + hidden + " won", "\U0001F3F4 won"},
		{"flag cut by a letter", "\U0001F3F4\U000E0067\U000E0062x\U000E0073\U000E0063\U000E0074\U000E007F", "\U0001F3F4x"},
		{"flag too short", "\U0001F3F4\U000E0067\U000E0062\U000E007F", "\U0001F3F4"},
		{"flag too long", "\U0001F3F4" + hidden + "\U000E0073\U000E007F", "\U0001F3F4"},
		{"flag with a capital", "\U0001F3F4\U000E0047\U000E0062\U000E0065\U000E006E\U000E0067\U000E007F", "\U0001F3F4"},
		{"flag letters on another emoji", "\U0001F600\U000E0067\U000E0062\U000E0065\U000E006E\U000E0067\U000E007F", "\U0001F600"},
		{"black flag alone", "\U0001F3F4 and \U0001F3F4\u200d\u2620\ufe0f", "\U0001F3F4 and \U0001F3F4\u200d\u2620\ufe0f"},
		{"joiners", joiners, joiners},
		{"other invisible characters", others, others},
	} {
		if got := Strip(test.in); got != test.want {
			t.Errorf("%s: Strip(%+q) = %+q, want %+q", test.name, test.in, got, test.want)
		}
	}
}
