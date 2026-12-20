package mcpgw

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"golang.org/x/oauth2"

	"github.com/johannSo/ai-head/internal/server/deps"
)

// Authentication modes of remote HTTP servers (mcp_servers.auth).
const (
	AuthNone    = "none"    // send nothing, even if headers are stored
	AuthHeaders = "headers" // send the stored headers (v1 behaviour)
	AuthOAuth   = "oauth"   // bearer token from the OAuth sign-in
)

// OAuth connection states (mcp_oauth.status).
const (
	OAuthDisconnected = "disconnected"
	OAuthConnected    = "connected"
	OAuthNeedsReauth  = "needs_reauth"
)

// oauthState is a decrypted mcp_oauth row. A server without a row has the
// zero state (status disconnected).
type oauthState struct {
	ServerID                                                string
	Issuer, AuthEndpoint, TokenEndpoint, RevocationEndpoint string
	Resource, ClientID, ClientSecret, RedirectURI, Scopes   string
	ManualClient                                            bool
	Token                                                   *oauth2.Token // nil when not signed in
	TokenEnc                                                string        // token_enc as stored (compare-and-swap key)
	Status                                                  string
}

// config is the oauth2 client config of the stored client and endpoints.
func (st *oauthState) config() *oauth2.Config {
	style := oauth2.AuthStyleInParams // public client: client_id in the form
	if st.ClientSecret != "" {
		style = oauth2.AuthStyleAutoDetect
	}
	return &oauth2.Config{
		ClientID:     st.ClientID,
		ClientSecret: st.ClientSecret,
		Endpoint:     oauth2.Endpoint{AuthURL: st.AuthEndpoint, TokenURL: st.TokenEndpoint, AuthStyle: style},
		RedirectURL:  st.RedirectURI,
	}
}

// status is the effective connection state (no token → disconnected).
func (st *oauthState) status() string {
	if st.Token == nil {
		return OAuthDisconnected
	}
	if st.Status == OAuthNeedsReauth {
		return OAuthNeedsReauth
	}
	return OAuthConnected
}

func loadOAuth(ctx context.Context, d *deps.Deps, id string) (*oauthState, error) {
	st := &oauthState{ServerID: id, Status: OAuthDisconnected}
	var secretEnc string
	err := d.DB.SQL.QueryRowContext(ctx, `SELECT issuer, COALESCE(auth_endpoint,''), COALESCE(token_endpoint,''),
 COALESCE(revocation_endpoint,''), COALESCE(resource,''), client_id, client_secret_enc, manual_client, redirect_uri,
 scopes, token_enc, status FROM mcp_oauth WHERE server_id=?`, id).Scan(&st.Issuer, &st.AuthEndpoint,
		&st.TokenEndpoint, &st.RevocationEndpoint, &st.Resource, &st.ClientID, &secretEnc, &st.ManualClient,
		&st.RedirectURI, &st.Scopes, &st.TokenEnc, &st.Status)
	if errors.Is(err, sql.ErrNoRows) {
		return st, nil
	} else if err != nil {
		return nil, err
	}
	if secretEnc != "" {
		b, err := d.Box.Open(secretEnc)
		if err != nil {
			return nil, err
		}
		st.ClientSecret = string(b)
	}
	if st.TokenEnc != "" {
		var tok oauth2.Token
		if err := d.Box.OpenJSON(st.TokenEnc, &tok); err != nil {
			return nil, err
		}
		st.Token = &tok
	}
	return st, nil
}

type execer interface {
	ExecContext(ctx context.Context, q string, args ...any) (sql.Result, error)
}

// saveOAuthConfig upserts everything but the token and status, which only
// the sign-in, refresh and disconnect paths write.
func saveOAuthConfig(ctx context.Context, d *deps.Deps, ex execer, st *oauthState) error {
	secretEnc := ""
	if st.ClientSecret != "" {
		var err error
		if secretEnc, err = d.Box.Seal([]byte(st.ClientSecret)); err != nil {
			return err
		}
	}
	_, err := ex.ExecContext(ctx, `INSERT INTO mcp_oauth(server_id, issuer, auth_endpoint, token_endpoint,
 revocation_endpoint, resource, client_id, client_secret_enc, manual_client, redirect_uri, scopes, updated_at)
 VALUES(?,?,?,?,?,?,?,?,?,?,?,?)
 ON CONFLICT(server_id) DO UPDATE SET issuer=excluded.issuer, auth_endpoint=excluded.auth_endpoint,
 token_endpoint=excluded.token_endpoint, revocation_endpoint=excluded.revocation_endpoint,
 resource=excluded.resource, client_id=excluded.client_id, client_secret_enc=excluded.client_secret_enc,
 manual_client=excluded.manual_client, redirect_uri=excluded.redirect_uri, scopes=excluded.scopes,
 updated_at=excluded.updated_at`,
		st.ServerID, st.Issuer, st.AuthEndpoint, st.TokenEndpoint, st.RevocationEndpoint, st.Resource, st.ClientID,
		secretEnc, st.ManualClient, st.RedirectURI, st.Scopes, time.Now().UnixMilli())
	return err
}

