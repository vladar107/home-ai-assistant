package oauth

import (
	"net/http"
	"testing"
	"time"
)

func TestParseRetryAfter(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	cases := []struct {
		name  string
		value string
		want  time.Duration
	}{
		{"seconds", "30", 30 * time.Second},
		{"seconds with spaces", " 45 ", 45 * time.Second},
		{"seconds beyond the cap", "86400", maximumBackoff},
		{"seconds too large to hold", "99999999999999999", maximumBackoff},
		{"zero", "0", 0},
		{"negative", "-5", 0},
		{"HTTP date", now.Add(2 * time.Minute).Format(http.TimeFormat), 2 * time.Minute},
		{"HTTP date beyond the cap", now.Add(time.Hour).Format(http.TimeFormat), maximumBackoff},
		{"HTTP date in the past", now.Add(-time.Minute).Format(http.TimeFormat), 0},
		{"absent", "", 0},
		{"neither", "soon", 0},
		{"fractional seconds", "1.5", 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if got := parseRetryAfter(c.value, now); got != c.want {
				t.Fatalf("parseRetryAfter(%q) = %v, want %v", c.value, got, c.want)
			}
		})
	}
}
