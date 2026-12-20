package agent

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/johannSo/ai-head/internal/protocol"
	"github.com/johannSo/ai-head/internal/server/activity"
	"github.com/johannSo/ai-head/internal/server/assign"
	"github.com/johannSo/ai-head/internal/server/crypto"
	"github.com/johannSo/ai-head/internal/server/deps"
	"github.com/johannSo/ai-head/internal/server/devices"
	"github.com/johannSo/ai-head/internal/server/httpx"
	"github.com/johannSo/ai-head/internal/server/mcpgw"
	"github.com/johannSo/ai-head/internal/server/skills"
	"github.com/johannSo/ai-head/internal/server/store"
	"github.com/johannSo/ai-head/internal/skillpack"
)

var pingEvery = 25 * time.Second

const maxImportBytes = 64 << 20

// Mount registers /api/agent/* routes; mount behind auth.RequireDevice.
func Mount(r chi.Router, d *deps.Deps) {
	h := &handlers{d: d, skills: skills.NewService(d)}
	r.Get("/api/agent/state", h.state)
	r.Get("/api/agent/skills/{name}/{file}", h.download)
	r.Post("/api/agent/report", h.report)
	r.Get("/api/agent/events", h.events)
	r.Post("/api/agent/import", h.importItems)
}

type handlers struct {
	d      *deps.Deps
	skills *skills.Service
}

func (h *handlers) state(w http.ResponseWriter, r *http.Request) {
	dev := devices.FromContext(r.Context())
	st, err := BuildState(r.Context(), h.d, h.d.PublicURL(r), dev.ID)
	if err != nil {
		httpx.Error(w, 500, "internal error")
		return
	}
	httpx.JSON(w, 200, st)
}

func (h *handlers) download(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	dev := devices.FromContext(ctx)
	name := chi.URLParam(r, "name")
	hash, ok := strings.CutSuffix(chi.URLParam(r, "file"), ".tar.gz")
	if !ok || hash == "" {
		httpx.Error(w, 404, "not found")
		return
	}
	var id, cur string
	err := h.d.DB.SQL.QueryRowContext(ctx, `SELECT id, COALESCE(current_hash,'') FROM skills WHERE name=?`, name).Scan(&id, &cur)
	if errors.Is(err, sql.ErrNoRows) {
		httpx.Error(w, 404, "not found")
		return
	} else if err != nil {
		httpx.Error(w, 500, "internal error")
		return
	}
	eff, err := assign.Effective(ctx, h.d.DB, dev.ID)
	if err != nil {
		httpx.Error(w, 500, "internal error")
		return
	}
	allowed := false
	for _, items := range eff {
		for _, it := range items {
			if it.Kind == assign.KindSkill && it.ID == id {
				want := cur
				if it.PinHash != "" {
					want = it.PinHash
				}
				if want == hash {
					allowed = true
				}
			}
		}
	}
	if !allowed {
		httpx.Error(w, 404, "not found")
		return
	}
	data, err := h.skills.Blobs.Get(id, hash)
	if err != nil {
		httpx.Error(w, 404, "not found")
		return
	}
	w.Header().Set("Content-Type", "application/gzip")
	w.Header().Set("Content-Length", fmt.Sprint(len(data)))
	w.Write(data)
}

