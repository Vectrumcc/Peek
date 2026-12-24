package assign_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/johannSo/Peek/internal/protocol"
	"github.com/johannSo/Peek/internal/server"
	"github.com/johannSo/Peek/internal/server/assign"
)

type env struct {
	t      *testing.T
	s      *server.Server
	ts     *httptest.Server
	cookie *http.Cookie
}

func newEnv(t *testing.T) *env {
	t.Helper()
	s, err := server.New(server.Config{DataDir: t.TempDir(), DistFS: fstest.MapFS{"index.html": {Data: []byte("spa")}}})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(func() { ts.Close(); s.DB.SQL.Close() })
	e := &env{t: t, s: s, ts: ts}
	req, _ := http.NewRequest("POST", ts.URL+"/api/setup", strings.NewReader(`{"username":"owner","password":"supersecret","setupCode":"`+s.SetupCode()+`"}`))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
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

func (e *env) do(method, path, body string) (int, string) {
	e.t.Helper()
	req, _ := http.NewRequest(method, e.ts.URL+path, strings.NewReader(body))
	req.AddCookie(e.cookie)
	req.Header.Set("X-Requested-With", "peek")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func (e *env) exec(q string, args ...any) {
	e.t.Helper()
	if _, err := e.s.DB.SQL.Exec(q, args...); err != nil {
		e.t.Fatalf("%s: %v", q, err)
	}
}

func (e *env) device(id, profile string, harnesses ...string) {
	hs, _ := json.Marshal(harnesses)
	var prof any
	if profile != "" {
		prof = profile
	}
	e.exec(`INSERT INTO devices(id,name,harnesses,token_hash,profile_id,created_at) VALUES(?,?,?,?,?,1)`, id, id, string(hs), "th-"+id, prof)
}

func (e *env) skill(id string) {
	e.exec(`INSERT INTO skills(id,name,source_type,created_at,updated_at) VALUES(?,?,'upload',1,1)`, id, "name-"+id)
}

func (e *env) mcp(id string, enabled int) {
	e.exec(`INSERT INTO mcp_servers(id,name,mode,transport,enabled,created_at,updated_at) VALUES(?,?,'gateway','http',?,1,1)`, id, "name-"+id, enabled)
}

var seq int

func (e *env) assign(scope, scopeID, harness, kind, item, effect, pin string) {
	seq++
	var p any
	if pin != "" {
		p = pin
	}
	e.exec(`INSERT INTO assignments(id,scope_kind,scope_id,harness,item_kind,item_id,effect,pin_hash) VALUES(?,?,?,?,?,?,?,?)`,
		"a"+string(rune('a'+seq)), scope, scopeID, harness, kind, item, effect, p)
}

func (e *env) profile(id string) {
	e.exec(`INSERT INTO profiles(id,name,created_at) VALUES(?,?,1)`, id, "prof-"+id)
}

func (e *env) effective(dev string) map[protocol.Harness][]assign.Item {
	e.t.Helper()
	m, err := assign.Effective(context.Background(), e.s.DB, dev)
	if err != nil {
		e.t.Fatal(err)
	}
	return m
}

func ids(items []assign.Item) []string {
	out := []string{}
	for _, i := range items {
		out = append(out, i.Kind+":"+i.ID)
	}
	return out
}

func eq(a, b []string) bool { return strings.Join(a, ",") == strings.Join(b, ",") }

func TestProfileInclude(t *testing.T) {
	e := newEnv(t)
	e.profile("p1")
	e.skill("s1")
	e.mcp("m1", 1)
	e.device("d1", "p1", "claude-code")
	e.assign("profile", "p1", "claude-code", "skill", "s1", "include", "")
	e.assign("profile", "p1", "claude-code", "mcp", "m1", "include", "")
	e.assign("profile", "p1", "claude-code", "aiproxy", "", "include", "")
	got := ids(e.effective("d1")[protocol.ClaudeCode])
	if !eq(got, []string{"aiproxy:", "mcp:m1", "skill:s1"}) {
		t.Fatalf("got %v", got)
	}
}

func TestDeviceExcludeOverridesProfile(t *testing.T) {
	e := newEnv(t)
	e.profile("p1")
	e.skill("s1")
	e.skill("s2")
	e.device("d1", "p1", "claude-code")
	e.assign("profile", "p1", "claude-code", "skill", "s1", "include", "")
	e.assign("profile", "p1", "claude-code", "skill", "s2", "include", "")
	e.assign("device", "d1", "claude-code", "skill", "s1", "exclude", "")
	got := ids(e.effective("d1")[protocol.ClaudeCode])
	if !eq(got, []string{"skill:s2"}) {
		t.Fatalf("got %v", got)
	}
}

func TestDeviceIncludeWithoutProfile(t *testing.T) {
	e := newEnv(t)
	e.skill("s1")
	e.device("d1", "", "codex")
	e.assign("device", "d1", "codex", "skill", "s1", "include", "")
	got := ids(e.effective("d1")[protocol.Codex])
	if !eq(got, []string{"skill:s1"}) {
		t.Fatalf("got %v", got)
	}
}

func TestOnlyDetectedHarnesses(t *testing.T) {
	e := newEnv(t)
	e.skill("s1")
	e.device("d1", "", "codex")
	e.assign("device", "d1", "codex", "skill", "s1", "include", "")
	e.assign("device", "d1", "opencode", "skill", "s1", "include", "")
	eff := e.effective("d1")
	if len(eff) != 1 || len(eff[protocol.Codex]) != 1 {
		t.Fatalf("got %v", eff)
	}
	if _, ok := eff[protocol.OpenCode]; ok {
		t.Fatal("opencode must not be resolved")
	}
}

func TestDisabledMCPDropped(t *testing.T) {
	e := newEnv(t)
	e.mcp("m1", 0)
	e.mcp("m2", 1)
	e.device("d1", "", "codex")
	e.assign("device", "d1", "codex", "mcp", "m1", "include", "")
	e.assign("device", "d1", "codex", "mcp", "m2", "include", "")
	e.assign("device", "d1", "codex", "skill", "gone", "include", "")
	got := ids(e.effective("d1")[protocol.Codex])
	if !eq(got, []string{"mcp:m2"}) {
		t.Fatalf("got %v", got)
	}
	// DevicesWithItem still reports devices for a disabled item so they can be re-synced.
	devs, err := assign.DevicesWithItem(context.Background(), e.s.DB, "mcp", "m1")
	if err != nil || len(devs) != 1 {
		t.Fatalf("devs=%v err=%v", devs, err)
	}
}

func TestPinHashFromDeviceRow(t *testing.T) {
	e := newEnv(t)
	e.profile("p1")
	e.skill("s1")
	e.skill("s2")
	e.device("d1", "p1", "claude-code")
	e.assign("profile", "p1", "claude-code", "skill", "s1", "include", "")
	e.assign("profile", "p1", "claude-code", "skill", "s2", "include", "")
	e.assign("device", "d1", "claude-code", "skill", "s1", "include", "abc123")
	pins := map[string]string{}
	for _, it := range e.effective("d1")[protocol.ClaudeCode] {
		pins[it.ID] = it.PinHash
	}
	if pins["s1"] != "abc123" || pins["s2"] != "" {
		t.Fatalf("pins = %v", pins)
	}
}

func TestProfileWriteNotifiesDevices(t *testing.T) {
	e := newEnv(t)
	e.profile("p1")
	e.skill("s1")
	e.device("d1", "p1", "claude-code")
	e.device("d2", "p1", "codex")
	e.device("d3", "", "codex")
	c1, cancel1 := e.s.Events.Subscribe("d1")
	defer cancel1()
	c2, cancel2 := e.s.Events.Subscribe("d2")
	defer cancel2()
	c3, cancel3 := e.s.Events.Subscribe("d3")
	defer cancel3()

	code, body := e.do("PUT", "/api/profiles/p1/assignments", `{"harness":"claude-code","itemKind":"skill","itemId":"s1","effect":"include"}`)
	if code != 204 {
		t.Fatalf("put = %d %s", code, body)
	}
	for _, c := range []<-chan string{c1, c2} {
		select {
		case <-c:
		case <-time.After(time.Second):
			t.Fatal("profile device not notified")
		}
	}
	select {
	case <-c3:
		t.Fatal("device outside profile notified")
	default:
	}
	var n int
	e.s.DB.SQL.QueryRow(`SELECT COUNT(*) FROM activity WHERE kind='device' AND message LIKE 'turned on %'`).Scan(&n)
	if n != 1 {
		t.Fatalf("activity entries = %d", n)
	}
	// NotifyItem reaches the profile devices.
	assign.NotifyItem(context.Background(), e.s.Deps, "skill", "s1")
	select {
	case <-c1:
	case <-time.After(time.Second):
		t.Fatal("NotifyItem did not notify")
	}
}

func TestAssignmentValidationAndMatrix(t *testing.T) {
	e := newEnv(t)
	e.skill("s1")
	e.mcp("m1", 1)
	e.device("d1", "", "claude-code", "codex")

	for name, body := range map[string]string{
		"bad harness":  `{"harness":"x","itemKind":"skill","itemId":"s1","effect":"include"}`,
		"missing item": `{"harness":"codex","itemKind":"skill","itemId":"zz","effect":"include"}`,
		"pin on mcp":   `{"harness":"codex","itemKind":"mcp","itemId":"m1","effect":"include","pinHash":"h"}`,
		"aiproxy id":   `{"harness":"codex","itemKind":"aiproxy","itemId":"x","effect":"include"}`,
		"bad effect":   `{"harness":"codex","itemKind":"skill","itemId":"s1","effect":"nope"}`,
	} {
		if code, b := e.do("PUT", "/api/devices/d1/assignments", body); code != 400 {
			t.Errorf("%s: %d %s", name, code, b)
		}
	}
	e.profile("p1")
	if code, _ := e.do("PUT", "/api/profiles/p1/assignments", `{"harness":"codex","itemKind":"skill","itemId":"s1","effect":"exclude"}`); code != 400 {
		t.Errorf("profile exclude = %d", code)
	}
	if code, _ := e.do("PUT", "/api/profiles/p1/assignments", `{"harness":"codex","itemKind":"skill","itemId":"s1","effect":"include","pinHash":"h"}`); code != 400 {
		t.Errorf("profile pin = %d", code)
	}
	if code, _ := e.do("PUT", "/api/devices/nope/assignments", `{}`); code != 404 {
		t.Errorf("unknown device = %d", code)
	}

	if code, b := e.do("PUT", "/api/devices/d1/assignments", `{"harness":"codex","itemKind":"skill","itemId":"s1","effect":"include","pinHash":"pp"}`); code != 204 {
		t.Fatalf("put = %d %s", code, b)
	}
	if code, b := e.do("PUT", "/api/devices/d1/assignments", `{"harness":"claude-code","itemKind":"mcp","itemId":"m1","effect":"exclude"}`); code != 204 {
		t.Fatalf("put = %d %s", code, b)
	}
	code, body := e.do("GET", "/api/devices/d1/matrix", "")
	if code != 200 {
		t.Fatalf("matrix = %d %s", code, body)
	}
	var m assign.MatrixResponse
	if err := json.Unmarshal([]byte(body), &m); err != nil {
		t.Fatal(err)
	}
	if len(m.Harnesses) != 2 || len(m.Rows) != 3 {
		t.Fatalf("matrix = %s", body)
	}
	if c := m.Rows[0].Cells[protocol.Codex]; !c.Effective || c.Source != "device" || c.Effect != "include" || c.PinHash != "pp" {
		t.Errorf("skill cell = %+v", c)
	}
	if c := m.Rows[1].Cells[protocol.ClaudeCode]; c.Effective || c.Effect != "exclude" || c.Source != "device" {
		t.Errorf("mcp cell = %+v", c)
	}
	if r := m.Rows[2]; r.ItemKind != "aiproxy" || r.ItemID != "" || r.Name != "AI proxy" || r.Cells[protocol.Codex].Effect != "inherit" {
		t.Errorf("aiproxy row = %+v", r)
	}
	// inherit deletes the row
	e.do("PUT", "/api/devices/d1/assignments", `{"harness":"codex","itemKind":"skill","itemId":"s1","effect":"inherit"}`)
	var n int
	e.s.DB.SQL.QueryRow(`SELECT COUNT(*) FROM assignments WHERE scope_id='d1' AND item_kind='skill'`).Scan(&n)
	if n != 0 {
		t.Errorf("inherit left %d rows", n)
	}
}

func TestInheritOnDeletedItemIs404(t *testing.T) {
	e := newEnv(t)
	e.skill("s1")
	e.device("d1", "", "codex")
	e.exec(`DELETE FROM skills WHERE id='s1'`)
	code, body := e.do("PUT", "/api/devices/d1/assignments", `{"harness":"codex","itemKind":"skill","itemId":"s1","effect":"inherit"}`)
	if code != 404 || !strings.Contains(body, "deleted") {
		t.Fatalf("got %d %s", code, body)
	}
}

func TestAssignmentValidationDBErrorIs500(t *testing.T) {
	e := newEnv(t)
	e.device("d1", "", "codex")
	e.exec(`ALTER TABLE skills RENAME TO skills_gone`) // the item lookup now fails with a scan error
	code, body := e.do("PUT", "/api/devices/d1/assignments", `{"harness":"codex","itemKind":"skill","itemId":"s1","effect":"include"}`)
	if code != 500 || strings.Contains(body, "skills") {
		t.Fatalf("got %d %s", code, body)
	}
}

func TestDevicesWithItemHonoursExclude(t *testing.T) {
	e := newEnv(t)
	e.profile("p1")
	e.skill("s1")
	e.device("d1", "p1", "claude-code")
	e.device("d2", "p1", "claude-code")
	e.device("d3", "", "claude-code")
	e.assign("profile", "p1", "claude-code", "skill", "s1", "include", "")
	e.assign("device", "d1", "claude-code", "skill", "s1", "exclude", "") // d1 opts out of the profile's include
	e.assign("device", "d3", "claude-code", "skill", "s1", "include", "")
	devs, err := assign.DevicesWithItem(context.Background(), e.s.DB, "skill", "s1")
	if err != nil {
		t.Fatal(err)
	}
	if !eq(devs, []string{"d2", "d3"}) {
		t.Fatalf("got %v, want [d2 d3]", devs)
	}
}

func TestProfilesCRUD(t *testing.T) {
	e := newEnv(t)
	code, body := e.do("POST", "/api/profiles", `{"name":"work"}`)
	if code != 201 {
		t.Fatalf("create = %d %s", code, body)
	}
	var p assign.Profile
	json.Unmarshal([]byte(body), &p)
	if p.Name != "work" || p.ID == "" || p.CreatedAt == 0 {
		t.Fatalf("profile = %+v", p)
	}
	if code, _ := e.do("POST", "/api/profiles", `{"name":"work"}`); code != 409 {
		t.Errorf("dup create = %d", code)
	}
	_, b2 := e.do("POST", "/api/profiles", `{"name":"home"}`)
	var p2 assign.Profile
	json.Unmarshal([]byte(b2), &p2)
	if code, _ := e.do("PATCH", "/api/profiles/"+p2.ID, `{"name":"work"}`); code != 409 {
		t.Errorf("dup rename = %d", code)
	}
	if code, b := e.do("PATCH", "/api/profiles/"+p2.ID, `{"name":"play"}`); code != 200 || !strings.Contains(b, `"play"`) {
		t.Errorf("rename = %d %s", code, b)
	}
	e.skill("s1")
	e.device("d1", p.ID, "codex")
	e.assign("profile", p.ID, "codex", "skill", "s1", "include", "")
	_, lb := e.do("GET", "/api/profiles", "")
	if !strings.Contains(lb, `"deviceCount":1`) {
		t.Errorf("list = %s", lb)
	}
	ch, cancel := e.s.Events.Subscribe("d1")
	defer cancel()
	if code, _ := e.do("DELETE", "/api/profiles/"+p.ID, ""); code != 204 {
		t.Fatalf("delete = %d", code)
	}
	select {
	case <-ch:
	case <-time.After(time.Second):
		t.Fatal("device not notified on profile delete")
	}
	var prof *string
	e.s.DB.SQL.QueryRow(`SELECT profile_id FROM devices WHERE id='d1'`).Scan(&prof)
	var n int
	e.s.DB.SQL.QueryRow(`SELECT COUNT(*) FROM assignments WHERE scope_kind='profile'`).Scan(&n)
	if prof != nil || n != 0 {
		t.Errorf("profile_id=%v assignments=%d", prof, n)
	}
	if code, _ := e.do("GET", "/api/profiles/"+p.ID, ""); code != 404 {
		t.Errorf("get deleted = %d", code)
	}
	// profile matrix
	code, mb := e.do("GET", "/api/profiles/"+p2.ID+"/matrix", "")
	var m assign.MatrixResponse
	json.Unmarshal([]byte(mb), &m)
	if code != 200 || len(m.Harnesses) != 3 || len(m.Rows) != 2 {
		t.Errorf("profile matrix = %d %s", code, mb)
	}
}

func TestTargets(t *testing.T) {
	e := newEnv(t)
	e.exec(`INSERT INTO profiles(id,name,created_at) VALUES('p1','Work',1)`)
	e.device("d1", "p1", "claude-code", "codex")
	e.device("d2", "", "codex")
	e.skill("s1")
	put := func(path, harness, effect string) {
		t.Helper()
		if code, b := e.do("PUT", path, `{"harness":"`+harness+`","itemKind":"skill","itemId":"s1","effect":"`+effect+`"}`); code != 204 {
			t.Fatalf("%d %s", code, b)
		}
	}
	put("/api/profiles/p1/assignments", "codex", "include")
	put("/api/devices/d1/assignments", "claude-code", "include")
	put("/api/devices/d1/assignments", "codex", "exclude")

	code, body := e.do("GET", "/api/assignments/skill/s1", "")
	var ts []assign.Target
	if err := json.Unmarshal([]byte(body), &ts); code != 200 || err != nil || len(ts) != 3 {
		t.Fatalf("%d %s", code, body)
	}
	if p := ts[0]; p.Scope != "profile" || p.Name != "Work" || len(p.Cells) != 3 || !p.Cells[protocol.Codex].Effective {
		t.Errorf("profile %+v", p)
	}
	d1 := ts[1]
	if c := d1.Cells[protocol.Codex]; d1.Profile != "Work" || c.Effective || !c.Inherited || c.Effect != "exclude" {
		t.Errorf("d1 %+v", d1)
	}
	if c := d1.Cells[protocol.ClaudeCode]; !c.Effective || c.Inherited {
		t.Errorf("d1 claude %+v", c)
	}
	if d2 := ts[2]; d2.ID != "d2" || d2.Profile != "" || len(d2.Cells) != 1 || d2.Cells[protocol.Codex].Effective {
		t.Errorf("d2 %+v", d2)
	}
	if code, _ := e.do("GET", "/api/assignments/skill/nope", ""); code != 404 {
		t.Errorf("unknown item: %d", code)
	}
	if code, _ := e.do("GET", "/api/assignments/bogus/s1", ""); code != 400 {
		t.Errorf("unknown kind: %d", code)
	}

	// The activity log names the item instead of its ID.
	var msg string
	e.s.DB.SQL.QueryRow(`SELECT message FROM activity WHERE subject='d1' AND message LIKE 'turned on%'`).Scan(&msg)
	if msg != "turned on skill name-s1 for Claude Code" {
		t.Errorf("activity %q", msg)
	}
}
