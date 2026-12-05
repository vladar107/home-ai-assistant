package config

import (
	"fmt"
	"os"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	// assistantNameMaxRunes keeps the name and the Telegram profile texts built around it within
	// Telegram's limits.
	assistantNameMaxRunes = 32

	AssistantFeminine  = "feminine"
	AssistantMasculine = "masculine"
)

// AssistantConfig is the assistant's own identity: its name in each interface language and the
// grammatical gender of its Russian first person. No name means no identity.
type AssistantConfig struct {
	Name   string
	NameRU string
	Gender string
}

// Named reports whether the deployment gives the assistant a name.
func (c AssistantConfig) Named() bool { return c.Name != "" }

func loadAssistantConfig(cfg *AssistantConfig) error {
	cfg.Name = strings.TrimSpace(os.Getenv("HOME_AGENT_ASSISTANT_NAME"))
	cfg.NameRU = strings.TrimSpace(os.Getenv("HOME_AGENT_ASSISTANT_NAME_RU"))
	cfg.Gender = strings.TrimSpace(os.Getenv("HOME_AGENT_ASSISTANT_GENDER"))
	if cfg.Name != "" && cfg.NameRU == "" {
		cfg.NameRU = cfg.Name
	}
	return cfg.validate()
}

func (c AssistantConfig) validate() error {
	if c.Name == "" {
		if c.NameRU != "" || c.Gender != "" {
			return fmt.Errorf("HOME_AGENT_ASSISTANT_NAME_RU and HOME_AGENT_ASSISTANT_GENDER: require HOME_AGENT_ASSISTANT_NAME")
		}
		return nil
	}
	if err := validateAssistantName("HOME_AGENT_ASSISTANT_NAME", c.Name); err != nil {
		return err
	}
	if c.NameRU != "" {
		if err := validateAssistantName("HOME_AGENT_ASSISTANT_NAME_RU", c.NameRU); err != nil {
			return err
		}
	}
	if c.Gender != AssistantFeminine && c.Gender != AssistantMasculine {
		return fmt.Errorf("HOME_AGENT_ASSISTANT_GENDER: must be %s or %s when HOME_AGENT_ASSISTANT_NAME is set", AssistantFeminine, AssistantMasculine)
	}
	return nil
}

func validateAssistantName(variable, name string) error {
	if n := utf8.RuneCountInString(name); !utf8.ValidString(name) || n < 1 || n > assistantNameMaxRunes || strings.ContainsFunc(name, unicode.IsControl) {
		return fmt.Errorf("%s: must be 1 to %d characters without control characters", variable, assistantNameMaxRunes)
	}
	return nil
}
