-- A device code that re-links an existing device (re-login on the same machine).
ALTER TABLE device_codes ADD COLUMN relink_device_id TEXT REFERENCES devices(id) ON DELETE SET NULL;
