// Reads with the mailbox's own OAuth client, never with a principal's Google connection.
package assistantmail

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/vladar107/home-ai-assistant/internal/config"
	"github.com/vladar107/home-ai-assistant/internal/connectors/gmail"
	"github.com/vladar107/home-ai-assistant/internal/connectors/google"
	"github.com/vladar107/home-ai-assistant/internal/integration"
	"github.com/vladar107/home-ai-assistant/internal/locale"
	"github.com/vladar107/home-ai-assistant/internal/module"
	"github.com/vladar107/home-ai-assistant/internal/personal"
)

const (
	Integration = "assistant-mail"

	accessRefreshMargin = time.Minute
	maximumJitter       = time.Minute
)

var Switch = integration.Switch{Integration: Integration, Name: "Assistant mailbox", DefaultOn: true}

// Nothing is read until the operator authorizes again and restarts.
var ErrUnavailable = errors.New("the assistant mailbox is unavailable")

type Telemetry interface {
	RecordAssistantMailPoll(ctx context.Context, outcome string)
	RecordAssistantMailMessage(ctx context.Context, result string)
	RecordAssistantMailRefreshFailure(ctx context.Context, reason string)
	RecordAssistantMailNotice(ctx context.Context, outcome string)
	RecordAssistantMailTriage(ctx context.Context, outcome string)
	RecordAssistantMailRoutineReply(ctx context.Context, outcome string)
}

// The principal must still be allowlisted and enabled, and this private chat is the only place a
// notice goes.
type Chats interface {
	ResolveActiveChat(ctx context.Context, principalID string) (int64, bool, error)
}

// Plain text, so nothing in a notice is read as formatting.
type Sender interface {
	SendPlainReply(ctx context.Context, chatID, replyToMessageID int64, text string) error
}

type TokenRefresher interface {
	Refresh(ctx context.Context, refresh string) (google.Tokens, error)
}

type Config struct {
	Mailbox    config.AssistantMailConfig
	Repository Repository
	Gmail      *gmail.Client
	Tokens     TokenRefresher
	Switches   integration.SwitchReader
	Chats      Chats
	Sender     Sender
	Logger     *slog.Logger
	// Nil writes English.
	Languages locale.Preferences
	// Nil means UTC.
	Location *time.Location
	// Nil keeps none.
	Notices *Notices
	// Nil lists every new message, untriaged.
	Checker Checker
	// Nil offers no send tool.
	Proposer Proposer
	// Required with Proposer.
	Details personal.Reader
	// Nil offers no routine replies.
	Unattended Unattended
	// Nil never marks a send as proposed after outside content.
	Exposure     ExposureChecker
	DisplayNames map[string]string
	// The zero value leaves the Russian name and gender to the model.
	Assistant config.AssistantConfig
	// Nil means time.Now.
	Now func() time.Time
	// Nil draws up to a minute at random.
	Jitter func() time.Duration
}

type Service struct {
	mailbox   config.AssistantMailConfig
	assistant config.AssistantConfig
	// The address as Gmail delivers to it, which tagged addresses are matched on.
	base       string
	repository Repository
	gmail      *gmail.Client
	tokens     TokenRefresher
	switches   integration.SwitchReader
	chats      Chats
	sender     Sender
	languages  locale.Preferences
	location   *time.Location
	notices    *Notices
	checker    Checker
	proposer   Proposer
	details    personal.Reader
	unattended Unattended
	exposure   ExposureChecker
	names      map[string]string
	logger     *slog.Logger
	telemetry  Telemetry
	now        func() time.Time
	jitter     func() time.Duration

	// No Google call is made after either is set.
	rejected       atomic.Bool
	wrongAccount   atomic.Bool
	accountChecked atomic.Bool

	tokenMu sync.Mutex
	access  string
	expiry  time.Time

	// Keeps the loop and a direct Poll from running at once, and guards failures, relistAfter, and
	// observed.
	pollMu   sync.Mutex
	failures map[string]int
	// The start of the last recovery's window, which the next poll lists again; zero when there is
	// none.
	relistAfter time.Time
	// A principal missing from it counts as off.
	observed map[string]SwitchState

	// triageMu guards triages.
	triageMu sync.Mutex
	triages  map[string]*triageState
	triageWG sync.WaitGroup

	mu     sync.Mutex
	cancel context.CancelFunc
	done   chan struct{}
}

