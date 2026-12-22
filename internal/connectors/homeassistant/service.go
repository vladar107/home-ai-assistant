package homeassistant

import (
	"context"
	"fmt"
	"log/slog"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/vladar107/home-ai-assistant/internal/approval"
	"github.com/vladar107/home-ai-assistant/internal/integration"
	"github.com/vladar107/home-ai-assistant/internal/module"
)

const (
	Integration    = "homeassistant"
	DefaultBaseURL = "https://ha.home"
)

type Config struct {
	// Created by a non-admin Home Assistant user.
	Token   string
	BaseURL string
	Now     func() time.Time
}

type Proposer interface {
	Propose(context.Context, string, approval.Proposal) (approval.Record, error)
}

type ExposureChecker interface {
	External(ctx context.Context, principalID string) bool
}

type Service struct {
	client   *client
	switches integration.SwitchReader
	proposer Proposer
	exposure ExposureChecker
	logger   *slog.Logger
	now      func() time.Time

	snapshotMu sync.Mutex
	snapshot   *snapshot

	// Set once before the service handles turns.
	parcels *ParcelSource

	running atomic.Bool
}

var (
	_ module.Module        = (*Service)(nil)
	_ integration.Switched = (*Service)(nil)
)

func NewService(cfg Config, switches integration.SwitchReader, proposer Proposer, logger *slog.Logger) (*Service, error) {
	if switches == nil {
		return nil, fmt.Errorf("home assistant switches are required")
	}
	if logger == nil {
		return nil, fmt.Errorf("home assistant logger is required")
	}
	token := strings.TrimSpace(cfg.Token)
	if token == "" {
		return nil, fmt.Errorf("home assistant token is required")
	}
	base := cfg.BaseURL
	if base == "" {
		base = DefaultBaseURL
	}
	parsed, err := url.Parse(strings.TrimRight(base, "/"))
	if err != nil || (parsed.Scheme != "https" && parsed.Scheme != "http") || parsed.Host == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Path != "" {
		return nil, fmt.Errorf("home assistant URL must be an http or https origin without credentials, path, or query")
	}
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	return &Service{
		client:   newClient(parsed, token),
		switches: switches,
		proposer: proposer,
		logger:   logger,
		now:      now,
	}, nil
}

// nil never gates immediate home actions. Call it before the service handles turns.
func (s *Service) SetExposure(checker ExposureChecker) {
	s.exposure = checker
}

func (s *Service) Descriptor() module.Descriptor {
	return module.Descriptor{ID: Integration, Version: "0.1.0", Kind: module.KindConnector}
}

func (s *Service) Start(context.Context) error {
	s.running.Store(true)
	return nil
}

func (s *Service) Ready(context.Context) error {
	if !s.running.Load() {
		return fmt.Errorf("home assistant connector is not running")
	}
	return nil
}

func (s *Service) Shutdown(context.Context) error {
	s.running.Store(false)
	s.client.http.CloseIdleConnections()
	return nil
}

// On by default because the home is shared.
var Switch = integration.Switch{Integration: Integration, Name: "The home", DefaultOn: true}

func (s *Service) Switch() integration.Switch { return Switch }

func (s *Service) enabled(ctx context.Context, principalID string) (bool, error) {
	return s.switches.Enabled(ctx, principalID, Switch)
}

// Exposed devices that need confirmation withhold every immediate home action while they stay
// exposed.
type Exposure struct {
	Checked   bool
	Conflicts []string
}

func (s *Service) Exposure(ctx context.Context) Exposure {
	snap, err := s.current(ctx)
	if err != nil || !snap.guarded {
		return Exposure{}
	}
	return Exposure{Checked: true, Conflicts: snap.conflicts}
}
