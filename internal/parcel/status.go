package parcel

import "strings"

type Status string

const (
	StatusRegistered     Status = "registered"
	StatusInTransit      Status = "in_transit"
	StatusOutForDelivery Status = "out_for_delivery"
	StatusAtPickupPoint  Status = "at_pickup_point"
	StatusDelivered      Status = "delivered"
	StatusProblem        Status = "problem"
	StatusUnknown        Status = "unknown"
)

var statuses = []Status{StatusRegistered, StatusInTransit, StatusOutForDelivery, StatusAtPickupPoint, StatusDelivered, StatusProblem, StatusUnknown}

func ParseStatus(value string) Status {
	value = strings.ToLower(strings.TrimSpace(value))
	value = strings.NewReplacer("-", "_", " ", "_").Replace(value)
	for _, status := range statuses {
		if string(status) == value {
			return status
		}
	}
	return StatusUnknown
}

func (s Status) Valid() bool {
	for _, status := range statuses {
		if status == s {
			return true
		}
	}
	return false
}

func (s Status) Supersedes(stored Status) bool {
	switch {
	case s == StatusUnknown || !s.Valid():
		return false
	case s == StatusProblem || stored == StatusProblem || stored == StatusUnknown:
		return true
	}
	return s.progress() >= stored.progress()
}

func (s Status) progress() int {
	switch s {
	case StatusRegistered:
		return 1
	case StatusInTransit:
		return 2
	case StatusOutForDelivery, StatusAtPickupPoint:
		return 3
	case StatusDelivered:
		return 4
	}
	return 0
}

func (s Status) Notice() bool {
	switch s {
	case StatusOutForDelivery, StatusAtPickupPoint, StatusDelivered, StatusProblem:
		return true
	}
	return false
}
