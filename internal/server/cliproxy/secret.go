package cliproxy

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/johannSo/ai-head/internal/server/crypto"
	"github.com/johannSo/ai-head/internal/server/store"
)

// Secret returns the named stored secret, generating and storing it (encrypted)
// on first use. Known names: "internal_key" (aih_key_ token) and
// "management_key" (32 random bytes, base64url). Concurrent first calls agree
// on one value: the insert is ON CONFLICT DO NOTHING followed by a re-read.
func Secret(ctx context.Context, db *store.DB, box crypto.Box, name string) (string, error) {
	get := func() (string, error) {
		var enc string
		if err := db.SQL.QueryRowContext(ctx, `SELECT value_enc FROM secrets WHERE name=?`, name).Scan(&enc); err != nil {
			return "", err
		}
		b, err := box.Open(enc)
		return string(b), err
	}
	v, err := get()
	if err == nil {
		return v, nil
	}
	if err != sql.ErrNoRows {
		return "", err
	}
	var gen string
	switch name {
	case "internal_key":
		gen = crypto.NewToken("aih_key_")
	case "management_key":
		gen = crypto.NewToken("")
	default:
		return "", fmt.Errorf("cliproxy: unknown secret %q", name)
	}
	enc, err := box.Seal([]byte(gen))
	if err != nil {
		return "", err
	}
	if _, err := db.SQL.ExecContext(ctx, `INSERT INTO secrets(name, value_enc) VALUES(?,?) ON CONFLICT(name) DO NOTHING`, name, enc); err != nil {
		return "", err
	}
	return get()
}