func (h *handlers) report(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	dev := devices.FromContext(ctx)
	var rep protocol.SyncReport
	if err := httpx.Decode(r, &rep); err != nil {
		httpx.Error(w, 400, "invalid report")
		return
	}
	if bad := unknownHarness(rep); bad != "" {
		httpx.Error(w, 400, fmt.Sprintf("unknown harness %q", bad))
		return
	}
	raw, _ := json.Marshal(rep)
	hs := make([]string, 0, len(rep.Harnesses))
	for _, x := range rep.Harnesses {
		hs = append(hs, string(x))
	}
	sort.Strings(hs)
	hsJSON, _ := json.Marshal(hs)
	var oldJSON string
	h.d.DB.SQL.QueryRowContext(ctx, `SELECT harnesses FROM devices WHERE id=?`, dev.ID).Scan(&oldJSON)
	var old []string
	json.Unmarshal([]byte(oldJSON), &old)
	sort.Strings(old)
	ok := 0
	if rep.OK {
		ok = 1
	}
	if _, err := h.d.DB.SQL.ExecContext(ctx,
		`UPDATE devices SET last_report=?, last_sync_at=?, last_sync_ok=?, harnesses=?, cli_version=CASE WHEN ?<>'' THEN ? ELSE cli_version END WHERE id=?`,
		string(raw), time.Now().UnixMilli(), ok, string(hsJSON), rep.CLIVersion, rep.CLIVersion, dev.ID); err != nil {
		httpx.Error(w, 500, "internal error")
		return
	}
	if !slices.Equal(old, hs) {
		h.d.Events.Notify(dev.ID)
	}
	if msg := summarize(rep); msg != "" {
		h.d.Activity.Add(ctx, activity.KindSync, dev.Name, msg, map[string]any{"deviceId": dev.ID})
	}
	w.WriteHeader(http.StatusNoContent)
}

// unknownHarness returns the first harness ID in rep that is not one of
// protocol.AllHarnesses, or "".
func unknownHarness(rep protocol.SyncReport) string {
	known := func(h protocol.Harness) bool { return slices.Contains(protocol.AllHarnesses, h) }
	for _, h := range rep.Harnesses {
		if !known(h) {
			return string(h)
		}
	}
	for _, res := range rep.Results {
		if !known(res.Harness) {
			return string(res.Harness)
		}
	}
	return ""
}

// summarize returns an activity message, or "" for an all-unchanged report.
func summarize(rep protocol.SyncReport) string {
	counts := map[string]int{}
	for _, res := range rep.Results {
		switch res.Action {
		case "installed", "updated", "removed", "conflict", "error":
			counts[res.Action]++
		}
	}
	if len(counts) == 0 {
		return ""
	}
	var parts []string
	for _, a := range []string{"installed", "updated", "removed", "conflict", "error"} {
		if n := counts[a]; n > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", n, a))
		}
	}
	return "Sync: " + strings.Join(parts, ", ")
}

// tokenStillValid reports whether the device still exists and still uses the
// bearer token the stream was opened with: revoking, deleting or re-linking
// (which rotates the token) all end open streams.
func (h *handlers) tokenStillValid(r *http.Request, id string) bool {
	tok, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	var n int
	err := h.d.DB.SQL.QueryRowContext(r.Context(),
		`SELECT COUNT(*) FROM devices WHERE id=? AND revoked=0 AND token_hash=?`, id, crypto.HashToken(tok)).Scan(&n)
	return err == nil && n > 0
}

func (h *handlers) events(w http.ResponseWriter, r *http.Request) {
	fl, ok := w.(http.Flusher)
	if !ok {
		httpx.Error(w, 500, "streaming unsupported")
		return
	}
	dev := devices.FromContext(r.Context())
	ch, cancel := h.d.Events.Subscribe(dev.ID)
	defer cancel()
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	send := func(ev string) bool {
		_, err := fmt.Fprintf(w, "event: %s\ndata: {}\n\n", ev)
		fl.Flush()
		return err == nil
	}
	if !send("state-changed") {
		return
	}
	t := time.NewTicker(pingEvery)
	defer t.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-h.d.Events.Done(): // server shutdown
			return
		case <-ch:
			if !h.tokenStillValid(r, dev.ID) || !send("state-changed") {
				return
			}
		case <-t.C:
			if !h.tokenStillValid(r, dev.ID) || !send("ping") {
				return
			}
		}
	}
}

