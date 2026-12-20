package devices

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/johannSo/ai-head/internal/server/activity"
	"github.com/johannSo/ai-head/internal/server/crypto"
)

const deviceCols = `id, name, hostname, os, arch, cli_version, harnesses, profile_id, last_seen_at, last_sync_at, last_sync_ok, last_report`

type scanner interface{ Scan(...any) error }

func (s *Service) scan(row scanner) (*Device, error) {
	var d Device
	var hs string
	var profile, report sql.NullString
	var seen, syncAt, syncOK sql.NullInt64
	if err := row.Scan(&d.ID, &d.Name, &d.Hostname, &d.OS, &d.Arch, &d.CLIVersion, &hs, &profile, &seen, &syncAt, &syncOK, &report); err != nil {
		return nil, err
	}
	d.Harnesses = []string{}
	json.Unmarshal([]byte(hs), &d.Harnesses)
	if profile.Valid {
		d.ProfileID = &profile.String
	}
	if seen.Valid {
		d.LastSeenAt = &seen.Int64
	}
	if syncAt.Valid {
		d.LastSyncAt = &syncAt.Int64
	}
	if syncOK.Valid {
		b := syncOK.Int64 != 0
		d.LastSyncOK = &b
	}
	if report.Valid && json.Valid([]byte(report.String)) {
		d.LastReport = json.RawMessage(report.String)
	}
	d.Online = s.hub.Online(d.ID) ||
		(d.LastSeenAt != nil && time.Since(time.UnixMilli(*d.LastSeenAt)) < onlineWindow)
	return &d, nil
}

// Get returns one device or ErrNotFound.
func (s *Service) Get(ctx context.Context, id string) (*Device, error) {
	d, err := s.scan(s.db.SQL.QueryRowContext(ctx, `SELECT `+deviceCols+` FROM devices WHERE id=? AND revoked=0`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return d, err
}

func (s *Service) List(ctx context.Context) ([]*Device, error) {
	rows, err := s.db.SQL.QueryContext(ctx, `SELECT `+deviceCols+` FROM devices WHERE revoked=0 ORDER BY created_at, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*Device{}
	for rows.Next() {
		d, err := s.scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// Authenticate resolves a device bearer token and bumps last_seen_at at most
// once per minute.
func (s *Service) Authenticate(ctx context.Context, token string) (*Device, error) {
	d, err := s.scan(s.db.SQL.QueryRowContext(ctx,
		`SELECT `+deviceCols+` FROM devices WHERE token_hash=? AND revoked=0`, crypto.HashToken(token)))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	now := time.Now()
	if d.LastSeenAt == nil || now.Sub(time.UnixMilli(*d.LastSeenAt)) >= touchEvery {
		ms := now.UnixMilli()
		s.db.SQL.ExecContext(ctx, `UPDATE devices SET last_seen_at=? WHERE id=?`, ms, d.ID)
		d.LastSeenAt = &ms
	}
	return d, nil
}

type Patch struct {
	Name      *string `json:"name"`
	ProfileID *string `json:"profileId"`
}

// Update renames and/or reassigns the profile of a device. A profile change
// notifies the device.
func (s *Service) Update(ctx context.Context, id string, p Patch) (*Device, error) {
	cur, err := s.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	// Validate everything before writing anything.
	var name string
	if p.Name != nil {
		if name = strings.TrimSpace(*p.Name); name == "" {
			return nil, ErrNameRequired
		}
	}
	var prof any
	if p.ProfileID != nil && *p.ProfileID != "" {
		var n int
		if err := s.db.SQL.QueryRowContext(ctx, `SELECT COUNT(*) FROM profiles WHERE id=?`, *p.ProfileID).Scan(&n); err != nil {
			return nil, err
		}
		if n == 0 {
			return nil, ErrBadProfile
		}
		prof = *p.ProfileID
	}
	if p.Name != nil && name != cur.Name {
		if _, err := s.db.SQL.ExecContext(ctx, `UPDATE devices SET name=? WHERE id=?`, name, id); err != nil {
			return nil, err
		}
		s.activity.Add(ctx, activity.KindDevice, name, "Device renamed from "+cur.Name, map[string]any{"deviceId": id})
	}
	if p.ProfileID != nil {
		if _, err := s.db.SQL.ExecContext(ctx, `UPDATE devices SET profile_id=? WHERE id=?`, prof, id); err != nil {
			return nil, err
		}
		s.hub.Notify(id)
	}
	return s.Get(ctx, id)
}

// Revoke deletes the device together with its assignments, MCP tokens and AI
// keys; its bearer token stops working immediately.
func (s *Service) Revoke(ctx context.Context, id string) error {
	d, err := s.Get(ctx, id)
	if err != nil {
		return err
	}
	tx, err := s.db.SQL.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, q := range []string{
		`DELETE FROM assignments WHERE scope_kind='device' AND scope_id=?`,
		`DELETE FROM mcp_tokens WHERE owner_kind='device' AND owner_id=?`,
		`DELETE FROM ai_keys WHERE device_id=?`,
		`DELETE FROM devices WHERE id=?`,
	} {
		if _, err := tx.ExecContext(ctx, q, id); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.activity.Add(ctx, activity.KindDevice, d.Name, "Device revoked", map[string]any{"deviceId": id})
	s.hub.Notify(id) // lets open SSE streams notice the revocation and end
	return nil
}
