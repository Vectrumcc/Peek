package aiproxy

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/johannSo/ai-head/internal/server/activity"
	"github.com/johannSo/ai-head/internal/server/crypto"
	"github.com/johannSo/ai-head/internal/server/deps"
	"github.com/johannSo/ai-head/internal/server/httpx"
	"github.com/johannSo/ai-head/internal/server/store"
)

// Mount registers the session-protected management API (sidecar admin, keys,
// prices, usage).
func Mount(r chi.Router, d *deps.Deps) {
	h := &api{d: d}
	r.Get("/api/ai/keys", h.listKeys)
	r.Post("/api/ai/keys", h.createKey)
	r.Delete("/api/ai/keys/{id}", h.deleteKey)

	r.Get("/api/ai/prices", h.listPrices)
	r.Put("/api/ai/prices/{model}", h.putPrice)
	r.Delete("/api/ai/prices/{model}", h.deletePrice)

	r.Get("/api/ai/usage", h.usage)

	h.mountAdmin(r)
}

type api struct{ d *deps.Deps }

func (a *api) note(ctx context.Context, subject, msg string) {
	a.d.Activity.Add(ctx, activity.KindAI, subject, msg, nil)
}

func validBaseURL(s string) bool {
	if s == "" {
		return true
	}
	u, err := url.Parse(s)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
}

// ---- keys ----

type keyJSON struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	DeviceID   string `json:"deviceId"`
	DeviceName string `json:"deviceName"`
	Prefix     string `json:"prefix"`
	CreatedAt  int64  `json:"createdAt"`
	LastUsedAt *int64 `json:"lastUsedAt"`
}

func (a *api) listKeys(w http.ResponseWriter, r *http.Request) {
	rows, err := a.d.DB.SQL.QueryContext(r.Context(),
		`SELECT k.id,k.name,k.device_id,COALESCE(d.name,''),k.key_enc,k.created_at,k.last_used_at
		 FROM ai_keys k LEFT JOIN devices d ON d.id=k.device_id ORDER BY k.created_at, k.id`)
	if err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	defer rows.Close()
	out := []keyJSON{}
	for rows.Next() {
		var k keyJSON
		var dev sql.NullString
		var last sql.NullInt64
		var enc string
		if err := rows.Scan(&k.ID, &k.Name, &dev, &k.DeviceName, &enc, &k.CreatedAt, &last); err != nil {
			httpx.Error(w, 500, err.Error())
			return
		}
		k.DeviceID = dev.String
		if last.Valid {
			k.LastUsedAt = &last.Int64
		}
		if enc != "" {
			if b, err := a.d.Box.Open(enc); err == nil {
				k.Prefix = string(b[:min(12, len(b))])
			}
		}
		out = append(out, k)
	}
	httpx.JSON(w, 200, out)
}

func (a *api) createKey(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name string `json:"name"`
	}
	if err := httpx.Decode(r, &in); err != nil {
		httpx.Error(w, 400, err.Error())
		return
	}
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" {
		httpx.Error(w, 400, "name required")
		return
	}
	key := crypto.NewToken("aih_key_")
	enc, err := a.d.Box.Seal([]byte(key))
	if err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	id, now := store.NewID(), time.Now().UnixMilli()
	if _, err := a.d.DB.SQL.ExecContext(r.Context(),
		`INSERT INTO ai_keys(id,name,key_hash,key_enc,created_at) VALUES(?,?,?,?,?)`,
		id, in.Name, crypto.HashToken(key), enc, now); err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	a.note(r.Context(), in.Name, "AI key created")
	Kick(a.d)
	httpx.JSON(w, 201, map[string]any{"id": id, "name": in.Name, "key": key, "createdAt": now})
}

func (a *api) deleteKey(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	var name string
	var dev sql.NullString
	if err := a.d.DB.SQL.QueryRowContext(r.Context(), `SELECT name,device_id FROM ai_keys WHERE id=?`, id).Scan(&name, &dev); errors.Is(err, sql.ErrNoRows) {
		httpx.Error(w, 404, "key not found")
		return
	} else if err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	if _, err := a.d.DB.SQL.ExecContext(r.Context(), `DELETE FROM ai_keys WHERE id=?`, id); err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	a.note(r.Context(), name, "AI key deleted")
	Kick(a.d)
	if dev.String != "" {
		a.d.Events.Notify(dev.String) // its harness config holds the dead key
	}
	w.WriteHeader(http.StatusNoContent)
}
