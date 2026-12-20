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

// Masked replaces provider API keys in responses; sending it back in a PATCH
// keeps the stored value.
const Masked = "••••"

// Provider kinds.
const (
	KindOpenAI    = "openai"
	KindAnthropic = "anthropic"
)

// Mount registers the session-protected management API (providers, models,
// keys, usage).
func Mount(r chi.Router, d *deps.Deps) {
	h := &api{d: d}
	r.Get("/api/ai/providers", h.listProviders)
	r.Post("/api/ai/providers", h.createProvider)
	r.Patch("/api/ai/providers/{id}", h.patchProvider)
	r.Delete("/api/ai/providers/{id}", h.deleteProvider)

	r.Get("/api/ai/models", h.listModels)
	r.Post("/api/ai/models", h.createModel)
	r.Patch("/api/ai/models/{id}", h.patchModel)
	r.Delete("/api/ai/models/{id}", h.deleteModel)

	r.Get("/api/ai/keys", h.listKeys)
	r.Post("/api/ai/keys", h.createKey)
	r.Delete("/api/ai/keys/{id}", h.deleteKey)

	r.Get("/api/ai/prices", h.listPrices)
	r.Put("/api/ai/prices/{model}", h.putPrice)
	r.Delete("/api/ai/prices/{model}", h.deletePrice)

	r.Get("/api/ai/usage", h.usage)
}

type api struct{ d *deps.Deps }

func (a *api) note(ctx context.Context, subject, msg string) {
	a.d.Activity.Add(ctx, activity.KindAI, subject, msg, nil)
}

func validKind(k string) bool { return k == KindOpenAI || k == KindAnthropic }

func validBaseURL(s string) bool {
	if s == "" {
		return true
	}
	u, err := url.Parse(s)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
}

// ---- providers ----

type providerJSON struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Kind     string `json:"kind"`
	BaseURL  string `json:"baseUrl"`
	APIKey   string `json:"apiKey"`
	Enabled  bool   `json:"enabled"`
	Priority int    `json:"priority"`
	// Passthrough: requests for unknown model names fall back to this
	// provider with the name unchanged.
	Passthrough bool  `json:"passthrough"`
	CreatedAt   int64 `json:"createdAt"`
}

func (a *api) getProvider(ctx context.Context, id string) (providerJSON, error) {
	var p providerJSON
	var enc string
	var en, pt int
	err := a.d.DB.SQL.QueryRowContext(ctx,
		`SELECT id,name,kind,base_url,api_key_enc,enabled,priority,passthrough,created_at FROM ai_providers WHERE id=?`, id).
		Scan(&p.ID, &p.Name, &p.Kind, &p.BaseURL, &enc, &en, &p.Priority, &pt, &p.CreatedAt)
	p.Enabled, p.Passthrough = en != 0, pt != 0
	if enc != "" {
		p.APIKey = Masked
	}
	return p, err
}

func (a *api) listProviders(w http.ResponseWriter, r *http.Request) {
	rows, err := a.d.DB.SQL.QueryContext(r.Context(),
		`SELECT id,name,kind,base_url,api_key_enc,enabled,priority,passthrough,created_at FROM ai_providers ORDER BY priority, name, id`)
	if err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	defer rows.Close()
	out := []providerJSON{}
	for rows.Next() {
		var p providerJSON
		var enc string
		var en, pt int
		if err := rows.Scan(&p.ID, &p.Name, &p.Kind, &p.BaseURL, &enc, &en, &p.Priority, &pt, &p.CreatedAt); err != nil {
			httpx.Error(w, 500, err.Error())
			return
		}
		p.Enabled, p.Passthrough = en != 0, pt != 0
		if enc != "" {
			p.APIKey = Masked
		}
		out = append(out, p)
	}
	httpx.JSON(w, 200, out)
}

