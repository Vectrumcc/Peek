-- v2: the hub no longer routes AI itself; CLIProxyAPI owns providers and models.
-- Prices were seeded into ai_prices by 005.
DROP TABLE ai_models;
DROP TABLE ai_providers;
