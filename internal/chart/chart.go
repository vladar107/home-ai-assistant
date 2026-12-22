// Neither hundreds of points nor the arithmetic on them should pass through the model.
package chart

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"time"
)

const (
	Width  = 1200
	Height = 700

	MaximumSeries = 4
	// One value axis on each side.
	MaximumUnits = 2
)

type Kind string

const (
	Line Kind = "line"
	Step Kind = "step"
	Bar  Kind = "bar"
)

// A shifted comparison's points are at the time they fell plus the shift.
type Series struct {
	Label string
	// Series with the same unit share a value axis.
	Unit   string
	Points []Point
	Dashed bool
}

type Chart struct {
	Title  string
	Kind   Kind
	Series []Series
	// Nil means UTC.
	Location *time.Location
}

var (
	ErrSeriesCount = errors.New("a chart needs 1 to " + strconv.Itoa(MaximumSeries) + " series")
	ErrUnitCount   = errors.New("a chart has at most " + strconv.Itoa(MaximumUnits) + " units")
	ErrValueRange  = errors.New("a value is not a number, or is too large or too small to chart")
)

// Beyond these the axis arithmetic loses its precision: ticks no longer step apart, or the span
// between them overflows.
const (
	MaximumMagnitude = 1e15
	MinimumMagnitude = 1e-9
)

func Chartable(value float64) bool {
	magnitude := math.Abs(value)
	return value == 0 || (magnitude >= MinimumMagnitude && magnitude <= MaximumMagnitude)
}

func (c Chart) check() error {
	switch c.Kind {
	case Line, Step, Bar:
	default:
		return fmt.Errorf("unknown chart kind %q", c.Kind)
	}
	if len(c.Series) == 0 || len(c.Series) > MaximumSeries {
		return ErrSeriesCount
	}
	if len(c.units()) > MaximumUnits {
		return ErrUnitCount
	}
	for index, series := range c.Series {
		if len(series.Points) == 0 {
			return fmt.Errorf("series %d has no points", index+1)
		}
		for _, point := range series.Points {
			if !Chartable(point.Value) {
				return fmt.Errorf("series %d: %w", index+1, ErrValueRange)
			}
		}
	}
	return nil
}

func (c Chart) units() []string {
	var units []string
	for _, series := range c.Series {
		known := false
		for _, unit := range units {
			known = known || unit == series.Unit
		}
		if !known {
			units = append(units, series.Unit)
		}
	}
	return units
}

type Shift string

const (
	NoShift  Shift = ""
	OneWeek  Shift = "1w"
	OneMonth Shift = "1M"
	OneYear  Shift = "1y"
)

var Shifts = []Shift{OneWeek, OneMonth, OneYear}

func (s Shift) Back(at time.Time) time.Time {
	years, months, days := s.period()
	return addClamped(at, -years, -months, -days)
}

func (s Shift) Forward(at time.Time) time.Time {
	years, months, days := s.period()
	return addClamped(at, years, months, days)
}

// A month after the 31st is the last day of a shorter month, where AddDate would run over into the
// month after it.
func addClamped(at time.Time, years, months, days int) time.Time {
	if months == 0 && years == 0 {
		return at.AddDate(0, 0, days)
	}
	first := time.Date(at.Year()+years, at.Month()+time.Month(months), 1, at.Hour(), at.Minute(), at.Second(), at.Nanosecond(), at.Location())
	last := first.AddDate(0, 1, -1).Day()
	return time.Date(first.Year(), first.Month(), min(at.Day(), last), at.Hour(), at.Minute(), at.Second(), at.Nanosecond(), at.Location()).AddDate(0, 0, days)
}

func (s Shift) period() (years, months, days int) {
	switch s {
	case OneWeek:
		return 0, 0, 7
	case OneMonth:
		return 0, 1, 0
	case OneYear:
		return 1, 0, 0
	}
	return 0, 0, 0
}

func (s Shift) words() string {
	switch s {
	case OneWeek:
		return "1 week"
	case OneMonth:
		return "1 month"
	case OneYear:
		return "1 year"
	}
	return ""
}
