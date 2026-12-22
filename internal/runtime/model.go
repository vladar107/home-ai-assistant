package runtime

import (
	"fmt"
	"slices"
	"strings"
)

// The levels Pi accepts, from the least to the most.
var Efforts = []string{"off", "minimal", "low", "medium", "high", "xhigh", "max"}

const DefaultEffort = "medium"

func ValidEffort(effort string) bool {
	return slices.Contains(Efforts, effort)
}

type ModelEffort struct {
	Model  string
	Effort string
}

// Like Pi, it takes the text after the last colon as the effort only when that is a known level, so
// a model id may contain colons.
func ParseModelEffort(value string) (ModelEffort, error) {
	model, effort := value, DefaultEffort
	if index := strings.LastIndex(value, ":"); index >= 0 && ValidEffort(value[index+1:]) {
		model, effort = value[:index], value[index+1:]
	}
	if model == "" {
		return ModelEffort{}, fmt.Errorf("model is required")
	}
	return ModelEffort{Model: model, Effort: effort}, nil
}

func (m ModelEffort) String() string {
	return m.Model + ":" + m.Effort
}
