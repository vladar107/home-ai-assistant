package telegram

import (
	"context"

	"github.com/vladar107/home-ai-assistant/internal/project"
	"github.com/vladar107/home-ai-assistant/internal/thread"
)

const (
	projectTabIcon         = "📝"
	projectTabFallbackName = "Project"
)

type ProjectReader interface {
	Project(ctx context.Context, principalID, id string) (project.Project, bool, error)
	SetSummaryMessage(ctx context.Context, principalID, id string, messageID int64) error
	Summary(project.Project) string
}

type ProjectFeeds interface {
	SummarizeProject(ctx context.Context, principalID string, chatID int64, projectID string)
}

var _ ProjectFeeds = (*Tabs)(nil)

// A failure is logged and left to the next write.
func (s *Tabs) SummarizeProject(ctx context.Context, principalID string, chatID int64, projectID string) {
	s.summarize(ctx, thread.ObjectProject, principalID, chatID, projectID)
}

func projectKind(projects ProjectReader) objectKind {
	return objectKind{
		kind: thread.ObjectProject, icon: projectTabIcon, fallbackName: projectTabFallbackName,
		event: "telegram.project_tab", idKey: "project_id",
		load: func(ctx context.Context, principalID, id string) (tabObject, bool, error) {
			found, known, err := projects.Project(ctx, principalID, id)
			if err != nil || !known {
				return tabObject{}, known, err
			}
			return tabObject{
				ID: found.ID, Title: found.Title, SummaryMessageID: found.SummaryMessageID,
				Open: found.Open(), Summary: clipUnits(projects.Summary(found), messageLimit),
			}, true, nil
		},
		setSummary: projects.SetSummaryMessage,
	}
}

type ProjectNotifier struct {
	Chats TripChats
	// Feeds keeps the tabs; nil leaves projects without tabs.
	Feeds ProjectFeeds
}

var _ project.Tabs = ProjectNotifier{}

// A failure is logged by the resolver and leaves the next write to try again.
func (n ProjectNotifier) ProjectChanged(ctx context.Context, changed project.Project) {
	if n.Feeds == nil || n.Chats == nil {
		return
	}
	chatID, found, err := n.Chats.ResolveActiveChat(ctx, changed.PrincipalID)
	if err != nil || !found {
		return
	}
	n.Feeds.SummarizeProject(ctx, changed.PrincipalID, chatID, changed.ID)
}
