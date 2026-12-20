// Package aiproxy hosts the AI proxy. This file holds the per-device key
// store shared with the agent API.
package aiproxy

import (
	"context"
	"database/sql"
	"errors"
	"log"
	"time"

	"github.com/johannSo/ai-head/internal/server/crypto"
	"github.com/johannSo/ai-head/internal/server/deps"
	"github.com/johannSo/ai-head/internal/server/store"
)

// ErrBadKey is returned by LookupKey for an unknown key.
var ErrBadKey = errors.New("invalid api key")

// DeviceKey returns the device's proxy key (aih_key_...), creating the ai_keys
// row named "device:<device name>" on first use.
func DeviceKey(ctx context.Context, d *deps.Deps, deviceID string) (string, error) {
	get := func() (string, error) {
		var enc string
		err := d.DB.SQL.QueryRowContext(ctx,
			`SELECT key_enc FROM ai_keys WHERE device_id=? ORDER BY created_at, id LIMIT 1`, deviceID).Scan(&enc)
		if err != nil {
			return "", err
		}
		b, err := d.Box.Open(enc)
		return string(b), err
	}
	key, err := get()
	if err == nil {
		return key, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	var name string
	if err := d.DB.SQL.QueryRowContext(ctx, `SELECT name FROM devices WHERE id=?`, deviceID).Scan(&name); err != nil {
		return "", err
	}
	key = crypto.NewToken("aih_key_")
	enc, err := d.Box.Seal([]byte(key))
	if err != nil {
		return "", err
	}
	if _, err := d.DB.SQL.ExecContext(ctx,
		`INSERT INTO ai_keys(id, name, key_hash, key_enc, device_id, created_at) VALUES(?,?,?,?,?,?)`,
		store.NewID(), "device:"+name, crypto.HashToken(key), enc, deviceID, time.Now().UnixMilli()); err != nil {
		return "", err
	}
	// Make the sidecar accept the key before the device's first /v1 request.
	if d.AI != nil {
		sctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		if err := SyncKeys(sctx, d); err != nil {
			log.Printf("aiproxy: sync after creating key for device %s: %v", deviceID, err)
		}
	}
	return get()
}

// LookupKey resolves a proxy key to its ai_keys row id and device id ("" for
// non-device keys).
func LookupKey(ctx context.Context, d *deps.Deps, key string) (keyID, deviceID string, err error) {
	var dev sql.NullString
	err = d.DB.SQL.QueryRowContext(ctx, `SELECT id, device_id FROM ai_keys WHERE key_hash=?`, crypto.HashToken(key)).Scan(&keyID, &dev)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", ErrBadKey
	}
	return keyID, dev.String, err
}
