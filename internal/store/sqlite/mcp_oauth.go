package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/vladar107/home-ai-assistant/internal/integration"
)

var (
	_ integration.MCPGrants  = (*Store)(nil)
	_ integration.MCPClients = (*Store)(nil)
)

const mcpGrantColumns = `principal_id, server, resource, issuer, client_id, client_auth_method, scopes, token_endpoint, revocation_endpoint,
	private_network, allowed_origins, ca_file, state, step_up_count, step_up_window_start, step_up_scopes, connected_at, refreshed_at`

func (s *Store) SaveMCPGrant(ctx context.Context, grant integration.MCPGrant) error {
	if s == nil || s.db == nil {
		return fmt.Errorf("save MCP grant: SQLite store is not open")
	}
	scopes, err := encodeStrings(grant.Scopes)
	if err != nil {
		return fmt.Errorf("encode MCP grant scopes: %w", err)
	}
	origins, err := encodeStrings(grant.AllowedOrigins)
	if err != nil {
		return fmt.Errorf("encode MCP grant origins: %w", err)
	}
	now := s.clock()
	// formatTime is fixed-width UTC, so its strings order as the times do.
	windowOpenAfter := formatTime(now.Add(-integration.MCPStepUpWindow))
	if _, err := s.db.ExecContext(
		ctx,
		`INSERT INTO mcp_oauth_grants (
		    principal_id, server, resource, issuer, client_id, client_auth_method, scopes, token_endpoint,
		    revocation_endpoint, private_network, allowed_origins, ca_file, connected_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT (principal_id, server) DO UPDATE
		 SET resource = excluded.resource,
		     issuer = excluded.issuer,
		     client_id = excluded.client_id,
		     client_auth_method = excluded.client_auth_method,
		     scopes = excluded.scopes,
		     token_endpoint = excluded.token_endpoint,
		     revocation_endpoint = excluded.revocation_endpoint,
		     private_network = excluded.private_network,
		     allowed_origins = excluded.allowed_origins,
		     ca_file = excluded.ca_file,
		     state = 'active',
		     step_up_count = CASE WHEN step_up_window_start > ? THEN step_up_count ELSE 0 END,
		     step_up_window_start = CASE WHEN step_up_window_start > ? THEN step_up_window_start END,
		     step_up_scopes = NULL,
		     connected_at = excluded.connected_at,
		     refreshed_at = NULL`,
		grant.PrincipalID,
		grant.Server,
		grant.Resource,
		grant.Issuer,
		grant.ClientID,
		grant.ClientAuthMethod,
		scopes,
		grant.TokenEndpoint,
		sql.NullString{String: grant.RevocationEndpoint, Valid: grant.RevocationEndpoint != ""},
		boolInt(grant.PrivateNetwork),
		origins,
		sql.NullString{String: grant.CAFile, Valid: grant.CAFile != ""},
		formatTime(now),
		windowOpenAfter,
		windowOpenAfter,
	); err != nil {
		return fmt.Errorf("save MCP grant: %w", err)
	}
	return nil
}

func (s *Store) LoadMCPGrant(ctx context.Context, principalID, server string) (integration.MCPGrant, bool, error) {
	if s == nil || s.db == nil {
		return integration.MCPGrant{}, false, fmt.Errorf("load MCP grant: SQLite store is not open")
	}
	grant, err := scanMCPGrant(s.db.QueryRowContext(
		ctx,
		`SELECT `+mcpGrantColumns+` FROM mcp_oauth_grants WHERE principal_id = ? AND server = ?`,
		principalID,
		server,
	))
	if errors.Is(err, sql.ErrNoRows) {
		return integration.MCPGrant{}, false, nil
	}
	if err != nil {
		return integration.MCPGrant{}, false, fmt.Errorf("load MCP grant: %w", err)
	}
	return grant, true, nil
}

func (s *Store) ListMCPGrants(ctx context.Context, principalID string) ([]integration.MCPGrant, error) {
	if s == nil || s.db == nil {
		return nil, fmt.Errorf("list MCP grants: SQLite store is not open")
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+mcpGrantColumns+` FROM mcp_oauth_grants WHERE principal_id = ? ORDER BY server`, principalID)
	if err != nil {
		return nil, fmt.Errorf("list MCP grants: %w", err)
	}
	defer rows.Close()
	var grants []integration.MCPGrant
	for rows.Next() {
		grant, err := scanMCPGrant(rows)
		if err != nil {
			return nil, fmt.Errorf("list MCP grants: %w", err)
		}
		grants = append(grants, grant)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list MCP grants: %w", err)
	}
	return grants, nil
}

