package localtime

import (
	"fmt"
	"time"
)

const layout = "Monday 2 January 2006, 15:04 MST"

func LoadZone(zone string) (*time.Location, error) {
	if zone == "" || zone == "Local" {
		return nil, fmt.Errorf("the time zone must be an IANA name such as Europe/Amsterdam")
	}
	location, err := time.LoadLocation(zone)
	if err != nil {
		return nil, fmt.Errorf("the time zone %q is not known", zone)
	}
	return location, nil
}

// The zone was validated when its record was saved. Should it ever stop loading, it is UTC, so
// times written with the location's own name stay true.
func SavedZone(zone string) *time.Location {
	location, err := LoadZone(zone)
	if err != nil {
		return time.UTC
	}
	return location
}

func Format(at time.Time, location *time.Location) string {
	return at.In(location).Format(layout) + " (" + location.String() + ")"
}
