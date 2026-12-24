package dashboard_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/johannSo/Peek/internal/server"
	"github.com/johannSo/Peek/internal/server/dashboard"
)

type env struct {
	t      *testing.T
	s      *server.Server
	ts     *httptest.Server
	cookie *http.Cookie
}

func newEnv(t *testing.T, publicURL string) *env {
	t.Helper()
	s, err := server.New(server.Config{DataDir: t.TempDir(), PublicURL: publicURL,
		DistFS: fstest.MapFS{"index.html": {Data: []byte("spa")}}})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(func() { ts.Close(); s.MCP.Close(); s.DB.SQL.Close() })
	e := &env{t: t, s: s, ts: ts}
	resp, _ := e.do("POST", "/api/setup", `{"username":"owner","password":"supersecret","setupCode":"`+s.SetupCode()+`"}`)
	for _, c := range resp.Cookies() {
		if c.Name == "peek_session" {
			e.cookie = c
		}
	}
	if e.cookie == nil {
		t.Fatal("no session cookie")
	}
	return e
}

func (e *env) do(method, path, body string) (*http.Response, string) {
	e.t.Helper()
	req, _ := http.NewRequest(method, e.ts.URL+path, strings.NewReader(body))
	if e.cookie != nil {
		req.AddCookie(e.cookie)
		req.Header.Set("X-Requested-With", "peek")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

func (e *env) exec(q string, args ...any) {
	e.t.Helper()
	if _, err := e.s.DB.SQL.Exec(q, args...); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) dashboard() dashboard.Response {
	e.t.Helper()
	resp, body := e.do("GET", "/api/dashboard", "")
	if resp.StatusCode != 200 {
		e.t.Fatalf("status %d: %s", resp.StatusCode, body)
	}
	var out dashboard.Response
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		e.t.Fatal(err)
	}
	return out
}

func TestDashboardRequiresSession(t *testing.T) {
	e := newEnv(t, "")
	e.cookie = nil
	if r, _ := e.do("GET", "/api/dashboard", ""); r.StatusCode != 401 {
		t.Fatalf("got %d", r.StatusCode)
	}
}

func TestDashboardEmpty(t *testing.T) {
	e := newEnv(t, "https://hub.example.com/")
	d := e.dashboard()
	if d.Counts != (dashboard.Counts{}) || d.Checklist != (dashboard.Checklist{}) {
		t.Fatalf("%+v %+v", d.Counts, d.Checklist)
	}
	if len(d.Usage7d) != 7 || d.RecentSyncs == nil || d.SyncErrors == nil {
		t.Fatalf("%+v", d)
	}
	if d.InstallCommand != "curl -fsSL https://hub.example.com/install.sh | sh -s -- --login" {
		t.Fatal(d.InstallCommand)
	}
}

func TestDashboardCounts(t *testing.T) {
	e := newEnv(t, "")
	now := time.Now().UnixMilli()
	e.exec(`INSERT INTO skills(id,name,source_type,created_at,updated_at) VALUES('s1','sk','upload',?,?)`, now, now)
	e.exec(`INSERT INTO mcp_servers(id,name,mode,transport,created_at,updated_at) VALUES('m1','mcp','gateway','http',?,?)`, now, now)
	e.exec(`INSERT INTO clients(id,name,token_hash,created_at) VALUES('c1','cl','h',?)`, now)
	dev := func(id string, seen, syncAt any, ok any, report any) {
		e.exec(`INSERT INTO devices(id,name,token_hash,created_at,last_seen_at,last_sync_at,last_sync_ok,last_report) VALUES(?,?,?,?,?,?,?,?)`,
			id, "dev-"+id, "th-"+id, now, seen, syncAt, ok, report)
	}
	dev("d1", now, now-1000, 1, nil)
	dev("d2", now-10*60*1000, now-5000, 0,
		`{"ok":false,"results":[{"kind":"skill","name":"a","action":"unchanged"},{"kind":"mcp","name":"b","action":"conflict","message":"foreign entry"}]}`)
	dev("d3", nil, nil, nil, nil)
	// usage: today (2 rows), 3 days ago (1 row), 9 days ago (excluded)
	ins := func(id string, ts int64, cost float64) {
		e.exec(`INSERT INTO usage(id,ts,model,cost) VALUES(?,?,?,?)`, id, ts, "m", cost)
	}
	ins("u1", now, 0.5)
	ins("u2", now, 0.25)
	ins("u3", now-3*24*3600*1000, 1)
	ins("u4", now-9*24*3600*1000, 100)

	d := e.dashboard()
	want := dashboard.Counts{Devices: 3, DevicesOnline: 1, Skills: 1, MCPs: 1, Clients: 1}
	if d.Counts != want {
		t.Fatalf("counts %+v", d.Counts)
	}
	if d.Checklist != (dashboard.Checklist{MCP: true, Skill: true, Device: true}) {
		t.Fatalf("%+v", d.Checklist)
	}
	if len(d.RecentSyncs) != 2 || d.RecentSyncs[0].DeviceID != "d1" || !d.RecentSyncs[0].OK ||
		d.RecentSyncs[1].DeviceID != "d2" || d.RecentSyncs[1].OK {
		t.Fatalf("recent %+v", d.RecentSyncs)
	}
	if len(d.SyncErrors) != 1 || d.SyncErrors[0].DeviceID != "d2" || d.SyncErrors[0].Message != "foreign entry" {
		t.Fatalf("errors %+v", d.SyncErrors)
	}
	if len(d.Usage7d) != 7 {
		t.Fatalf("usage %+v", d.Usage7d)
	}
	var reqs int
	var cost float64
	for _, u := range d.Usage7d {
		reqs += u.Requests
		cost += u.Cost
	}
	if reqs != 3 || cost != 1.75 {
		t.Fatalf("usage totals %d %v: %+v", reqs, cost, d.Usage7d)
	}
	if d.Usage7d[6].Day != time.Now().UTC().Format("2006-01-02") || d.Usage7d[6].Requests != 2 {
		t.Fatalf("last day %+v", d.Usage7d[6])
	}
}

func TestDashboardNoProvidersTable(t *testing.T) {
	e := newEnv(t, "")
	resp, body := e.do("GET", "/api/dashboard", "")
	if resp.StatusCode != 200 {
		t.Fatalf("status %d: %s", resp.StatusCode, body)
	}
	if !strings.Contains(body, `"aiAccounts":0`) || strings.Contains(body, `"providers"`) {
		t.Fatalf("body %s", body)
	}
}

func TestDashboardConflictsAndAssigned(t *testing.T) {
	e := newEnv(t, "")
	now := time.Now().UnixMilli()
	e.exec(`INSERT INTO devices(id,name,token_hash,created_at,last_sync_at,last_sync_ok,last_report) VALUES('d1','box','h',?,?,1,?)`, now, now,
		`{"ok":true,"results":[{"kind":"skill","name":"a","action":"conflict"},{"kind":"mcp","name":"b","action":"conflict"},{"kind":"mcp","name":"c","action":"unchanged"}]}`)
	d := e.dashboard()
	if len(d.RecentSyncs) != 1 || !d.RecentSyncs[0].OK || d.RecentSyncs[0].Conflicts != 2 {
		t.Errorf("%+v", d.RecentSyncs)
	}
	if d.Checklist.Assigned {
		t.Error("nothing is assigned yet")
	}
	// A profile no device uses does not count.
	e.exec(`INSERT INTO profiles(id,name,created_at) VALUES('p1','Work',?)`, now)
	e.exec(`INSERT INTO assignments(id,scope_kind,scope_id,harness,item_kind,item_id,effect) VALUES('a1','profile','p1','codex','aiproxy','','include')`)
	if e.dashboard().Checklist.Assigned {
		t.Error("unused profile counted")
	}
	e.exec(`UPDATE devices SET profile_id='p1' WHERE id='d1'`)
	if !e.dashboard().Checklist.Assigned {
		t.Error("assignment through the profile not seen")
	}
}
