-- CLI info supplied when the device code is requested, shown at approval time.
ALTER TABLE device_codes ADD COLUMN hostname TEXT NOT NULL DEFAULT '';
ALTER TABLE device_codes ADD COLUMN os TEXT NOT NULL DEFAULT '';
ALTER TABLE device_codes ADD COLUMN arch TEXT NOT NULL DEFAULT '';
ALTER TABLE device_codes ADD COLUMN cli_version TEXT NOT NULL DEFAULT '';
ALTER TABLE device_codes ADD COLUMN harnesses TEXT NOT NULL DEFAULT '[]';
