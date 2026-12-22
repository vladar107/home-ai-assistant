package weekday

import (
	"slices"
	"testing"
	"time"
)

func TestNameStartsWeekOnMonday(t *testing.T) {
	if Name(time.Monday) != "mon" || Name(time.Sunday) != "sun" || Name(time.Saturday) != "sat" {
		t.Fatalf("Name: mon=%q sun=%q sat=%q", Name(time.Monday), Name(time.Sunday), Name(time.Saturday))
	}
}

func TestNormalize(t *testing.T) {
	days, err := Normalize([]string{" Fri", "mon", "MON", "wed "})
	if err != nil || !slices.Equal(days, []string{"mon", "wed", "fri"}) {
		t.Fatalf("Normalize = %v, %v", days, err)
	}
	if _, err := Normalize([]string{"mon", "monday"}); err == nil {
		t.Fatal("Normalize accepted a value that is not a day")
	}
	if days, err := Normalize(nil); err != nil || len(days) != 0 {
		t.Fatalf("Normalize(nil) = %v, %v", days, err)
	}
}