var _ module.Module = (*Service)(nil)

func NewService(cfg Config) (*Service, error) {
	switch {
	case !cfg.Mailbox.Enabled:
		return nil, fmt.Errorf("assistant mailbox is not enabled")
	case cfg.Mailbox.Address == "" || cfg.Mailbox.RefreshToken == "":
		return nil, fmt.Errorf("assistant mailbox address and refresh token are required")
	case cfg.Mailbox.PollInterval <= 0:
		return nil, fmt.Errorf("assistant mailbox poll interval must be positive")
	case cfg.Repository == nil:
		return nil, fmt.Errorf("assistant mailbox repository is required")
	case cfg.Gmail == nil:
		return nil, fmt.Errorf("assistant mailbox Gmail client is required")
	case cfg.Tokens == nil:
		return nil, fmt.Errorf("assistant mailbox token client is required")
	case cfg.Switches == nil:
		return nil, fmt.Errorf("assistant mailbox switches are required")
	case cfg.Chats == nil || cfg.Sender == nil:
		return nil, fmt.Errorf("assistant mailbox chats and sender are required")
	case cfg.Logger == nil:
		return nil, fmt.Errorf("assistant mailbox logger is required")
	case cfg.Proposer != nil && cfg.Details == nil:
		return nil, fmt.Errorf("assistant mailbox personal details are required to propose sends")
	}
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	jitter := cfg.Jitter
	if jitter == nil {
		jitter = func() time.Duration { return rand.N(maximumJitter) }
	}
	location := cfg.Location
	if location == nil {
		location = time.UTC
	}
	local, domain, _ := strings.Cut(strings.ToLower(cfg.Mailbox.Address), "@")
	return &Service{
		mailbox: cfg.Mailbox, assistant: cfg.Assistant, base: gmailBase(local, domain), repository: cfg.Repository, gmail: cfg.Gmail,
		tokens: cfg.Tokens, switches: cfg.Switches, chats: cfg.Chats, sender: cfg.Sender, languages: cfg.Languages,
		location: location, notices: cfg.Notices, checker: cfg.Checker, proposer: cfg.Proposer, details: cfg.Details, unattended: cfg.Unattended, exposure: cfg.Exposure, names: cfg.DisplayNames, logger: cfg.Logger, telemetry: noTelemetry{}, now: now,
		jitter: jitter, failures: make(map[string]int), triages: make(map[string]*triageState),
	}, nil
}

func (s *Service) SetTelemetry(telemetry Telemetry) {
	if telemetry != nil {
		s.telemetry = telemetry
	}
}

func (s *Service) Descriptor() module.Descriptor {
	return module.Descriptor{ID: Integration, Version: "0.1.0", Kind: module.KindConnector}
}

