package integration

import (
	"context"
	"time"
)

type MCPProject struct {
	PrincipalID string
	Server      string
	ProjectID   string
	Name        string
	ChangedAt   time.Time
}

type MCPProjects interface {
	// ChangedAt of the argument is ignored.
	SaveMCPProject(context.Context, MCPProject) error
	LoadMCPProject(ctx context.Context, principalID, server string) (MCPProject, bool, error)
	DeleteMCPProject(ctx context.Context, principalID, server string) (bool, error)
}
