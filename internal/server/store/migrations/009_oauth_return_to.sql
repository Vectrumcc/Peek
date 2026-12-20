-- Where the browser goes after an MCP OAuth sign-in: the hub address the
-- sign-in started from, which differs from the redirect URI when that is a
-- loopback address (plain-http LAN hubs).
ALTER TABLE mcp_oauth_pending ADD COLUMN return_to TEXT NOT NULL DEFAULT '';