// storeToken replaces the token (nil clears it) and sets status. The row
// must exist.
func storeToken(ctx context.Context, d *deps.Deps, ex execer, id string, tok *oauth2.Token, status string) error {
	enc := ""
	if tok != nil {
		var err error
		if enc, err = d.Box.SealJSON(tok); err != nil {
			return err
		}
	}
	_, err := ex.ExecContext(ctx, `UPDATE mcp_oauth SET token_enc=?, status=?, updated_at=? WHERE server_id=?`,
		enc, status, time.Now().UnixMilli(), id)
	return err
}

// swapToken writes a refreshed token only if the stored one is still oldEnc
// (a new sign-in or disconnect meanwhile wins). It returns the new
// ciphertext and whether it was written.
func swapToken(ctx context.Context, d *deps.Deps, id, oldEnc string, tok *oauth2.Token) (string, bool, error) {
	enc, err := d.Box.SealJSON(tok)
	if err != nil {
		return "", false, err
	}
	res, err := d.DB.SQL.ExecContext(ctx, `UPDATE mcp_oauth SET token_enc=?, updated_at=? WHERE server_id=? AND token_enc=?`,
		enc, time.Now().UnixMilli(), id, oldEnc)
	if err != nil {
		return "", false, err
	}
	n, _ := res.RowsAffected()
	return enc, n == 1, nil
}

// markNeedsReauth flags the stored token as unusable, unless it has been
// replaced since (enc is the ciphertext the caller was using).
func markNeedsReauth(ctx context.Context, d *deps.Deps, id, enc string) {
	d.DB.SQL.ExecContext(ctx, `UPDATE mcp_oauth SET status=?, updated_at=? WHERE server_id=? AND token_enc=? AND token_enc!=''`,
		OAuthNeedsReauth, time.Now().UnixMilli(), id, enc)
}

// PendingTTL is how long a started sign-in can be completed.
var PendingTTL = 10 * time.Minute

type pendingSignIn struct {
	ServerID, Verifier, RedirectURI string
	ReturnTo                        string // hub base URL the browser goes back to; "" = same origin
	CreatedAt                       time.Time
}

func insertPending(ctx context.Context, d *deps.Deps, state string, p pendingSignIn) error {
	enc, err := d.Box.Seal([]byte(p.Verifier))
	if err != nil {
		return err
	}
	// Drop abandoned sign-ins while we are here.
	d.DB.SQL.ExecContext(ctx, `DELETE FROM mcp_oauth_pending WHERE created_at<?`, time.Now().Add(-PendingTTL).UnixMilli())
	_, err = d.DB.SQL.ExecContext(ctx, `INSERT INTO mcp_oauth_pending(state, server_id, verifier_enc, redirect_uri,
 return_to, created_at) VALUES(?,?,?,?,?,?)`, state, p.ServerID, enc, p.RedirectURI, p.ReturnTo, p.CreatedAt.UnixMilli())
	return err
}

// takePending deletes and returns the sign-in for state (single use); nil if
// there is none.
func takePending(ctx context.Context, d *deps.Deps, state string) (*pendingSignIn, error) {
	if state == "" {
		return nil, nil
	}
	var p pendingSignIn
	var enc string
	var created int64
	err := d.DB.SQL.QueryRowContext(ctx, `DELETE FROM mcp_oauth_pending WHERE state=?
 RETURNING server_id, verifier_enc, redirect_uri, return_to, created_at`, state).Scan(&p.ServerID, &enc, &p.RedirectURI,
		&p.ReturnTo, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	b, err := d.Box.Open(enc)
	if err != nil {
		return nil, err
	}
	p.Verifier, p.CreatedAt = string(b), time.UnixMilli(created)
	return &p, nil
}
