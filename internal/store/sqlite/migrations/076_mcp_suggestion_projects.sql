-- The project in each principal's account on a catalog MCP server that the assistant's task
-- suggestions for that principal are proposed into: the server's own ID for it and the name the
-- principal knows it by. It is cleared when the principal disconnects the server.
CREATE TABLE mcp_suggestion_projects (
    principal_id TEXT NOT NULL,
    server TEXT NOT NULL
        CHECK (length(server) BETWEEN 1 AND 16 AND server NOT GLOB '*[^a-z0-9]*'),
    project_id TEXT NOT NULL
        CHECK (length(project_id) BETWEEN 1 AND 256),
    project_name TEXT NOT NULL
        CHECK (length(project_name) BETWEEN 1 AND 200),
    changed_at TEXT NOT NULL,
    PRIMARY KEY (principal_id, server),
    FOREIGN KEY (principal_id) REFERENCES principals (id)
        ON UPDATE CASCADE ON DELETE CASCADE
) STRICT;