func (h *handlers) importItems(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	dev := devices.FromContext(ctx)
	var req protocol.ImportRequest
	body, err := io.ReadAll(io.LimitReader(r.Body, maxImportBytes+1))
	if err != nil || len(body) > maxImportBytes || json.Unmarshal(body, &req) != nil {
		httpx.Error(w, 400, "invalid import request")
		return
	}
	res := protocol.ImportResult{SkillsCreated: []string{}, MCPsCreated: []string{}, Skipped: []string{}}
	for _, s := range req.Skills {
		files, err := skillpack.Unpack(s.TarGz)
		if err != nil {
			res.Skipped = append(res.Skipped, fmt.Sprintf("skill %s: invalid archive", s.Name))
			continue
		}
		_, err = h.skills.Create(ctx, skills.CreateParams{Name: s.Name, SourceType: skills.SourceUpload}, files)
		var inv skills.InvalidError
		switch {
		case err == nil:
			res.SkillsCreated = append(res.SkillsCreated, s.Name)
		case errors.Is(err, skills.ErrExists):
			res.Skipped = append(res.Skipped, fmt.Sprintf("skill %s: exists", s.Name))
		case errors.As(err, &inv):
			res.Skipped = append(res.Skipped, fmt.Sprintf("skill %s: %s", s.Name, inv))
		default:
			httpx.Error(w, 500, "internal error")
			return
		}
	}
	for _, m := range req.MCPs {
		e := m.Entry
		created, reason, err := h.createLocalMCP(r, e)
		switch {
		case err != nil:
			httpx.Error(w, 500, "internal error")
			return
		case created:
			res.MCPsCreated = append(res.MCPsCreated, e.Name)
		default:
			res.Skipped = append(res.Skipped, fmt.Sprintf("mcp %s: %s", e.Name, reason))
		}
	}
	if len(res.SkillsCreated)+len(res.MCPsCreated) > 0 {
		h.d.Activity.Add(ctx, activity.KindDevice, dev.Name,
			fmt.Sprintf("Imported %d skills, %d MCP servers", len(res.SkillsCreated), len(res.MCPsCreated)),
			map[string]any{"deviceId": dev.ID})
	}
	httpx.JSON(w, 200, res)
}

func (h *handlers) createLocalMCP(r *http.Request, e protocol.MCPEntry) (created bool, reason string, err error) {
	ctx := r.Context()
	if err := mcpgw.CheckName(e.Name); err != nil {
		return false, err.Error(), nil // "invalid name" | "reserved name"
	}
	switch {
	case e.Type == "stdio" && e.Command != "":
		e.URL, e.Headers = "", nil
	case e.Type == "http" && e.URL != "":
		e.Command, e.Args, e.Env = "", nil, nil
	default:
		return false, "invalid entry", nil
	}
	var n int
	if err := h.d.DB.SQL.QueryRowContext(ctx, `SELECT COUNT(*) FROM mcp_servers WHERE name=?`, e.Name).Scan(&n); err != nil {
		return false, "", err
	}
	if n > 0 {
		return false, "exists", nil
	}
	sealMap := func(m map[string]string) (string, error) {
		if len(m) == 0 {
			return "", nil
		}
		return h.d.Box.SealJSON(m)
	}
	envEnc, err := sealMap(e.Env)
	if err != nil {
		return false, "", err
	}
	hdrEnc, err := sealMap(e.Headers)
	if err != nil {
		return false, "", err
	}
	args, _ := json.Marshal(append([]string{}, e.Args...))
	now := time.Now().UnixMilli()
	_, err = h.d.DB.SQL.ExecContext(ctx, `INSERT INTO mcp_servers(id,name,mode,transport,command,args,env_enc,url,headers_enc,created_at,updated_at)
VALUES(?,?,'local',?,?,?,?,?,?,?,?)`, store.NewID(), e.Name, e.Type, e.Command, string(args), envEnc, e.URL, hdrEnc, now, now)
	if err != nil {
		if store.IsUnique(err) {
			return false, "exists", nil
		}
		return false, "", err
	}
	h.d.Activity.Add(ctx, activity.KindMCP, e.Name, "MCP server imported (local)", nil)
	return true, "", nil
}
