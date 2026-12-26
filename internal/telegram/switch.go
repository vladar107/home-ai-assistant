package telegram

import (
	"context"
	"log/slog"
	"strings"

	"github.com/vladar107/home-ai-assistant/internal/locale"
)

const (
	switchOnAction  = "on"
	switchOffAction = "off"
)

type SwitchPage struct {
	Integration         string
	Prefix              string
	Name                locale.Text
	OnLine, OffLine     locale.Text
	ExtraOnLines        []locale.Text
	OnButton, OffButton locale.Text
	// Empty logs nothing.
	Event       string
	HelpTopic   string
	PrivacyLine locale.Text
	PrivacyMore []locale.Text
	// Unset says on or off.
	SummaryOn, SummaryOff locale.Text
}

type SwitchDetails interface {
	Details(ctx context.Context) (lines []string, attention string)
}

type SwitchSettings struct {
	Page   SwitchPage
	Toggle SwitchController
	// Details is optional.
	Details SwitchDetails
	// Nil shows the page to everyone.
	Allowed func(principalID string) bool
}

func NewSwitchSection(settings SwitchSettings, logger *slog.Logger, telemetry Telemetry) Section {
	return switchSection{settings: settings, logger: logger, telemetry: telemetryOrNoop(telemetry)}
}

type switchSection struct {
	settings  SwitchSettings
	logger    *slog.Logger
	telemetry Telemetry
}

func (s switchSection) prefix() string { return s.settings.Page.Prefix }

func (s switchSection) helpTopic() string { return s.settings.Page.HelpTopic }

func (s switchSection) availableTo(principalID string) bool {
	return s.settings.Allowed == nil || s.settings.Allowed(principalID)
}

func (s switchSection) summary(ctx context.Context, principalID string) (settingsSummary, error) {
	enabled, err := s.settings.Toggle.Enabled(ctx, principalID)
	if err != nil {
		return settingsSummary{}, err
	}
	state := stateOf(ctx, enabled)
	if page := s.settings.Page; enabled && page.SummaryOn != (locale.Text{}) {
		state = page.SummaryOn.Format(ctx)
	} else if !enabled && page.SummaryOff != (locale.Text{}) {
		state = page.SummaryOff.Format(ctx)
	}
	summary := settingsSummary{name: s.settings.Page.Name.Format(ctx), state: state}
	if s.settings.Details != nil {
		if _, attention := s.settings.Details.Details(ctx); enabled {
			summary.attention = attention
		}
	}
	return summary, nil
}

func (s switchSection) render(ctx context.Context, principalID string) (settingsView, error) {
	enabled, err := s.settings.Toggle.Enabled(ctx, principalID)
	if err != nil {
		return settingsView{}, err
	}
	page := s.settings.Page
	if !enabled {
		return settingsView{
			lines:   []string{page.OffLine.Format(ctx)},
			buttons: []InlineButton{{Text: page.OnButton.Format(ctx), CallbackData: page.Prefix + ":" + switchOnAction}},
		}, nil
	}
	lines := []string{page.OnLine.Format(ctx)}
	for _, extra := range page.ExtraOnLines {
		lines = append(lines, extra.Format(ctx))
	}
	if s.settings.Details != nil {
		details, _ := s.settings.Details.Details(ctx)
		lines = append(lines, details...)
	}
	return settingsView{
		lines:   lines,
		buttons: []InlineButton{{Text: page.OffButton.Format(ctx), CallbackData: page.Prefix + ":" + switchOffAction}},
	}, nil
}

func (s switchSection) act(ctx context.Context, principalID string, _ int64, action string) (settingsOutcome, error) {
	if action != switchOnAction && action != switchOffAction {
		return settingsOutcome{}, errUnknownSettingsAction
	}
	enabled := action == switchOnAction
	if err := s.settings.Toggle.SetEnabled(ctx, principalID, enabled); err != nil {
		return settingsOutcome{}, err
	}
	if s.settings.Page.Event != "" {
		s.telemetry.ContextLogger(ctx, s.logger).InfoContext(ctx, s.settings.Page.Event, "principal_id", principalID, "enabled", enabled)
	}
	return settingsOutcome{}, nil
}

func (s switchSection) privacy(ctx context.Context, principalID string) ([]string, error) {
	enabled, err := s.settings.Toggle.Enabled(ctx, principalID)
	if err != nil || !enabled {
		return nil, err
	}
	line := s.settings.Page.PrivacyLine.Format(ctx)
	for _, more := range s.settings.Page.PrivacyMore {
		line += " " + more.Format(ctx)
	}
	return []string{line}, nil
}

func HomeDetails(exposure func(context.Context) (checked bool, conflicts []string)) SwitchDetails {
	return homeDetails(exposure)
}

func UnavailableDetails(reason func() string, name locale.Text) SwitchDetails {
	return unavailableDetails{reason: reason, name: name}
}

var (
	unavailableAttention = locale.T("%s: unavailable until the operator fixes it.", "%s: недоступно, пока оператор это не исправит.")
	homeConflictLine     = locale.T("Some quick home actions are paused while these devices that need your confirmation are exposed to Assist; unexpose them in Home Assistant: %s.", "Часть быстрых действий с домом приостановлена, пока открыты для Assist эти устройства, требующие твоего подтверждения; убери их из доступных для Assist в Home Assistant: %s.")
)

type unavailableDetails struct {
	reason func() string
	name   locale.Text
}

func (u unavailableDetails) Details(ctx context.Context) ([]string, string) {
	if reason := u.reason(); reason != "" {
		return []string{reason}, unavailableAttention.Format(ctx, u.name.Format(ctx))
	}
	return nil, ""
}

type homeDetails func(context.Context) (bool, []string)

func (h homeDetails) Details(ctx context.Context) ([]string, string) {
	checked, conflicts := h(ctx)
	switch {
	case !checked:
		return []string{HomeAssistantUncheckedLine.Format(ctx)}, homeAssistantPausedAttention.Format(ctx)
	case len(conflicts) > 0:
		return []string{homeConflictLine.Format(ctx, strings.Join(conflicts, "; "))}, homeAssistantPausedAttention.Format(ctx)
	default:
		return nil, ""
	}
}