func (s *Store) DeleteMCPGrant(ctx context.Context, principalID, server string) (bool, error) {
	if s == nil || s.db == nil {
		return false, fmt.Errorf("delete MCP grant: SQLite store is not open")
	}
	result, err := s.db.ExecContext(ctx, `DELETE FROM mcp_oauth_grants WHERE principal_id = ? AND server = ?`, principalID, server)
	if err != nil {
		return false, fmt.Errorf("delete MCP grant: %w", err)
	}
	deleted, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("read deleted MCP grant count: %w", err)
	}
	return deleted > 0, nil
}

func (s *Store) SetMCPGrantState(ctx context.Context, principalID, server string, state integration.MCPGrantState) (bool, error) {
	if s == nil || s.db == nil {
		return false, fmt.Errorf("set MCP grant state: SQLite store is not open")
	}
	result, err := s.db.ExecContext(
		ctx,
		`UPDATE mcp_oauth_grants SET state = ? WHERE principal_id = ? AND server = ?`,
		string(state),
		principalID,
		server,
	)
	if err != nil {
		return false, fmt.Errorf("set MCP grant state: %w", err)
	}
	return affectedOne(result, "MCP grant state")
}

func (s *Store) RecordMCPGrantRefresh(ctx context.Context, principalID, server string, scopes []string, at time.Time) (bool, error) {
	if s == nil || s.db == nil {
		return false, fmt.Errorf("record MCP grant refresh: SQLite store is not open")
	}
	encoded, err := encodeStrings(scopes)
	if err != nil {
		return false, fmt.Errorf("encode MCP grant scopes: %w", err)
	}
	result, err := s.db.ExecContext(
		ctx,
		`UPDATE mcp_oauth_grants SET scopes = ?, refreshed_at = ? WHERE principal_id = ? AND server = ?`,
		encoded,
		formatTime(at),
		principalID,
		server,
	)
	if err != nil {
		return false, fmt.Errorf("record MCP grant refresh: %w", err)
	}
	return affectedOne(result, "MCP grant refresh")
}

func (s *Store) SetMCPGrantStepUp(ctx context.Context, principalID, server string, state integration.MCPGrantState, stepUps int, windowStart time.Time, stepUpScopes []string) (bool, error) {
	if s == nil || s.db == nil {
		return false, fmt.Errorf("set MCP grant step-up: SQLite store is not open")
	}
	var scopes sql.NullString
	if stepUpScopes != nil {
		encoded, err := encodeStrings(stepUpScopes)
		if err != nil {
			return false, fmt.Errorf("encode MCP grant step-up scopes: %w", err)
		}
		scopes = sql.NullString{String: encoded, Valid: true}
	}
	result, err := s.db.ExecContext(
		ctx,
		`UPDATE mcp_oauth_grants SET state = ?, step_up_count = ?, step_up_window_start = ?, step_up_scopes = ?
		 WHERE principal_id = ? AND server = ?`,
		string(state),
		stepUps,
		nullableTime(windowStart),
		scopes,
		principalID,
		server,
	)
	if err != nil {
		return false, fmt.Errorf("set MCP grant step-up: %w", err)
	}
	return affectedOne(result, "MCP grant step-up")
}

