-- Credentials of private git skill remotes, sealed (never inside git_url).
ALTER TABLE skills ADD COLUMN git_auth_enc TEXT NOT NULL DEFAULT '';
