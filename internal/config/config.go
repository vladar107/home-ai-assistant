package config

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const (
	defaultListenAddress   = "127.0.0.1:8080"
	defaultShutdownTimeout = 10 * time.Second
	DefaultDataDir         = "./data"
	defaultTimezone        = "Europe/Amsterdam"
	databaseFilename       = "home-agent.db"
)

type Config struct {
	ListenAddress    string
	ShutdownTimeout  time.Duration
	AllowNonLoopback bool
	DataDir          string
	// Timezone is the household's IANA zone: chat turns tell the model the time in it, and
	// scheduled jobs use it unless a job names its own.
	Timezone      string
	Telegram      TelegramConfig
	Conversation  ConversationConfig
	Notion        NotionConfig
	Google        GoogleConfig
	Assistant     AssistantConfig
	AssistantMail AssistantMailConfig
	NAS           NASConfig
	MCP           MCPConfig
	Web           WebConfig
	NS            NSConfig
	Flights       FlightsConfig
	HA            HAConfig
	Parcels       ParcelsConfig
	Grafana       GrafanaConfig
	Bus           BusConfig
	Location      LocationConfig
	Tasks         TasksConfig
	Watches       WatchesConfig
	TypeSafe      TypeSafeConfig
	Observability ObservabilityConfig
}

func Load() (Config, error) {
	if err := loadDotEnv(".env"); err != nil {
		return Config{}, err
	}

	cfg := Config{
		ListenAddress:   envOrDefault("HOME_AGENT_LISTEN_ADDRESS", defaultListenAddress),
		ShutdownTimeout: defaultShutdownTimeout,
		DataDir:         envOrDefault("HOME_AGENT_DATA_DIR", DefaultDataDir),
		Timezone:        envOrDefault("HOME_AGENT_TIMEZONE", defaultTimezone),
		Telegram:        defaultTelegramConfig(),
		Conversation:    defaultConversationConfig(),
		Notion:          defaultNotionConfig(),
		Google:          defaultGoogleConfig(),
		AssistantMail:   defaultAssistantMailConfig(),
		NAS:             defaultNASConfig(),
		Web:             defaultWebConfig(),
		NS:              defaultNSConfig(),
		Flights:         defaultFlightsConfig(),
		HA:              defaultHAConfig(),
		Grafana:         defaultGrafanaConfig(),
		Bus:             defaultBusConfig(),
		Location:        defaultLocationConfig(),
		Tasks:           defaultTasksConfig(),
		TypeSafe:        defaultTypeSafeConfig(),
		Observability:   defaultObservabilityConfig(),
	}

	if value := os.Getenv("HOME_AGENT_SHUTDOWN_TIMEOUT"); value != "" {
		timeout, err := time.ParseDuration(value)
		if err != nil {
			return Config{}, fmt.Errorf("HOME_AGENT_SHUTDOWN_TIMEOUT: %w", err)
		}
		cfg.ShutdownTimeout = timeout
	}

	if value := os.Getenv("HOME_AGENT_ALLOW_NON_LOOPBACK"); value != "" {
		allow, err := strconv.ParseBool(value)
		if err != nil {
			return Config{}, fmt.Errorf("HOME_AGENT_ALLOW_NON_LOOPBACK: %w", err)
		}
		cfg.AllowNonLoopback = allow
	}

	if value := os.Getenv("HOME_AGENT_TELEGRAM_ENABLED"); value != "" {
		enabled, err := strconv.ParseBool(value)
		if err != nil {
			return Config{}, fmt.Errorf("HOME_AGENT_TELEGRAM_ENABLED: must be true or false")
		}
		cfg.Telegram.Enabled = enabled
	}

	if err := loadObservabilityConfig(&cfg.Observability); err != nil {
		return Config{}, err
	}

	if cfg.Telegram.Enabled {
		if err := loadTelegramConfig(&cfg.Telegram); err != nil {
			return Config{}, err
		}
	}
	if err := loadConversationConfig(&cfg.Conversation); err != nil {
		return Config{}, err
	}
	if err := loadNotionConfig(&cfg.Notion); err != nil {
		return Config{}, err
	}
	if err := loadNASConfig(&cfg.NAS); err != nil {
		return Config{}, err
	}
	if err := loadMCPConfig(&cfg.MCP); err != nil {
		return Config{}, err
	}
	if err := loadGoogleConfig(&cfg.Google); err != nil {
		return Config{}, err
	}
	if err := loadAssistantConfig(&cfg.Assistant); err != nil {
		return Config{}, err
	}
	if err := loadAssistantMailConfig(&cfg.AssistantMail, cfg.Assistant.Name); err != nil {
		return Config{}, err
	}
	if err := loadWebConfig(&cfg.Web); err != nil {
		return Config{}, err
	}
	if err := loadBusConfig(&cfg.Bus); err != nil {
		return Config{}, err
	}
	if err := loadLocationConfig(&cfg.Location); err != nil {
		return Config{}, err
	}
	if err := loadTasksConfig(&cfg.Tasks); err != nil {
		return Config{}, err
	}
	if err := loadWatchesConfig(&cfg.Watches); err != nil {
		return Config{}, err
	}
	if err := loadNSConfig(&cfg.NS); err != nil {
		return Config{}, err
	}
	if err := loadFlightsConfig(&cfg.Flights); err != nil {
		return Config{}, err
	}
	if err := loadHAConfig(&cfg.HA); err != nil {
		return Config{}, err
	}
	if err := loadParcelsConfig(&cfg.Parcels); err != nil {
		return Config{}, err
	}
	if err := loadGrafanaConfig(&cfg.Grafana); err != nil {
		return Config{}, err
	}
	if err := loadTypeSafeConfig(&cfg.TypeSafe); err != nil {
		return Config{}, err
	}

	if err := cfg.Validate(); err != nil {
		return Config{}, err
	}

	return cfg, nil
}

