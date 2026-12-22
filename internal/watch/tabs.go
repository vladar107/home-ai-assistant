package watch

import (
	"context"
	"strings"

	"github.com/vladar107/home-ai-assistant/internal/locale"
)

type Tabs interface {
	WatchChanged(ctx context.Context, principalID, watchID string)
}

type Reader struct {
	repository Repository
}

func NewReader(repository Repository) Reader {
	return Reader{repository: repository}
}

func (r Reader) Watch(ctx context.Context, principalID, id string) (Watch, bool, error) {
	return r.repository.LoadWatch(ctx, principalID, id)
}

// Zero forgets the message.
func (r Reader) SetSummaryMessage(ctx context.Context, principalID, id string, messageID int64) error {
	return r.repository.SetWatchSummary(ctx, principalID, id, messageID)
}

// A mute for today is left out, since it ends without a write that would refresh the summary.
func Summary(watch Watch) string { return SummaryIn(locale.English, watch) }

var (
	summaryPaused    = locale.T("Paused; resume it in /jobs.", "На паузе; возобнови его в /jobs.")
	summaryTraveling = locale.T("Pauses while you travel.", "Приостанавливается, пока ты в поездке.")
)

func SummaryIn(language locale.Language, watch Watch) string {
	lines := []string{watch.LabelIn(language), watch.DescribeIn(language)}
	if !watch.Enabled {
		lines = append(lines, summaryPaused.In(language))
	}
	if watch.TravelPause {
		lines = append(lines, summaryTraveling.In(language))
	}
	return strings.Join(lines, "\n")
}

func (s *Service) changed(ctx context.Context, principalID, watchID string) {
	if s.tabs != nil {
		s.tabs.WatchChanged(ctx, principalID, watchID)
	}
}

func (s *Service) Restored(ctx context.Context, principalID string) {
	if s.tabs == nil {
		return
	}
	watches, err := s.repository.ListWatches(ctx, principalID)
	if err != nil {
		s.logger.WarnContext(ctx, "watch.restore.failed", "principal_id", principalID, "stage", "tabs", "error", err)
		return
	}
	for _, watch := range watches {
		if watch.Kind == KindAgent {
			s.changed(ctx, principalID, watch.ID)
		}
	}
}
