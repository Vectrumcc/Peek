// Package dashboard serves GET /api/dashboard.
package dashboard

import (
	"context"
	"encoding/json"
	"net/http"
	"sort"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/johannSo/Peek/internal/protocol"
	"github.com/johannSo/Peek/internal/server/aiproxy"
	"github.com/johannSo/Peek/internal/server/deps"
	"github.com/johannSo/Peek/internal/server/devices"
	"github.com/johannSo/Peek/internal/server/httpx"
	"github.com/johannSo/Peek/internal/server/install"
)

type Counts struct {
	Devices       int `json:"devices"`
	DevicesOnline int `json:"devicesOnline"`
	Skills        int `json:"skills"`
	MCPs          int `json:"mcps"`
	Clients       int `json:"clients"`
	AIAccounts    int `json:"aiAccounts"`
}

type RecentSync struct {
	DeviceID   string `json:"deviceId"`
	Name       string `json:"name"`
	LastSyncAt int64  `json:"lastSyncAt"`
	OK         bool   `json:"ok"`
	Conflicts  int    `json:"conflicts"` // items the device skipped for the user's own version
}

type SyncError struct {
	DeviceID   string `json:"deviceId"`
	Name       string `json:"name"`
	LastSyncAt int64  `json:"lastSyncAt"`
	Message    string `json:"message"`
}

type UsageDay struct {
	Day      string  `json:"day"`
	Requests int     `json:"requests"`
	Cost     float64 `json:"cost"`
}

type Checklist struct {
	MCP    bool `json:"mcp"`
	Skill  bool `json:"skill"`
	Device bool `json:"device"`
	// Assigned: some device gets at least one item.
	Assigned bool `json:"assigned"`
}

type Response struct {
	Counts         Counts       `json:"counts"`
	RecentSyncs    []RecentSync `json:"recentSyncs"`
	SyncErrors     []SyncError  `json:"syncErrors"`
	Usage7d        []UsageDay   `json:"usage7d"`
	Checklist      Checklist    `json:"checklist"`
	InstallCommand string       `json:"installCommand"`
}

// Build assembles the dashboard for the given effective public URL.
func Build(ctx context.Context, d *deps.Deps, publicURL string) (*Response, error) {
	resp := &Response{RecentSyncs: []RecentSync{}, SyncErrors: []SyncError{},
		InstallCommand: install.InstallCommand(publicURL)}

	count := func(table string) (n int) {
		_ = d.DB.SQL.QueryRowContext(ctx, `SELECT COUNT(*) FROM `+table).Scan(&n)
		return
	}
	devs, err := devices.NewServiceFor(d).List(ctx)
	if err != nil {
		return nil, err
	}
	resp.Counts = Counts{Devices: len(devs), Skills: count("skills"), MCPs: count("mcp_servers"),
		Clients: count("clients"), AIAccounts: aiproxy.Status(d).AccountsCount}

	synced := []*devices.Device{}
	for _, dev := range devs {
		if dev.Online {
			resp.Counts.DevicesOnline++
		}
		if dev.LastSyncAt != nil {
			synced = append(synced, dev)
		}
		if dev.LastSyncOK != nil && !*dev.LastSyncOK {
			resp.SyncErrors = append(resp.SyncErrors, SyncError{DeviceID: dev.ID, Name: dev.Name,
				LastSyncAt: derefInt(dev.LastSyncAt), Message: failureMessage(dev.LastReport)})
		}
	}
	sort.SliceStable(synced, func(i, j int) bool { return *synced[i].LastSyncAt > *synced[j].LastSyncAt })
	for i, dev := range synced {
		if i == 10 {
			break
		}
		resp.RecentSyncs = append(resp.RecentSyncs, RecentSync{DeviceID: dev.ID, Name: dev.Name,
			LastSyncAt: *dev.LastSyncAt, OK: dev.LastSyncOK != nil && *dev.LastSyncOK,
			Conflicts: conflicts(dev.LastReport)})
	}

	usage, err := usage7d(ctx, d, time.Now())
	if err != nil {
		return nil, err
	}
	resp.Usage7d = usage
	resp.Checklist = Checklist{MCP: resp.Counts.MCPs > 0, Skill: resp.Counts.Skills > 0, Device: resp.Counts.Devices > 0}
	if err := d.DB.SQL.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM devices d JOIN assignments a ON a.effect='include'
 AND ((a.scope_kind='device' AND a.scope_id=d.id) OR (a.scope_kind='profile' AND a.scope_id=d.profile_id))
 WHERE d.revoked=0)`).Scan(&resp.Checklist.Assigned); err != nil {
		return nil, err
	}
	return resp, nil
}

func derefInt(p *int64) int64 {
	if p == nil {
		return 0
	}
	return *p
}

// failureMessage returns the first error/conflict message of a sync report.
func failureMessage(raw json.RawMessage) string {
	var rep protocol.SyncReport
	if json.Unmarshal(raw, &rep) != nil {
		return ""
	}
	for _, r := range rep.Results {
		if (r.Action == "error" || r.Action == "conflict") && r.Message != "" {
			return r.Message
		}
	}
	return ""
}

// conflicts counts the conflicts of a sync report.
func conflicts(raw json.RawMessage) int {
	var rep protocol.SyncReport
	if json.Unmarshal(raw, &rep) != nil {
		return 0
	}
	n := 0
	for _, r := range rep.Results {
		if r.Action == "conflict" {
			n++
		}
	}
	return n
}

// usage7d returns the last 7 UTC days (oldest first), zero-filled.
func usage7d(ctx context.Context, d *deps.Deps, now time.Time) ([]UsageDay, error) {
	today := now.UTC().Truncate(24 * time.Hour)
	start := today.AddDate(0, 0, -6)
	rows, err := d.DB.SQL.QueryContext(ctx, `SELECT strftime('%Y-%m-%d', ts/1000, 'unixepoch') AS day,
		COUNT(*), COALESCE(SUM(cost),0) FROM usage WHERE ts>=? GROUP BY day`, start.UnixMilli())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	byDay := map[string]UsageDay{}
	for rows.Next() {
		var u UsageDay
		if err := rows.Scan(&u.Day, &u.Requests, &u.Cost); err != nil {
			return nil, err
		}
		byDay[u.Day] = u
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make([]UsageDay, 0, 7)
	for i := 0; i < 7; i++ {
		day := start.AddDate(0, 0, i).Format("2006-01-02")
		u, ok := byDay[day]
		if !ok {
			u = UsageDay{Day: day}
		}
		out = append(out, u)
	}
	return out, nil
}

// Mount registers GET /api/dashboard (session group).
func Mount(r chi.Router, d *deps.Deps) {
	r.Get("/api/dashboard", func(w http.ResponseWriter, req *http.Request) {
		resp, err := Build(req.Context(), d, d.PublicURL(req))
		if err != nil {
			httpx.Error(w, 500, "internal error")
			return
		}
		httpx.JSON(w, 200, resp)
	})
}