func (a *api) createProvider(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name        string `json:"name"`
		Kind        string `json:"kind"`
		BaseURL     string `json:"baseUrl"`
		APIKey      string `json:"apiKey"`
		Enabled     *bool  `json:"enabled"`
		Priority    *int   `json:"priority"`
		Passthrough bool   `json:"passthrough"`
	}
	if err := httpx.Decode(r, &in); err != nil {
		httpx.Error(w, 400, err.Error())
		return
	}
	in.Name = strings.TrimSpace(in.Name)
	in.BaseURL = strings.TrimSpace(in.BaseURL)
	switch {
	case in.Name == "":
		httpx.Error(w, 400, "name required")
		return
	case !validKind(in.Kind):
		httpx.Error(w, 400, "kind must be openai or anthropic")
		return
	case !validBaseURL(in.BaseURL):
		httpx.Error(w, 400, "baseUrl must be an http(s) URL")
		return
	}
	enabled, prio := true, 100
	if in.Enabled != nil {
		enabled = *in.Enabled
	}
	if in.Priority != nil {
		prio = *in.Priority
	}
	enc := ""
	if in.APIKey != "" && in.APIKey != Masked {
		var err error
		if enc, err = a.d.Box.Seal([]byte(in.APIKey)); err != nil {
			httpx.Error(w, 500, err.Error())
			return
		}
	}
	id := store.NewID()
	if _, err := a.d.DB.SQL.ExecContext(r.Context(),
		`INSERT INTO ai_providers(id,name,kind,base_url,api_key_enc,enabled,priority,passthrough,created_at) VALUES(?,?,?,?,?,?,?,?,?)`,
		id, in.Name, in.Kind, strings.TrimRight(in.BaseURL, "/"), enc, b2i(enabled), prio, b2i(in.Passthrough), time.Now().UnixMilli()); err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	a.note(r.Context(), in.Name, "AI provider created")
	p, _ := a.getProvider(r.Context(), id)
	httpx.JSON(w, 201, p)
}

func (a *api) patchProvider(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	var in struct {
		Name        *string `json:"name"`
		Kind        *string `json:"kind"`
		BaseURL     *string `json:"baseUrl"`
		APIKey      *string `json:"apiKey"`
		Enabled     *bool   `json:"enabled"`
		Priority    *int    `json:"priority"`
		Passthrough *bool   `json:"passthrough"`
	}
	if err := httpx.Decode(r, &in); err != nil {
		httpx.Error(w, 400, err.Error())
		return
	}
	cur, err := a.getProvider(r.Context(), id)
	if errors.Is(err, sql.ErrNoRows) {
		httpx.Error(w, 404, "provider not found")
		return
	} else if err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	if in.Name != nil {
		cur.Name = strings.TrimSpace(*in.Name)
		if cur.Name == "" {
			httpx.Error(w, 400, "name required")
			return
		}
	}
	if in.Kind != nil {
		if !validKind(*in.Kind) {
			httpx.Error(w, 400, "kind must be openai or anthropic")
			return
		}
		cur.Kind = *in.Kind
	}
	if in.BaseURL != nil {
		b := strings.TrimSpace(*in.BaseURL)
		if !validBaseURL(b) {
			httpx.Error(w, 400, "baseUrl must be an http(s) URL")
			return
		}
		cur.BaseURL = strings.TrimRight(b, "/")
	}
	if in.Enabled != nil {
		cur.Enabled = *in.Enabled
	}
	if in.Priority != nil {
		cur.Priority = *in.Priority
	}
	if in.Passthrough != nil {
		cur.Passthrough = *in.Passthrough
	}
	ctx := r.Context()
	if _, err := a.d.DB.SQL.ExecContext(ctx,
		`UPDATE ai_providers SET name=?,kind=?,base_url=?,enabled=?,priority=?,passthrough=? WHERE id=?`,
		cur.Name, cur.Kind, cur.BaseURL, b2i(cur.Enabled), cur.Priority, b2i(cur.Passthrough), id); err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	if in.APIKey != nil && *in.APIKey != Masked {
		enc := ""
		if *in.APIKey != "" {
			if enc, err = a.d.Box.Seal([]byte(*in.APIKey)); err != nil {
				httpx.Error(w, 500, err.Error())
				return
			}
		}
		if _, err := a.d.DB.SQL.ExecContext(ctx, `UPDATE ai_providers SET api_key_enc=? WHERE id=?`, enc, id); err != nil {
			httpx.Error(w, 500, err.Error())
			return
		}
	}
	a.note(ctx, cur.Name, "AI provider updated")
	p, _ := a.getProvider(ctx, id)
	httpx.JSON(w, 200, p)
}

func (a *api) deleteProvider(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	p, err := a.getProvider(r.Context(), id)
	if errors.Is(err, sql.ErrNoRows) {
		httpx.Error(w, 404, "provider not found")
		return
	} else if err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	if _, err := a.d.DB.SQL.ExecContext(r.Context(), `DELETE FROM ai_providers WHERE id=?`, id); err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	a.note(r.Context(), p.Name, "AI provider deleted")
	w.WriteHeader(http.StatusNoContent)
}

// ---- models ----

type modelJSON struct {
	ID          string  `json:"id"`
	ProviderID  string  `json:"providerId"`
	Model       string  `json:"model"`
	Alias       string  `json:"alias"`
	InputPrice  float64 `json:"inputPrice"`
	OutputPrice float64 `json:"outputPrice"`
}

