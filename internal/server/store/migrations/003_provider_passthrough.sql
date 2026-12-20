-- Providers that accept model names not listed as models/aliases.
ALTER TABLE ai_providers ADD COLUMN passthrough INTEGER NOT NULL DEFAULT 0;
