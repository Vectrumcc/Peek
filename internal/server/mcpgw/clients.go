package mcpgw

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"

	"github.com/johannSo/ai-head/internal/server/activity"
	"github.com/johannSo/ai-head/internal/server/crypto"
	"github.com/johannSo/ai-head/internal/server/deps"
	"github.com/johannSo/ai-head/internal/server/httpx"
	"github.com/johannSo/ai-head/internal/server/store"
)

// ClientServer is one MCP server a client may use.
type ClientServer struct {
	MCPID         string   `json:"mcpId"`
	Name          string   `json:"name"`
	DisabledTools []string `json:"disabledTools"`
}

// ClientJSON is the API representation of a manual gateway client.
type ClientJSON struct {
	ID         string         `json:"id"`
	Name       string         `json:"name"`
	CreatedAt  int64          `json:"createdAt"`
	LastUsedAt *int64         `json:"lastUsedAt"`
	Servers    []ClientServer `json:"servers"`
	URL        string         `json:"url"`
}

type clientHandler struct {
	d  *deps.Deps
	gw *Gateway
}

// MountClients registers the manual client routes; mount behind
// RequireSession + CSRF.
func MountClients(r chi.Router, d *deps.Deps, gw *Gateway) {
	h := clientHandler{d: d, gw: gw}
	r.Get("/api/clients", h.list)
	r.Post("/api/clients", h.create)
	r.Get("/api/clients/{id}", h.get)
	r.Patch("/api/clients/{id}", h.patch)
	r.Delete("/api/clients/{id}", h.delete)
	r.Put("/api/clients/{id}/access", h.putAccess)
	r.Post("/api/clients/{id}/rotate", h.rotate)
	r.Get("/api/clients/{id}/snippets", h.snippets)
}

var errClientNotFound = errors.New("client not found")

// accessError is a user-facing problem with an access list.
type accessError string

func (e accessError) Error() string { return string(e) }

func (h clientHandler) fail(w http.ResponseWriter, err error) {
	var ae accessError
	switch {
	case errors.Is(err, errClientNotFound):
		httpx.Error(w, 404, "not found")
	case errors.As(err, &ae):
		httpx.Error(w, 400, ae.Error())
	default:
		httpx.Error(w, 500, "internal error")
	}
}

func gatewayURL(d *deps.Deps, r *http.Request) string { return d.PublicURL(r) + "/mcp" }

func (h clientHandler) load(ctx context.Context, r *http.Request, id string) (*ClientJSON, error) {
	c := &ClientJSON{ID: id, Servers: []ClientServer{}, URL: gatewayURL(h.d, r)}
	var last sql.NullInt64
	err := h.d.DB.SQL.QueryRowContext(ctx, `SELECT name, created_at, last_used_at FROM clients WHERE id=?`, id).
		Scan(&c.Name, &c.CreatedAt, &last)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errClientNotFound
	} else if err != nil {
		return nil, err
	}
	if last.Valid {
		c.LastUsedAt = &last.Int64
	}
	rows, err := h.d.DB.SQL.QueryContext(ctx, `SELECT cm.mcp_id, s.name, cm.disabled_tools FROM client_mcp cm
 JOIN mcp_servers s ON s.id=cm.mcp_id WHERE cm.client_id=? ORDER BY s.name`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var s ClientServer
		var dis string
		if err := rows.Scan(&s.MCPID, &s.Name, &dis); err != nil {
			return nil, err
		}
		if s.DisabledTools, err = parseToolList(dis); err != nil {
			log.Printf("clients: %s: unreadable disabled_tools for %s: %v", id, s.Name, err)
		}
		if s.DisabledTools == nil {
			s.DisabledTools = []string{}
		}
		c.Servers = append(c.Servers, s)
	}
	return c, rows.Err()
}

func (h clientHandler) list(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	rows, err := h.d.DB.SQL.QueryContext(ctx, `SELECT id FROM clients ORDER BY created_at, id`)
	if err != nil {
		h.fail(w, err)
		return
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			h.fail(w, err)
			return
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		h.fail(w, err)
		return
	}
	out := []*ClientJSON{}
	for _, id := range ids {
		c, err := h.load(ctx, r, id)
		if errors.Is(err, errClientNotFound) {
			continue // deleted meanwhile
		} else if err != nil {
			h.fail(w, err)
			return
		}
		out = append(out, c)
	}
	httpx.JSON(w, 200, out)
}

