package assign

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/johannSo/Peek/internal/protocol"
	"github.com/johannSo/Peek/internal/server/activity"
	"github.com/johannSo/Peek/internal/server/deps"
	"github.com/johannSo/Peek/internal/server/httpx"
	"github.com/johannSo/Peek/internal/server/store"
)

// Profile is the JSON shape of a profile.
type Profile struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	CreatedAt   int64  `json:"createdAt"`
	DeviceCount int    `json:"deviceCount"`
}

const profileSelect = `SELECT p.id, p.name, p.created_at, (SELECT COUNT(*) FROM devices d WHERE d.profile_id=p.id AND d.revoked=0) FROM profiles p`

type rowScanner interface{ Scan(...any) error }

func scanProfile(r rowScanner) (*Profile, error) {
	var p Profile
	if err := r.Scan(&p.ID, &p.Name, &p.CreatedAt, &p.DeviceCount); err != nil {
		return nil, err
	}
	return &p, nil
}

func getProfile(ctx context.Context, db *store.DB, id string) (*Profile, error) {
	p, err := scanProfile(db.SQL.QueryRowContext(ctx, profileSelect+` WHERE p.id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return p, err
}

func profileDevices(ctx context.Context, db *store.DB, profileID string) ([]string, error) {
	rows, err := db.SQL.QueryContext(ctx, `SELECT id FROM devices WHERE profile_id=? AND revoked=0`, profileID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

func isUnique(err error) bool { return store.IsUnique(err) }

type handler struct{ d *deps.Deps }

func (h handler) fail(w http.ResponseWriter, err error) {
	if errors.Is(err, ErrNotFound) {
		httpx.Error(w, 404, "not found")
		return
	}
	httpx.Error(w, 500, "internal error")
}

func cleanName(s string) string { return strings.TrimSpace(s) }

// Mount registers profile CRUD and the device/profile matrix + assignment
// routes; mount behind RequireSession + CSRF.
func Mount(r chi.Router, d *deps.Deps) {
	h := handler{d}
	r.Get("/api/profiles", h.listProfiles)
	r.Post("/api/profiles", h.createProfile)
	r.Get("/api/profiles/{id}", h.getProfile)
	r.Patch("/api/profiles/{id}", h.patchProfile)
	r.Delete("/api/profiles/{id}", h.deleteProfile)
	r.Get("/api/profiles/{id}/matrix", h.matrix(ScopeProfile))
	r.Put("/api/profiles/{id}/assignments", h.putAssignment(ScopeProfile))
	r.Get("/api/assignments/{kind}/{id}", h.targets)
	r.Get("/api/devices/{id}/matrix", h.matrix(ScopeDevice))
	r.Put("/api/devices/{id}/assignments", h.putAssignment(ScopeDevice))
}

func (h handler) listProfiles(w http.ResponseWriter, req *http.Request) {
	rows, err := h.d.DB.SQL.QueryContext(req.Context(), profileSelect+` ORDER BY p.name`)
	if err != nil {
		h.fail(w, err)
		return
	}
	defer rows.Close()
	out := []*Profile{}
	for rows.Next() {
		p, err := scanProfile(rows)
		if err != nil {
			h.fail(w, err)
			return
		}
		out = append(out, p)
	}
	httpx.JSON(w, 200, out)
}

func (h handler) createProfile(w http.ResponseWriter, req *http.Request) {
	var b struct {
		Name string `json:"name"`
	}
	if err := httpx.Decode(req, &b); err != nil || cleanName(b.Name) == "" {
		httpx.Error(w, 400, "name required")
		return
	}
	name := cleanName(b.Name)
	id := store.NewID()
	_, err := h.d.DB.SQL.ExecContext(req.Context(), `INSERT INTO profiles(id, name, created_at) VALUES(?,?,?)`,
		id, name, time.Now().UnixMilli())
	if isUnique(err) {
		httpx.Error(w, 409, "a profile with that name already exists")
		return
	}
	if err != nil {
		h.fail(w, err)
		return
	}
	h.d.Activity.Add(req.Context(), activity.KindDevice, name, "Profile created", map[string]any{"profileId": id})
	p, err := getProfile(req.Context(), h.d.DB, id)
	if err != nil {
		h.fail(w, err)
		return
	}
	httpx.JSON(w, 201, p)
}

func (h handler) getProfile(w http.ResponseWriter, req *http.Request) {
	p, err := getProfile(req.Context(), h.d.DB, chi.URLParam(req, "id"))
	if err != nil {
		h.fail(w, err)
		return
	}
	httpx.JSON(w, 200, p)
}

func (h handler) patchProfile(w http.ResponseWriter, req *http.Request) {
	id := chi.URLParam(req, "id")
	var b struct {
		Name string `json:"name"`
	}
	if err := httpx.Decode(req, &b); err != nil || cleanName(b.Name) == "" {
		httpx.Error(w, 400, "name required")
		return
	}
	cur, err := getProfile(req.Context(), h.d.DB, id)
	if err != nil {
		h.fail(w, err)
		return
	}
	name := cleanName(b.Name)
	_, err = h.d.DB.SQL.ExecContext(req.Context(), `UPDATE profiles SET name=? WHERE id=?`, name, id)
	if isUnique(err) {
		httpx.Error(w, 409, "a profile with that name already exists")
		return
	}
	if err != nil {
		h.fail(w, err)
		return
	}
	if name != cur.Name {
		h.d.Activity.Add(req.Context(), activity.KindDevice, name, "Profile renamed from "+cur.Name, map[string]any{"profileId": id})
	}
	p, err := getProfile(req.Context(), h.d.DB, id)
	if err != nil {
		h.fail(w, err)
		return
	}
	httpx.JSON(w, 200, p)
}

func (h handler) deleteProfile(w http.ResponseWriter, req *http.Request) {
	ctx := req.Context()
	id := chi.URLParam(req, "id")
	p, err := getProfile(ctx, h.d.DB, id)
	if err != nil {
		h.fail(w, err)
		return
	}
	devs, err := profileDevices(ctx, h.d.DB, id)
	if err != nil {
		h.fail(w, err)
		return
	}
	tx, err := h.d.DB.SQL.BeginTx(ctx, nil)
	if err != nil {
		h.fail(w, err)
		return
	}
	defer tx.Rollback()
	for _, q := range []string{
		`UPDATE devices SET profile_id=NULL WHERE profile_id=?`,
		`DELETE FROM assignments WHERE scope_kind='profile' AND scope_id=?`,
		`DELETE FROM profiles WHERE id=?`,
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
	h.d.Activity.Add(ctx, activity.KindDevice, p.Name, "Profile deleted", map[string]any{"profileId": id})
	for _, dev := range devs {
		h.d.Events.Notify(dev)
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h handler) matrix(scope string) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		m, err := Matrix(req.Context(), h.d.DB, scope, chi.URLParam(req, "id"))
		if err != nil {
			h.fail(w, err)
			return
		}
		httpx.JSON(w, 200, m)
	}
}

// targets lists every profile and device with the state of one skill or MCP
// server.
func (h handler) targets(w http.ResponseWriter, req *http.Request) {
	kind := chi.URLParam(req, "kind")
	if kind != KindSkill && kind != KindMCP {
		httpx.Error(w, 400, "invalid itemKind")
		return
	}
	out, err := Targets(req.Context(), h.d.DB, kind, chi.URLParam(req, "id"))
	if err != nil {
		h.fail(w, err)
		return
	}
	httpx.JSON(w, 200, out)
}

type assignmentBody struct {
	Harness  string `json:"harness"`
	ItemKind string `json:"itemKind"`
	ItemID   string `json:"itemId"`
	Effect   string `json:"effect"`
	PinHash  string `json:"pinHash"`
}

func validHarness(s string) bool {
	for _, h := range protocol.AllHarnesses {
		if string(h) == s {
			return true
		}
	}
	return false
}

// validate checks an assignment request. It returns the HTTP status and
// message to answer with, or 0 when the request is fine.
func (h handler) validate(ctx context.Context, scope string, b assignmentBody) (int, string) {
	if !validHarness(b.Harness) {
		return 400, "invalid harness"
	}
	switch b.Effect {
	case EffectInclude, EffectInherit:
	case EffectExclude:
		if scope == ScopeProfile {
			return 400, "profiles accept only include or inherit"
		}
	default:
		return 400, "invalid effect"
	}
	var table string
	switch b.ItemKind {
	case KindSkill:
		table = "skills"
	case KindMCP:
		table = "mcp_servers"
	case KindAIProxy:
		if b.ItemID != "" {
			return 400, "aiproxy itemId must be empty"
		}
	default:
		return 400, "invalid itemKind"
	}
	if table != "" {
		var n int
		if err := h.d.DB.SQL.QueryRowContext(ctx, `SELECT COUNT(*) FROM `+table+` WHERE id=?`, b.ItemID).Scan(&n); err != nil {
			return 500, "internal error"
		}
		if n == 0 {
			if b.Effect == EffectInherit { // the item went away after the matrix was loaded
				return 404, "item not found (it may have been deleted)"
			}
			return 400, "item not found"
		}
	}
	if b.PinHash != "" {
		if scope != ScopeDevice || b.ItemKind != KindSkill || b.Effect != EffectInclude {
			return 400, "pinHash is only allowed for device skill includes"
		}
	}
	return 0, ""
}

var harnessNames = map[string]string{
	string(protocol.ClaudeCode): "Claude Code",
	string(protocol.Codex):      "Codex",
	string(protocol.OpenCode):   "OpenCode",
}

// describe is the activity message of an assignment change, such as
// "turned on skill pdf for Codex".
func (h handler) describe(ctx context.Context, scope, scopeID string, b assignmentBody) string {
	item := "the AI proxy"
	switch b.ItemKind {
	case KindSkill, KindMCP:
		table, label := "skills", "skill"
		if b.ItemKind == KindMCP {
			table, label = "mcp_servers", "MCP server"
		}
		name := b.ItemID
		_ = h.d.DB.SQL.QueryRowContext(ctx, `SELECT name FROM `+table+` WHERE id=?`, b.ItemID).Scan(&name)
		item = label + " " + name
	}
	verb := "turned on"
	switch b.Effect {
	case EffectExclude:
		verb = "turned off"
	case EffectInherit:
		verb = "turned off"
		if scope == ScopeDevice {
			var profile string
			_ = h.d.DB.SQL.QueryRowContext(ctx, `SELECT COALESCE(profile_id,'') FROM devices WHERE id=?`, scopeID).Scan(&profile)
			if profile != "" {
				return "now follows its profile for " + item + " (" + harnessNames[b.Harness] + ")"
			}
		}
	}
	msg := verb + " " + item + " for " + harnessNames[b.Harness]
	if b.PinHash != "" {
		msg += ", pinned to " + b.PinHash[:min(8, len(b.PinHash))]
	}
	return msg
}

func (h handler) putAssignment(scope string) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		ctx := req.Context()
		scopeID := chi.URLParam(req, "id")
		var b assignmentBody
		if err := httpx.Decode(req, &b); err != nil {
			httpx.Error(w, 400, "invalid request body")
			return
		}
		// Scope existence first (404 beats 400).
		var subject string
		var affected []string
		if scope == ScopeDevice {
			err := h.d.DB.SQL.QueryRowContext(ctx, `SELECT name FROM devices WHERE id=? AND revoked=0`, scopeID).Scan(&subject)
			if errors.Is(err, sql.ErrNoRows) {
				httpx.Error(w, 404, "not found")
				return
			}
			if err != nil {
				h.fail(w, err)
				return
			}
			affected = []string{scopeID}
		} else {
			p, err := getProfile(ctx, h.d.DB, scopeID)
			if err != nil {
				h.fail(w, err)
				return
			}
			subject = p.Name
			if affected, err = profileDevices(ctx, h.d.DB, scopeID); err != nil {
				h.fail(w, err)
				return
			}
		}
		if status, msg := h.validate(ctx, scope, b); status != 0 {
			httpx.Error(w, status, msg)
			return
		}
		var err error
		if b.Effect == EffectInherit {
			_, err = h.d.DB.SQL.ExecContext(ctx,
				`DELETE FROM assignments WHERE scope_kind=? AND scope_id=? AND harness=? AND item_kind=? AND item_id=?`,
				scope, scopeID, b.Harness, b.ItemKind, b.ItemID)
		} else {
			var pin any
			if b.PinHash != "" {
				pin = b.PinHash
			}
			_, err = h.d.DB.SQL.ExecContext(ctx, `
INSERT INTO assignments(id, scope_kind, scope_id, harness, item_kind, item_id, effect, pin_hash) VALUES(?,?,?,?,?,?,?,?)
ON CONFLICT(scope_kind, scope_id, harness, item_kind, item_id) DO UPDATE SET effect=excluded.effect, pin_hash=excluded.pin_hash`,
				store.NewID(), scope, scopeID, b.Harness, b.ItemKind, b.ItemID, b.Effect, pin)
		}
		if err != nil {
			h.fail(w, err)
			return
		}
		h.d.Activity.Add(ctx, activity.KindDevice, subject, h.describe(ctx, scope, scopeID, b),
			map[string]any{"scope": scope, "scopeId": scopeID, "harness": b.Harness, "itemKind": b.ItemKind, "itemId": b.ItemID, "effect": b.Effect})
		for _, dev := range affected {
			h.d.Events.Notify(dev)
		}
		w.WriteHeader(http.StatusNoContent)
	}
}
