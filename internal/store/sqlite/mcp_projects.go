package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/vladar107/home-ai-assistant/internal/integration"
)

var _ integration.MCPProjects = (*Store)(nil)

func (s *Store) SaveMCPProject(ctx context.Context, project integration.MCPProject) error {
	if s == nil || s.db == nil {
		return fmt.Errorf("save MCP project: SQLite store is not open")
	}
	if _, err := s.db.ExecContext(
		ctx,
		`INSERT INTO mcp_suggestion_projects (principal_id, server, project_id, project_name, changed_at)
		 VALUES (?, ?, ?, ?, ?)
		 ON CONFLICT (principal_id, server) DO UPDATE
		 SET project_id = excluded.project_id,
		     project_name = excluded.project_name,
		     changed_at = excluded.changed_at`,
		project.PrincipalID,
		project.Server,
		project.ProjectID,
		project.Name,
		formatTime(s.clock()),
	); err != nil {
		return fmt.Errorf("save MCP project: %w", err)
	}
	return nil
}

func (s *Store) LoadMCPProject(ctx context.Context, principalID, server string) (integration.MCPProject, bool, error) {
	if s == nil || s.db == nil {
		return integration.MCPProject{}, false, fmt.Errorf("load MCP project: SQLite store is not open")
	}
	project := integration.MCPProject{PrincipalID: principalID, Server: server}
	var changedAt string
	err := s.db.QueryRowContext(
		ctx,
		`SELECT project_id, project_name, changed_at FROM mcp_suggestion_projects WHERE principal_id = ? AND server = ?`,
		principalID,
		server,
	).Scan(&project.ProjectID, &project.Name, &changedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return integration.MCPProject{}, false, nil
	}
	if err != nil {
		return integration.MCPProject{}, false, fmt.Errorf("load MCP project: %w", err)
	}
	if project.ChangedAt, err = time.Parse(time.RFC3339Nano, changedAt); err != nil {
		return integration.MCPProject{}, false, fmt.Errorf("parse MCP project change time: %w", err)
	}
	return project, true, nil
}

func (s *Store) DeleteMCPProject(ctx context.Context, principalID, server string) (bool, error) {
	if s == nil || s.db == nil {
		return false, fmt.Errorf("delete MCP project: SQLite store is not open")
	}
	result, err := s.db.ExecContext(ctx, `DELETE FROM mcp_suggestion_projects WHERE principal_id = ? AND server = ?`, principalID, server)
	if err != nil {
		return false, fmt.Errorf("delete MCP project: %w", err)
	}
	deleted, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("read deleted MCP project count: %w", err)
	}
	return deleted > 0, nil
}
