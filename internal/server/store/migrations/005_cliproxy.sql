-- v2: CLIProxyAPI sidecar. ai_providers/ai_models stay until 006_drop_v1_ai.sql.
CREATE TABLE secrets (
  name TEXT PRIMARY KEY,
  value_enc TEXT NOT NULL
);

CREATE TABLE ai_prices (
  model TEXT PRIMARY KEY,
  input_price REAL NOT NULL DEFAULT 0,
  output_price REAL NOT NULL DEFAULT 0
);

INSERT OR IGNORE INTO ai_prices(model, input_price, output_price)
  SELECT COALESCE(NULLIF(alias,''), model), input_price, output_price
  FROM ai_models ORDER BY rowid;

ALTER TABLE usage ADD COLUMN provider TEXT NOT NULL DEFAULT '';
ALTER TABLE usage ADD COLUMN cache_read_tokens INTEGER NOT NULL DEFAULT 0;
ALTER TABLE usage ADD COLUMN cache_creation_tokens INTEGER NOT NULL DEFAULT 0;
ALTER TABLE usage ADD COLUMN request_id TEXT;
ALTER TABLE usage ADD COLUMN execution_id TEXT;
CREATE UNIQUE INDEX idx_usage_execution ON usage(execution_id) WHERE execution_id IS NOT NULL;
