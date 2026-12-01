-- The non-secret part of a principal's OAuth grant for one MCP server; its tokens live in the
-- principal's credential file. The grant is bound to the resource and issuer discovery found at
-- Connect, and refresh and revocation use the endpoints recorded here without discovering again.
-- private_network, allowed_origins and ca_file are the outbound allowance and the extra roots
-- recorded at Connect, so a stale or orphan grant is revoked on the terms it was granted under.
-- client_auth_method is how the client authenticated at Connect, used again for refresh and
-- revocation. step_up_scopes are the scopes the next reconnect asks for after a request for more
-- access. scopes, allowed_origins and step_up_scopes are JSON arrays of strings.
CREATE TABLE mcp_oauth_grants (
    principal_id TEXT NOT NULL,
    server TEXT NOT NULL
        CHECK (length(server) BETWEEN 1 AND 16 AND server NOT GLOB '*[^a-z0-9]*'),
    resource TEXT NOT NULL
        CHECK (length(resource) BETWEEN 1 AND 2048),
    issuer TEXT NOT NULL
        CHECK (length(issuer) BETWEEN 1 AND 2048),
    client_id TEXT NOT NULL
        CHECK (length(client_id) BETWEEN 1 AND 2048),
    client_auth_method TEXT NOT NULL
        CHECK (client_auth_method IN ('none', 'client_secret_basic', 'client_secret_post')),
    scopes TEXT NOT NULL
        CHECK (length(scopes) <= 4096 AND json_valid(scopes) AND json_type(scopes) = 'array'),
    token_endpoint TEXT NOT NULL
        CHECK (length(token_endpoint) BETWEEN 1 AND 2048),
    revocation_endpoint TEXT
        CHECK (revocation_endpoint IS NULL OR length(revocation_endpoint) BETWEEN 1 AND 2048),
    private_network INTEGER NOT NULL
        CHECK (private_network IN (0, 1)),
    allowed_origins TEXT NOT NULL
        CHECK (length(allowed_origins) <= 4096 AND json_valid(allowed_origins) AND json_type(allowed_origins) = 'array'),
    ca_file TEXT
        CHECK (ca_file IS NULL OR length(ca_file) BETWEEN 1 AND 4096),
    state TEXT NOT NULL DEFAULT 'active'
        CHECK (state IN ('active', 'needs_more_access', 'refused', 'reconnect')),
    step_up_count INTEGER NOT NULL DEFAULT 0
        CHECK (step_up_count >= 0),
    step_up_window_start TEXT,
    step_up_scopes TEXT
        CHECK (step_up_scopes IS NULL OR (length(step_up_scopes) <= 4096 AND json_valid(step_up_scopes) AND json_type(step_up_scopes) = 'array')),
    connected_at TEXT NOT NULL,
    refreshed_at TEXT,
    PRIMARY KEY (principal_id, server),
    FOREIGN KEY (principal_id) REFERENCES principals (id)
        ON UPDATE CASCADE ON DELETE CASCADE
) STRICT;
