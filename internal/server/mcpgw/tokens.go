// Package mcpgw hosts the MCP gateway. This file holds the gateway token
// store shared with the agent API.
package mcpgw

import (
	"context"
	"database/sql"
	"errors"

	"github.com/johannSo/ai-head/internal/protocol"
	"github.com/johannSo/ai-head/internal/server/crypto"
	"github.com/johannSo/ai-head/internal/server/deps"
	"github.com/johannSo/ai-head/internal/server/store"
)

// Token owner kinds.
const (
	OwnerDevice = "device"
	OwnerClient = "client"
)

// ErrBadToken is returned by LookupToken for an unknown token.
var ErrBadToken = errors.New("invalid gateway token")

// TokenFor returns the gateway token (aih_mcp_...) of an owner, creating it on
// first use. Clients use harness "".
func TokenFor(ctx context.Context, d *deps.Deps, ownerKind, ownerID string, harness protocol.Harness) (string, error) {
	get := func() (string, error) {
		var enc string
		err := d.DB.SQL.QueryRowContext(ctx,
			`SELECT token_enc FROM mcp_tokens WHERE owner_kind=? AND owner_id=? AND harness=?`,
			ownerKind, ownerID, string(harness)).Scan(&enc)
		if err != nil {
			return "", err
		}
		b, err := d.Box.Open(enc)
		return string(b), err
	}
	tok, err := get()
	if err == nil {
		return tok, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	tok = crypto.NewToken("aih_mcp_")
	enc, err := d.Box.Seal([]byte(tok))
	if err != nil {
		return "", err
	}
	if _, err := d.DB.SQL.ExecContext(ctx,
		`INSERT OR IGNORE INTO mcp_tokens(id, token_hash, token_enc, owner_kind, owner_id, harness) VALUES(?,?,?,?,?,?)`,
		store.NewID(), crypto.HashToken(tok), enc, ownerKind, ownerID, string(harness)); err != nil {
		return "", err
	}
	return get() // a concurrent creator may have won
}

// LookupToken resolves a gateway token to its owner.
func LookupToken(ctx context.Context, d *deps.Deps, token string) (ownerKind, ownerID string, harness protocol.Harness, err error) {
	var h string
	err = d.DB.SQL.QueryRowContext(ctx,
		`SELECT owner_kind, owner_id, harness FROM mcp_tokens WHERE token_hash=?`, crypto.HashToken(token)).
		Scan(&ownerKind, &ownerID, &h)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", "", ErrBadToken
	}
	return ownerKind, ownerID, protocol.Harness(h), err
}

// RotateToken replaces the owner's token(s) (all harnesses) with fresh ones and
// returns the new token for the given harness.
func RotateToken(ctx context.Context, d *deps.Deps, ownerKind, ownerID string, harness protocol.Harness) (string, error) {
	if _, err := d.DB.SQL.ExecContext(ctx,
		`DELETE FROM mcp_tokens WHERE owner_kind=? AND owner_id=?`, ownerKind, ownerID); err != nil {
		return "", err
	}
	return TokenFor(ctx, d, ownerKind, ownerID, harness)
}

// DeleteTokens removes all tokens of an owner.
func DeleteTokens(ctx context.Context, d *deps.Deps, ownerKind, ownerID string) error {
	_, err := d.DB.SQL.ExecContext(ctx, `DELETE FROM mcp_tokens WHERE owner_kind=? AND owner_id=?`, ownerKind, ownerID)
	return err
}