func (a *api) getModel(ctx context.Context, id string) (modelJSON, error) {
	var m modelJSON
	err := a.d.DB.SQL.QueryRowContext(ctx,
		`SELECT id,provider_id,model,alias,input_price,output_price FROM ai_models WHERE id=?`, id).
		Scan(&m.ID, &m.ProviderID, &m.Model, &m.Alias, &m.InputPrice, &m.OutputPrice)
	return m, err
}

func (a *api) listModels(w http.ResponseWriter, r *http.Request) {
	q := `SELECT id,provider_id,model,alias,input_price,output_price FROM ai_models`
	var args []any
	if pid := r.URL.Query().Get("providerId"); pid != "" {
		q += ` WHERE provider_id=?`
		args = append(args, pid)
	}
	rows, err := a.d.DB.SQL.QueryContext(r.Context(), q+` ORDER BY provider_id, model, id`, args...)
	if err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	defer rows.Close()
	out := []modelJSON{}
	for rows.Next() {
		var m modelJSON
		if err := rows.Scan(&m.ID, &m.ProviderID, &m.Model, &m.Alias, &m.InputPrice, &m.OutputPrice); err != nil {
			httpx.Error(w, 500, err.Error())
			return
		}
		out = append(out, m)
	}
	httpx.JSON(w, 200, out)
}

func (a *api) createModel(w http.ResponseWriter, r *http.Request) {
	var in struct {
		ProviderID  string  `json:"providerId"`
		Model       string  `json:"model"`
		Alias       string  `json:"alias"`
		InputPrice  float64 `json:"inputPrice"`
		OutputPrice float64 `json:"outputPrice"`
	}
	if err := httpx.Decode(r, &in); err != nil {
		httpx.Error(w, 400, err.Error())
		return
	}
	in.Model = strings.TrimSpace(in.Model)
	in.Alias = strings.TrimSpace(in.Alias)
	if in.Model == "" {
		httpx.Error(w, 400, "model required")
		return
	}
	if in.InputPrice < 0 || in.OutputPrice < 0 {
		httpx.Error(w, 400, "prices must not be negative")
		return
	}
	prov, err := a.getProvider(r.Context(), in.ProviderID)
	if errors.Is(err, sql.ErrNoRows) {
		httpx.Error(w, 400, "unknown provider")
		return
	} else if err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	id := store.NewID()
	if _, err := a.d.DB.SQL.ExecContext(r.Context(),
		`INSERT INTO ai_models(id,provider_id,model,alias,input_price,output_price) VALUES(?,?,?,?,?,?)`,
		id, in.ProviderID, in.Model, in.Alias, in.InputPrice, in.OutputPrice); err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	a.note(r.Context(), prov.Name, "AI model added: "+in.Model)
	m, _ := a.getModel(r.Context(), id)
	httpx.JSON(w, 201, m)
}

func (a *api) patchModel(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	var in struct {
		Model       *string  `json:"model"`
		Alias       *string  `json:"alias"`
		InputPrice  *float64 `json:"inputPrice"`
		OutputPrice *float64 `json:"outputPrice"`
	}
	if err := httpx.Decode(r, &in); err != nil {
		httpx.Error(w, 400, err.Error())
		return
	}
	m, err := a.getModel(r.Context(), id)
	if errors.Is(err, sql.ErrNoRows) {
		httpx.Error(w, 404, "model not found")
		return
	} else if err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	if in.Model != nil {
		m.Model = strings.TrimSpace(*in.Model)
		if m.Model == "" {
			httpx.Error(w, 400, "model required")
			return
		}
	}
	if in.Alias != nil {
		m.Alias = strings.TrimSpace(*in.Alias)
	}
	if in.InputPrice != nil {
		m.InputPrice = *in.InputPrice
	}
	if in.OutputPrice != nil {
		m.OutputPrice = *in.OutputPrice
	}
	if m.InputPrice < 0 || m.OutputPrice < 0 {
		httpx.Error(w, 400, "prices must not be negative")
		return
	}
	if _, err := a.d.DB.SQL.ExecContext(r.Context(),
		`UPDATE ai_models SET model=?,alias=?,input_price=?,output_price=? WHERE id=?`,
		m.Model, m.Alias, m.InputPrice, m.OutputPrice, id); err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	httpx.JSON(w, 200, m)
}

func (a *api) deleteModel(w http.ResponseWriter, r *http.Request) {
	res, err := a.d.DB.SQL.ExecContext(r.Context(), `DELETE FROM ai_models WHERE id=?`, chi.URLParam(r, "id"))
	if err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		httpx.Error(w, 404, "model not found")
		return
	}
	w.WriteHeader(http.StatusNoContent)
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

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}
