-- The household's dynamic client registration at an authorization server, one per issuer and
-- redirect. The registered client is public, so no secret is kept.
CREATE TABLE mcp_oauth_clients (
    issuer TEXT NOT NULL
        CHECK (length(issuer) BETWEEN 1 AND 2048),
    redirect_uri TEXT NOT NULL
        CHECK (length(redirect_uri) BETWEEN 1 AND 2048),
    client_id TEXT NOT NULL
        CHECK (length(client_id) BETWEEN 1 AND 2048),
    registered_at TEXT NOT NULL,
    PRIMARY KEY (issuer, redirect_uri)
) STRICT;
