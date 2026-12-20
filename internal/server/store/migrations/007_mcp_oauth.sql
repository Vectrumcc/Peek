-- v2: OAuth sign-in for remote (streamable HTTP) MCP upstreams.
-- auth: none (send nothing, even if headers are stored) | headers (v1 behaviour) | oauth.
ALTER TABLE mcp_servers ADD COLUMN auth TEXT NOT NULL DEFAULT 'headers';

-- Discovered endpoints, client registration and tokens; secrets sealed.
CREATE TABLE mcp_oauth (
  server_id TEXT PRIMARY KEY REFERENCES mcp_servers(id) ON DELETE CASCADE,
  issuer TEXT NOT NULL DEFAULT '',
  auth_endpoint TEXT,
  token_endpoint TEXT,
  revocation_endpoint TEXT,
  resource TEXT,
  client_id TEXT NOT NULL DEFAULT '',
  client_secret_enc TEXT NOT NULL DEFAULT '',
  manual_client INTEGER NOT NULL DEFAULT 0,
  redirect_uri TEXT NOT NULL DEFAULT '',
  scopes TEXT NOT NULL DEFAULT '',
  token_enc TEXT NOT NULL DEFAULT '',
  status TEXT NOT NULL DEFAULT 'disconnected',
  updated_at INTEGER NOT NULL
);

-- Sign-ins in progress: single-use state → PKCE verifier (sealed).
CREATE TABLE mcp_oauth_pending (
  state TEXT PRIMARY KEY,
  server_id TEXT NOT NULL,
  verifier_enc TEXT NOT NULL,
  redirect_uri TEXT NOT NULL,
  created_at INTEGER NOT NULL
);