func (h clientHandler) get(w http.ResponseWriter, r *http.Request) {
	c, err := h.load(r.Context(), r, chi.URLParam(r, "id"))
	if err != nil {
		h.fail(w, err)
		return
	}
	httpx.JSON(w, 200, c)
}

// checkName returns the trimmed client name or a user-facing problem.
func checkClientName(name string) (string, string) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", "name is required"
	}
	if utf8.RuneCountInString(name) > 100 {
		return "", "name is too long (max 100 characters)"
	}
	return name, ""
}

type accessBody struct {
	MCPID         string   `json:"mcpId"`
	DisabledTools []string `json:"disabledTools"`
}

// writeAccess replaces the client's access list inside tx.
func writeAccess(ctx context.Context, tx *sql.Tx, clientID string, servers []accessBody) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM client_mcp WHERE client_id=?`, clientID); err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, s := range servers {
		if s.MCPID == "" {
			return accessError("mcpId is required")
		}
		if seen[s.MCPID] {
			return accessError("duplicate mcpId " + s.MCPID)
		}
		seen[s.MCPID] = true
		var name, mode string
		err := tx.QueryRowContext(ctx, `SELECT name, mode FROM mcp_servers WHERE id=?`, s.MCPID).Scan(&name, &mode)
		if errors.Is(err, sql.ErrNoRows) {
			return accessError("unknown MCP server " + s.MCPID)
		} else if err != nil {
			return err
		}
		if mode != ModeRemote {
			return accessError(name + " runs locally on devices and cannot be served through the gateway")
		}
		dis := []string{}
		for _, t := range s.DisabledTools {
			if t = strings.TrimSpace(t); t != "" {
				dis = append(dis, t)
			}
		}
		sort.Strings(dis)
		raw, _ := json.Marshal(slices.Compact(dis))
		if _, err := tx.ExecContext(ctx, `INSERT INTO client_mcp(client_id, mcp_id, disabled_tools) VALUES(?,?,?)`,
			clientID, s.MCPID, string(raw)); err != nil {
			return err
		}
	}
	return nil
}

func (h clientHandler) create(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var b struct {
		Name    string       `json:"name"`
		Servers []accessBody `json:"servers"`
	}
	if err := httpx.Decode(r, &b); err != nil {
		httpx.Error(w, 400, "invalid request body")
		return
	}
	name, msg := checkClientName(b.Name)
	if msg != "" {
		httpx.Error(w, 400, msg)
		return
	}
	id, tok := store.NewID(), crypto.NewToken(ClientTokenPrefix)
	tx, err := h.d.DB.SQL.BeginTx(ctx, nil)
	if err != nil {
		h.fail(w, err)
		return
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `INSERT INTO clients(id, name, token_hash, created_at) VALUES(?,?,?,?)`,
		id, name, crypto.HashToken(tok), time.Now().UnixMilli()); err != nil {
		h.fail(w, err)
		return
	}
	if err := writeAccess(ctx, tx, id, b.Servers); err != nil {
		h.fail(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		h.fail(w, err)
		return
	}
	h.d.Activity.Add(ctx, activity.KindClient, name, "Client created", map[string]any{"clientId": id})
	c, err := h.load(ctx, r, id)
	if err != nil {
		h.fail(w, err)
		return
	}
	httpx.JSON(w, 201, struct {
		*ClientJSON
		Token string `json:"token"`
	}{c, tok})
}

func (h clientHandler) patch(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id := chi.URLParam(r, "id")
	var b struct {
		Name *string `json:"name"`
	}
	if err := httpx.Decode(r, &b); err != nil {
		httpx.Error(w, 400, "invalid request body")
		return
	}
	if b.Name != nil {
		name, msg := checkClientName(*b.Name)
		if msg != "" {
			httpx.Error(w, 400, msg)
			return
		}
		res, err := h.d.DB.SQL.ExecContext(ctx, `UPDATE clients SET name=? WHERE id=?`, name, id)
		if err != nil {
			h.fail(w, err)
			return
		}
		if n, _ := res.RowsAffected(); n == 0 {
			h.fail(w, errClientNotFound)
			return
		}
		h.gw.ClientChanged(id) // activity owner label
		h.d.Activity.Add(ctx, activity.KindClient, name, "Client renamed", map[string]any{"clientId": id})
	}
	c, err := h.load(ctx, r, id)
	if err != nil {
		h.fail(w, err)
		return
	}
	httpx.JSON(w, 200, c)
}

func (h clientHandler) putAccess(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id := chi.URLParam(r, "id")
	var b struct {
		Servers []accessBody `json:"servers"`
	}
	if err := httpx.Decode(r, &b); err != nil {
		httpx.Error(w, 400, "invalid request body")
		return
	}
	tx, err := h.d.DB.SQL.BeginTx(ctx, nil)
	if err != nil {
		h.fail(w, err)
		return
	}
	defer tx.Rollback()
	var name string
	err = tx.QueryRowContext(ctx, `SELECT name FROM clients WHERE id=?`, id).Scan(&name)
	if errors.Is(err, sql.ErrNoRows) {
		err = errClientNotFound
	}
	if err != nil {
		h.fail(w, err)
		return
	}
	if err := writeAccess(ctx, tx, id, b.Servers); err != nil {
		h.fail(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		h.fail(w, err)
		return
	}
	h.gw.ClientChanged(id)
	h.d.Activity.Add(ctx, activity.KindClient, name, "Client access updated",
		map[string]any{"clientId": id, "servers": len(b.Servers)})
	c, err := h.load(ctx, r, id)
	if err != nil {
		h.fail(w, err)
		return
	}
	httpx.JSON(w, 200, c)
}

func (h clientHandler) rotate(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id := chi.URLParam(r, "id")
	tok := crypto.NewToken(ClientTokenPrefix)
	tx, err := h.d.DB.SQL.BeginTx(ctx, nil)
	if err != nil {
		h.fail(w, err)
		return
	}
	defer tx.Rollback()
	var name string
	err = tx.QueryRowContext(ctx, `SELECT name FROM clients WHERE id=?`, id).Scan(&name)
	if errors.Is(err, sql.ErrNoRows) {
		err = errClientNotFound
	}
	if err != nil {
		h.fail(w, err)
		return
	}
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{`UPDATE clients SET token_hash=? WHERE id=?`, []any{crypto.HashToken(tok), id}},
		{`DELETE FROM mcp_tokens WHERE owner_kind=? AND owner_id=?`, []any{OwnerClient, id}},
	} {
		if _, err := tx.ExecContext(ctx, q.sql, q.args...); err != nil {
			h.fail(w, err)
			return
		}
	}
	if err := tx.Commit(); err != nil {
		h.fail(w, err)
		return
	}
	h.gw.EndClientSessions(id)
	h.d.Activity.Add(ctx, activity.KindClient, name, "Client token rotated", map[string]any{"clientId": id})
	httpx.JSON(w, 200, map[string]string{"token": tok})
}

func (h clientHandler) delete(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id := chi.URLParam(r, "id")
	tx, err := h.d.DB.SQL.BeginTx(ctx, nil)
	if err != nil {
		h.fail(w, err)
		return
	}
	defer tx.Rollback()
	var name string
	err = tx.QueryRowContext(ctx, `SELECT name FROM clients WHERE id=?`, id).Scan(&name)
	if errors.Is(err, sql.ErrNoRows) {
		err = errClientNotFound
	}
	if err != nil {
		h.fail(w, err)
		return
	}
	for _, q := range []string{
		`DELETE FROM client_mcp WHERE client_id=?`,
		`DELETE FROM mcp_tokens WHERE owner_kind='client' AND owner_id=?`,
		`DELETE FROM clients WHERE id=?`,
	} {
		if _, err := tx.ExecContext(ctx, q, id); err != nil {
			h.fail(w, err)
			return
		}
	}
	if err := tx.Commit(); err != nil {
		h.fail(w, err)
		return
	}
	h.gw.ClientChanged(id) // the rebuild finds the client gone and drops the view
	h.d.Activity.Add(ctx, activity.KindClient, name, "Client deleted", map[string]any{"clientId": id})
	w.WriteHeader(204)
}

func (h clientHandler) snippets(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id := chi.URLParam(r, "id")
	var name string
	err := h.d.DB.SQL.QueryRowContext(ctx, `SELECT name FROM clients WHERE id=?`, id).Scan(&name)
	if errors.Is(err, sql.ErrNoRows) {
		err = errClientNotFound
	}
	if err != nil {
		h.fail(w, err)
		return
	}
	// Always the placeholder: the web substitutes the token client-side so it
	// never travels in a URL.
	url := gatewayURL(h.d, r)
	httpx.JSON(w, 200, map[string]any{"url": url, "snippets": Snippets(SnippetEntryName(name), url, TokenPlaceholder)})
}
