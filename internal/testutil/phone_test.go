package testutil

import "testing"

func TestHoldsSamplePhone(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		text string
		want bool
	}{
		{"call +442079460958 now", true},
		{"+44 20 7946 0958", true},
		{"020 7946 0958", true},
		{"+44 207 946 0958", true},
		{"+44 (0)20 79 46 09 58", true},
		{"020 7946/0958", true},
		{"020 7946\u20130958", true},
		{"020 7946 \u2014 0958", true},
		{"020\u00a07946\u00a00958", true},
		{"020\u202f7946\u202f0958", true},
		{`msg="020\u00a07946\u00a00958"`, true},
		{"7946-0958", true},
		{"79460958", true},
		{"id=179460958", true},
		{"1797946123456", false},
		{"time=2026-12-22T14:46:09.794609+01:00", false},
		{"at=1797946000 duration=958 count=0958", false},
		{"020 7946 0959", false},
		{"7946 and then 0958", false},
	} {
		if got := HoldsSamplePhone(test.text); got != test.want {
			t.Errorf("HoldsSamplePhone(%q) = %v, want %v", test.text, got, test.want)
		}
	}
}
