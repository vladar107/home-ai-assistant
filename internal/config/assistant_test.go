package config

import (
	"strings"
	"testing"
)

func setAssistantEnv(t *testing.T, name, nameRU, gender string) {
	t.Helper()
	t.Setenv("HOME_AGENT_ASSISTANT_NAME", name)
	t.Setenv("HOME_AGENT_ASSISTANT_NAME_RU", nameRU)
	t.Setenv("HOME_AGENT_ASSISTANT_GENDER", gender)
}

func TestAssistantLoadsANameAndDefaultsItsRussianSpelling(t *testing.T) {
	setAssistantEnv(t, " Nova ", "Нова", "feminine")
	var cfg AssistantConfig
	if err := loadAssistantConfig(&cfg); err != nil {
		t.Fatal(err)
	}
	if cfg != (AssistantConfig{Name: "Nova", NameRU: "Нова", Gender: AssistantFeminine}) {
		t.Fatalf("config = %+v", cfg)
	}

	setAssistantEnv(t, "Nova", "", "masculine")
	cfg = AssistantConfig{}
	if err := loadAssistantConfig(&cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.NameRU != "Nova" || cfg.Gender != AssistantMasculine || cfg.Name != "Nova" {
		t.Fatalf("config = %+v", cfg)
	}

	setAssistantEnv(t, "", "", "")
	cfg = AssistantConfig{}
	if err := loadAssistantConfig(&cfg); err != nil || cfg != (AssistantConfig{}) {
		t.Fatalf("no name = %+v %v", cfg, err)
	}
}

func TestAssistantRejectsInvalidSettings(t *testing.T) {
	tests := []struct {
		name, assistant, assistantRU, gender, want string
	}{
		{"name without gender", "Nova", "", "", "HOME_AGENT_ASSISTANT_GENDER"},
		{"unknown gender", "Nova", "", "neuter", "HOME_AGENT_ASSISTANT_GENDER"},
		{"name too long", strings.Repeat("N", 33), "", "feminine", "HOME_AGENT_ASSISTANT_NAME"},
		{"Russian name too long", "Nova", strings.Repeat("Н", 33), "feminine", "HOME_AGENT_ASSISTANT_NAME_RU"},
		{"name with a newline", "No\nva", "", "feminine", "HOME_AGENT_ASSISTANT_NAME"},
		{"name invalid UTF-8", "Nova\xff", "", "feminine", "HOME_AGENT_ASSISTANT_NAME"},
		{"Russian name without a name", "", "Нова", "", "require HOME_AGENT_ASSISTANT_NAME"},
		{"gender without a name", "", "", "feminine", "require HOME_AGENT_ASSISTANT_NAME"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			setAssistantEnv(t, test.assistant, test.assistantRU, test.gender)
			var cfg AssistantConfig
			err := loadAssistantConfig(&cfg)
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("error = %v, want %q", err, test.want)
			}
			if test.assistant != "" && strings.Contains(err.Error(), test.assistant) {
				t.Fatalf("error echoes the name: %v", err)
			}
		})
	}
}

func TestAssistantMailDisplayNameDefaultsToTheAssistantsName(t *testing.T) {
	setAssistantMailEnv(t, map[string]string{"HOME_AGENT_ASSISTANT_MAIL_DISPLAY_NAME": ""})
	cfg := defaultAssistantMailConfig()
	if err := loadAssistantMailConfig(&cfg, "Nova"); err != nil {
		t.Fatal(err)
	}
	if cfg.DisplayName != "Nova" {
		t.Fatalf("display name = %q", cfg.DisplayName)
	}

	setAssistantMailEnv(t, nil)
	cfg = defaultAssistantMailConfig()
	if err := loadAssistantMailConfig(&cfg, "Nova"); err != nil {
		t.Fatal(err)
	}
	if cfg.DisplayName != "Helper (AI assistant)" {
		t.Fatalf("display name = %q", cfg.DisplayName)
	}
}

func TestAssistantMailNeedsADisplayNameOrAnAssistantName(t *testing.T) {
	setAssistantMailEnv(t, map[string]string{"HOME_AGENT_ASSISTANT_MAIL_DISPLAY_NAME": ""})
	cfg := defaultAssistantMailConfig()
	err := loadAssistantMailConfig(&cfg, "")
	if err == nil || !strings.Contains(err.Error(), "HOME_AGENT_ASSISTANT_NAME set") {
		t.Fatalf("error = %v", err)
	}
}