func scanMCPGrant(row rowScanner) (integration.MCPGrant, error) {
	var grant integration.MCPGrant
	var scopes, origins, state, connectedAt string
	var revocation, caFile, windowStart, stepUpScopes, refreshedAt sql.NullString
	var privateNetwork int
	if err := row.Scan(
		&grant.PrincipalID, &grant.Server, &grant.Resource, &grant.Issuer, &grant.ClientID, &grant.ClientAuthMethod, &scopes, &grant.TokenEndpoint,
		&revocation, &privateNetwork, &origins, &caFile, &state, &grant.StepUps, &windowStart, &stepUpScopes, &connectedAt, &refreshedAt,
	); err != nil {
		return integration.MCPGrant{}, err
	}
	grant.RevocationEndpoint = revocation.String
	grant.PrivateNetwork = privateNetwork == 1
	grant.CAFile = caFile.String
	grant.State = integration.MCPGrantState(state)
	if err := json.Unmarshal([]byte(scopes), &grant.Scopes); err != nil {
		return integration.MCPGrant{}, fmt.Errorf("decode MCP grant scopes: %w", err)
	}
	if err := json.Unmarshal([]byte(origins), &grant.AllowedOrigins); err != nil {
		return integration.MCPGrant{}, fmt.Errorf("decode MCP grant origins: %w", err)
	}
	if stepUpScopes.Valid {
		if err := json.Unmarshal([]byte(stepUpScopes.String), &grant.StepUpScopes); err != nil {
			return integration.MCPGrant{}, fmt.Errorf("decode MCP grant step-up scopes: %w", err)
		}
	}
	var err error
	if grant.ConnectedAt, err = time.Parse(time.RFC3339Nano, connectedAt); err != nil {
		return integration.MCPGrant{}, fmt.Errorf("parse MCP grant connect time: %w", err)
	}
	for _, field := range []struct {
		target *time.Time
		value  sql.NullString
	}{{&grant.StepUpWindowStart, windowStart}, {&grant.RefreshedAt, refreshedAt}} {
		if !field.value.Valid {
			continue
		}
		if *field.target, err = time.Parse(time.RFC3339Nano, field.value.String); err != nil {
			return integration.MCPGrant{}, fmt.Errorf("parse MCP grant time: %w", err)
		}
	}
	return grant, nil
}

func encodeStrings(values []string) (string, error) {
	if values == nil {
		values = []string{}
	}
	encoded, err := json.Marshal(values)
	if err != nil {
		return "", err
	}
	return string(encoded), nil
}

func (s *Store) SaveMCPClient(ctx context.Context, client integration.MCPClient) error {
	if s == nil || s.db == nil {
		return fmt.Errorf("save MCP client: SQLite store is not open")
	}
	if _, err := s.db.ExecContext(
		ctx,
		`INSERT INTO mcp_oauth_clients (issuer, redirect_uri, client_id, registered_at) VALUES (?, ?, ?, ?)
		 ON CONFLICT (issuer, redirect_uri) DO UPDATE
		 SET client_id = excluded.client_id,
		     registered_at = excluded.registered_at`,
		client.Issuer,
		client.RedirectURI,
		client.ClientID,
		formatTime(s.clock()),
	); err != nil {
		return fmt.Errorf("save MCP client: %w", err)
	}
	return nil
}

func (s *Store) LoadMCPClient(ctx context.Context, issuer, redirectURI string) (integration.MCPClient, bool, error) {
	if s == nil || s.db == nil {
		return integration.MCPClient{}, false, fmt.Errorf("load MCP client: SQLite store is not open")
	}
	client := integration.MCPClient{Issuer: issuer, RedirectURI: redirectURI}
	var registeredAt string
	err := s.db.QueryRowContext(
		ctx,
		`SELECT client_id, registered_at FROM mcp_oauth_clients WHERE issuer = ? AND redirect_uri = ?`,
		issuer,
		redirectURI,
	).Scan(&client.ClientID, &registeredAt)
	if errors.Is(err, sql.ErrNoRows) {
		return integration.MCPClient{}, false, nil
	}
	if err != nil {
		return integration.MCPClient{}, false, fmt.Errorf("load MCP client: %w", err)
	}
	if client.RegisteredAt, err = time.Parse(time.RFC3339Nano, registeredAt); err != nil {
		return integration.MCPClient{}, false, fmt.Errorf("parse MCP client registration time: %w", err)
	}
	return client, true, nil
}

func (s *Store) DeleteMCPClient(ctx context.Context, issuer, redirectURI, clientID string) (bool, error) {
	if s == nil || s.db == nil {
		return false, fmt.Errorf("delete MCP client: SQLite store is not open")
	}
	result, err := s.db.ExecContext(
		ctx,
		`DELETE FROM mcp_oauth_clients WHERE issuer = ? AND redirect_uri = ? AND client_id = ?`,
		issuer,
		redirectURI,
		clientID,
	)
	if err != nil {
		return false, fmt.Errorf("delete MCP client: %w", err)
	}
	deleted, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("read deleted MCP client count: %w", err)
	}
	return deleted > 0, nil
}