// Refuses while a loop that a timed-out Shutdown left behind is still running.
func (s *Service) Start(context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.done != nil {
		select {
		case <-s.done:
		default:
			return fmt.Errorf("assistant mailbox is already running")
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.cancel, s.done = cancel, make(chan struct{})
	go s.loop(ctx, s.done)
	return nil
}

func (s *Service) Ready(context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cancel == nil {
		return fmt.Errorf("assistant mailbox is not running")
	}
	return nil
}

func (s *Service) Shutdown(ctx context.Context) error {
	s.mu.Lock()
	cancel, done := s.cancel, s.done
	s.cancel = nil
	s.mu.Unlock()
	if done == nil {
		return nil
	}
	if cancel != nil {
		cancel()
	}
	select {
	case <-done:
	case <-ctx.Done():
		return fmt.Errorf("shutdown assistant mailbox: %w", ctx.Err())
	}
	// The loop's end cancelled the triages it started; they still finish marking what they sent.
	if err := s.WaitTriage(ctx); err != nil {
		return fmt.Errorf("shutdown assistant mailbox triage: %w", err)
	}
	s.tokenMu.Lock()
	s.access, s.expiry = "", time.Time{}
	s.tokenMu.Unlock()
	return nil
}

func (s *Service) Available() bool {
	return !s.rejected.Load() && !s.wrongAccount.Load()
}

func (s *Service) Unavailable() string {
	switch {
	case s.wrongAccount.Load():
		return "The assistant mailbox is unavailable: its authorization is for another Google account than the configured address, so no mail is read until the operator authorizes it again and restarts."
	case s.rejected.Load():
		return "The assistant mailbox is unavailable: Google rejected its authorization, so no mail is read until the operator authorizes it again and restarts."
	}
	return ""
}

func (s *Service) loop(ctx context.Context, done chan<- struct{}) {
	defer close(done)
	wait := s.jitter()
	for {
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		err := s.Poll(ctx)
		if errors.Is(err, ErrUnavailable) {
			return
		}
		if err != nil && ctx.Err() == nil {
			s.logger.WarnContext(ctx, "assistant_mail.poll.failed", "error", err)
		}
		wait = s.mailbox.PollInterval + s.jitter()
	}
}

// A refresh token Google rejects makes the mailbox unavailable until restart.
func (s *Service) accessToken(ctx context.Context, force bool) (string, error) {
	s.tokenMu.Lock()
	defer s.tokenMu.Unlock()
	if !s.Available() {
		return "", ErrUnavailable
	}
	if !force && s.access != "" && s.now().Add(accessRefreshMargin).Before(s.expiry) {
		return s.access, nil
	}
	tokens, err := s.tokens.Refresh(ctx, s.mailbox.RefreshToken)
	if err != nil {
		var googleErr *google.Error
		if errors.As(err, &googleErr) && googleErr.Class == google.ErrorInvalidGrant {
			s.rejected.Store(true)
			s.access, s.expiry = "", time.Time{}
			s.telemetry.RecordAssistantMailRefreshFailure(ctx, "rejected")
			s.logger.ErrorContext(ctx, "assistant_mail.refresh.rejected")
			return "", ErrUnavailable
		}
		s.telemetry.RecordAssistantMailRefreshFailure(ctx, "failed")
		return "", fmt.Errorf("refresh assistant mailbox token: %w", err)
	}
	// The token client dates the expiry on the wall clock; the cache compares it on the service's.
	s.access, s.expiry = tokens.Access, s.now().Add(time.Until(tokens.Expiry))
	return s.access, nil
}

func (s *Service) call(ctx context.Context, request func(access string) error) error {
	access, err := s.accessToken(ctx, false)
	if err != nil {
		return err
	}
	err = request(access)
	var googleErr *google.Error
	if !errors.As(err, &googleErr) || googleErr.Class != google.ErrorUnauthorized {
		return err
	}
	if access, err = s.accessToken(ctx, true); err != nil {
		return err
	}
	return request(access)
}

func (s *Service) principals() []string {
	principals := make([]string, 0, len(s.mailbox.Tags))
	for principal := range s.mailbox.Tags {
		principals = append(principals, principal)
	}
	slices.Sort(principals)
	return principals
}

func (s *Service) address(principalID string) (string, bool) {
	tag, found := s.mailbox.CurrentTag(principalID)
	if !found {
		return "", false
	}
	local, domain, _ := strings.Cut(s.mailbox.Address, "@")
	return local + "+" + tag + "@" + domain, true
}

func (s *Service) Address(principalID string) (string, bool) { return s.address(principalID) }

type noTelemetry struct{}

func (noTelemetry) RecordAssistantMailPoll(context.Context, string)           {}
func (noTelemetry) RecordAssistantMailMessage(context.Context, string)        {}
func (noTelemetry) RecordAssistantMailRefreshFailure(context.Context, string) {}
func (noTelemetry) RecordAssistantMailNotice(context.Context, string)         {}
func (noTelemetry) RecordAssistantMailTriage(context.Context, string)         {}
func (noTelemetry) RecordAssistantMailRoutineReply(context.Context, string)   {}
