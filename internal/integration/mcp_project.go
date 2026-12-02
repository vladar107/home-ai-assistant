package integration

import (
	"context"
	"time"
)

// MCPProject is the project in a principal's account on a catalog MCP server that the assistant's
// task suggestions for that principal are proposed into. ProjectID is the server's own ID for it
// and Name the name the principal knows it by.
type MCPProject struct {
	PrincipalID string
	Server      string
	ProjectID   string
	Name        string
	ChangedAt   time.Time
}

type MCPProjects interface {
	// SaveMCPProject records the principal's project for the server, replacing an earlier one,
	// stamped changed now; ChangedAt of the argument is ignored.
	SaveMCPProject(context.Context, MCPProject) error
	LoadMCPProject(ctx context.Context, principalID, server string) (MCPProject, bool, error)
	DeleteMCPProject(ctx context.Context, principalID, server string) (bool, error)
}