func (c Config) Validate() error {
	host, port, err := net.SplitHostPort(c.ListenAddress)
	if err != nil {
		return fmt.Errorf("HOME_AGENT_LISTEN_ADDRESS: %w", err)
	}
	if port == "" {
		return fmt.Errorf("HOME_AGENT_LISTEN_ADDRESS: port is required")
	}
	portNumber, err := strconv.Atoi(port)
	if err != nil || portNumber < 1 || portNumber > 65535 {
		return fmt.Errorf("HOME_AGENT_LISTEN_ADDRESS: port must be between 1 and 65535")
	}

	if !c.AllowNonLoopback {
		ip := net.ParseIP(host)
		if host != "localhost" && (ip == nil || !ip.IsLoopback()) {
			return fmt.Errorf("HOME_AGENT_LISTEN_ADDRESS: non-loopback address requires HOME_AGENT_ALLOW_NON_LOOPBACK=true")
		}
	}

	if c.ShutdownTimeout <= 0 {
		return fmt.Errorf("HOME_AGENT_SHUTDOWN_TIMEOUT: must be greater than zero")
	}
	if strings.TrimSpace(c.DataDir) == "" {
		return fmt.Errorf("HOME_AGENT_DATA_DIR: must not be empty")
	}
	if c.Timezone == "" || c.Timezone == "Local" {
		return fmt.Errorf("HOME_AGENT_TIMEZONE: must be an IANA time zone such as Europe/Amsterdam")
	}
	if _, err := time.LoadLocation(c.Timezone); err != nil {
		return fmt.Errorf("HOME_AGENT_TIMEZONE: unknown time zone %q", c.Timezone)
	}
	if err := c.Telegram.validate(); err != nil {
		return err
	}
	if err := c.Conversation.validate(); err != nil {
		return err
	}
	if c.Conversation.Enabled && !c.Telegram.Enabled {
		return fmt.Errorf("HOME_AGENT_CONVERSATION_ENABLED: requires HOME_AGENT_TELEGRAM_ENABLED=true")
	}
	if err := c.Notion.validate(); err != nil {
		return err
	}
	if c.Notion.Enabled && !c.Conversation.Enabled {
		return fmt.Errorf("HOME_AGENT_NOTION_ENABLED: requires HOME_AGENT_CONVERSATION_ENABLED=true")
	}
	if err := c.NAS.validate(); err != nil {
		return err
	}
	if c.NAS.Enabled && !c.Conversation.Enabled {
		return fmt.Errorf("HOME_AGENT_NAS_ENABLED: requires HOME_AGENT_CONVERSATION_ENABLED=true")
	}
	if c.MCP.Enabled() && !c.Conversation.Enabled {
		return fmt.Errorf("HOME_AGENT_MCP_SERVERS_FILE: requires HOME_AGENT_CONVERSATION_ENABLED=true")
	}
	if err := c.Google.validate(); err != nil {
		return err
	}
	if err := c.MCP.validate(c.Google.RedirectURL); err != nil {
		return err
	}
	if c.Google.Enabled && !c.Conversation.Enabled {
		return fmt.Errorf("HOME_AGENT_GOOGLE_ENABLED: requires HOME_AGENT_CONVERSATION_ENABLED=true")
	}
	if err := c.Assistant.validate(); err != nil {
		return err
	}
	if err := c.AssistantMail.validate(); err != nil {
		return err
	}
	if c.AssistantMail.Enabled && !c.Conversation.Enabled {
		return fmt.Errorf("HOME_AGENT_ASSISTANT_MAIL_ENABLED: requires HOME_AGENT_CONVERSATION_ENABLED=true")
	}
	if err := c.Web.validate(); err != nil {
		return err
	}
	if c.Web.Enabled && !c.Conversation.Enabled {
		return fmt.Errorf("HOME_AGENT_WEB_ENABLED: requires HOME_AGENT_CONVERSATION_ENABLED=true")
	}
	if err := c.NS.validate(); err != nil {
		return err
	}
	if c.NS.Enabled() && !c.Conversation.Enabled {
		return fmt.Errorf("HOME_AGENT_NS_API_KEY or HOME_AGENT_NS_API_KEY_FILE: requires HOME_AGENT_CONVERSATION_ENABLED=true")
	}
	if err := c.Flights.validate(); err != nil {
		return err
	}
	if c.Flights.Enabled() && !c.Conversation.Enabled {
		return fmt.Errorf("HOME_AGENT_FLIGHTS_API_KEY or HOME_AGENT_FLIGHTS_API_KEY_FILE: requires HOME_AGENT_CONVERSATION_ENABLED=true")
	}
	if err := c.HA.validate(); err != nil {
		return err
	}
	if c.HA.Enabled() && !c.Conversation.Enabled {
		return fmt.Errorf("HOME_AGENT_HA_TOKEN or HOME_AGENT_HA_TOKEN_FILE: requires HOME_AGENT_CONVERSATION_ENABLED=true")
	}
	var allowed []string
	for _, user := range c.Telegram.Users {
		allowed = append(allowed, user.PrincipalID)
	}
	if err := c.Parcels.validate(allowed); err != nil {
		return err
	}
	if err := c.AssistantMail.validateAllowlist(allowed); err != nil {
		return err
	}
	if len(c.Parcels.Sources) > 0 && !c.HA.Enabled() {
		return fmt.Errorf("HOME_AGENT_PARCEL_SOURCES: requires HOME_AGENT_HA_TOKEN or HOME_AGENT_HA_TOKEN_FILE")
	}
	if err := c.Grafana.validate(); err != nil {
		return err
	}
	if c.Grafana.Enabled() && !c.Conversation.Enabled {
		return fmt.Errorf("HOME_AGENT_GRAFANA_TOKEN or HOME_AGENT_GRAFANA_TOKEN_FILE: requires HOME_AGENT_CONVERSATION_ENABLED=true")
	}
	if err := c.Bus.validate(); err != nil {
		return err
	}
	if c.Bus.Enabled && !c.Conversation.Enabled {
		return fmt.Errorf("HOME_AGENT_BUS_ENABLED: requires HOME_AGENT_CONVERSATION_ENABLED=true")
	}
	if err := c.Location.validate(); err != nil {
		return err
	}
	if c.Location.Enabled && !c.Conversation.Enabled {
		return fmt.Errorf("HOME_AGENT_LOCATION_ENABLED: requires HOME_AGENT_CONVERSATION_ENABLED=true")
	}
	if err := c.Tasks.validate(); err != nil {
		return err
	}
	if c.Tasks.Enabled && !c.Conversation.Enabled {
		return fmt.Errorf("HOME_AGENT_TASKS_ENABLED: requires HOME_AGENT_CONVERSATION_ENABLED=true")
	}
	if c.Watches.Enabled && !c.Conversation.Enabled {
		return fmt.Errorf("HOME_AGENT_WATCHES_ENABLED: requires HOME_AGENT_CONVERSATION_ENABLED=true")
	}
	if err := c.TypeSafe.validate(); err != nil {
		return err
	}
	if c.TypeSafe.Enabled() && !c.Conversation.Enabled {
		return fmt.Errorf("HOME_AGENT_TYPESAFEAI_KEY or HOME_AGENT_TYPESAFEAI_KEY_FILE: requires HOME_AGENT_CONVERSATION_ENABLED=true")
	}
	if err := c.Observability.validate(); err != nil {
		return err
	}

	return nil
}

func (c Config) DatabasePath() string {
	return filepath.Join(c.DataDir, databaseFilename)
}

func envOrDefault(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}
