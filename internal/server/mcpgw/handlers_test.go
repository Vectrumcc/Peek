package mcpgw_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

type mcpJSON struct {
	ID            string            `json:"id"`
	Name          string            `json:"name"`
	Mode          string            `json:"mode"`
	Transport     string            `json:"transport"`
	Command       string            `json:"command"`
	Args          []string          `json:"args"`
	Env           map[string]string `json:"env"`
	URL           string            `json:"url"`
	Headers       map[string]string `json:"headers"`
	Enabled       bool              `json:"enabled"`
	DisabledTools []string          `json:"disabledTools"`
	Tools         []struct {
		Name        string `json:"name"`
		Description string `json:"description"`
	} `json:"tools"`
	Status    string `json:"status"`
	LastError string `json:"lastError"`
	UsedBy    struct {
		Devices int `json:"devices"`
		Clients int `json:"clients"`
	} `json:"usedBy"`
}

const mask = "••••"

func jsonStr(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func (e *env) storedMap(id, col string) map[string]string {
	e.t.Helper()
	var enc string
	e.s.DB.SQL.QueryRow(`SELECT `+col+` FROM mcp_servers WHERE id=?`, id).Scan(&enc)
	m := map[string]string{}
	if enc != "" {
		if err := e.s.Box.OpenJSON(enc, &m); err != nil {
			e.t.Fatal(err)
		}
	}
	return m
}

func TestImportJSONBothShapes(t *testing.T) {
	e := newEnv(t)
	e.addServer("taken", "stdio", "/nonexistent/x", nil, nil, "", nil)

	wrapped := `{"mcpServers":{
		"files":{"command":"/nonexistent/fs","args":["--root","/tmp"],"env":{"TOKEN":"t1"}},
		"Remote API":{"type":"http","url":"http://127.0.0.1:1/mcp","headers":{"Authorization":"Bearer h"}},
		"old":{"type":"sse","url":"http://127.0.0.1:1/sse"},
		"aihead":{"command":"x"},
		"taken":{"command":"x"},
		"broken":{"command":42},
		"nothing":{}
	}}`
	var res struct {
		Created []mcpJSON `json:"created"`
		Skipped []struct {
			Name   string `json:"name"`
			Reason string `json:"reason"`
		} `json:"skipped"`
		Renamed []struct {
			From string `json:"from"`
			To   string `json:"to"`
		} `json:"renamed"`
	}
	e.json("POST", "/api/mcp/import-json", jsonStr(map[string]string{"json": wrapped}), 200, &res)
	byName := map[string]mcpJSON{}
	for _, c := range res.Created {
		byName[c.Name] = c
	}
	if len(res.Created) != 2 {
		t.Fatalf("created = %+v", res.Created)
	}
	f := byName["files"]
	if f.Transport != "stdio" || f.Mode != "remote" || f.Command != "/nonexistent/fs" ||
		strings.Join(f.Args, " ") != "--root /tmp" || f.Env["TOKEN"] != mask || !f.Enabled {
		t.Fatalf("files = %+v", f)
	}
	r := byName["remote-api"]
	if r.Transport != "http" || r.Mode != "remote" || r.URL != "http://127.0.0.1:1/mcp" || r.Headers["Authorization"] != mask {
		t.Fatalf("remote-api = %+v", r)
	}
	if len(res.Renamed) != 1 || res.Renamed[0].From != "Remote API" || res.Renamed[0].To != "remote-api" {
		t.Fatalf("renamed = %+v", res.Renamed)
	}
	reasons := map[string]string{}
	for _, s := range res.Skipped {
		reasons[s.Name] = s.Reason
	}
	if len(res.Skipped) != 5 || !strings.Contains(reasons["old"], "SSE") || !strings.Contains(reasons["aihead"], "reserved") ||
		!strings.Contains(reasons["taken"], "exists") || reasons["broken"] == "" || reasons["nothing"] == "" {
		t.Fatalf("skipped = %+v", res.Skipped)
	}
	if got := e.storedMap(f.ID, "env_enc"); got["TOKEN"] != "t1" {
		t.Fatalf("stored env = %v", got)
	}

	// Bare map shape.
	bare := `{"bare-one":{"command":"/nonexistent/b"},"bare-two":{"url":"http://127.0.0.1:1/mcp2"}}`
	res.Created, res.Skipped, res.Renamed = nil, nil, nil
	e.json("POST", "/api/mcp/import-json", jsonStr(map[string]string{"json": bare}), 200, &res)
	if len(res.Created) != 2 || len(res.Skipped) != 0 {
		t.Fatalf("bare import = %+v", res)
	}
	for _, c := range res.Created {
		if (c.Name == "bare-one") != (c.Transport == "stdio") {
			t.Fatalf("bare transport = %+v", c)
		}
	}

	e.json("POST", "/api/mcp/import-json", jsonStr(map[string]string{"json": "not json"}), 400, nil)
	e.json("POST", "/api/mcp/import-json", jsonStr(map[string]string{"json": "[1,2]"}), 400, nil)
}

func TestSecretsMaskedAndPreserved(t *testing.T) {
	e := newEnv(t)
	var c mcpJSON
	e.json("POST", "/api/mcp", `{"name":"svc","mode":"local","transport":"stdio","command":"npx","args":["-y","svc"],
		"env":{"A":"one","B":"two"}}`, 201, &c)
	if c.Env["A"] != mask || c.Env["B"] != mask || !c.Enabled || c.Status != "unknown" {
		t.Fatalf("created = %+v", c)
	}
	var g mcpJSON
	body := e.json("GET", "/api/mcp/"+c.ID, "", 200, &g)
	if strings.Contains(body, "one") || strings.Contains(body, "two") {
		t.Fatalf("secret leaked: %s", body)
	}
	var list []mcpJSON
	body = e.json("GET", "/api/mcp", "", 200, &list)
	if len(list) != 1 || strings.Contains(body, "two") {
		t.Fatalf("list = %s", body)
	}

	// Masked value kept, absent key deleted, new key added.
	e.json("PATCH", "/api/mcp/"+c.ID, `{"env":{"A":"••••","C":"three"}}`, 200, &g)
	if got := e.storedMap(c.ID, "env_enc"); len(got) != 2 || got["A"] != "one" || got["C"] != "three" {
		t.Fatalf("stored env = %v", got)
	}
	// PATCH without env leaves it alone.
	e.json("PATCH", "/api/mcp/"+c.ID, `{"args":["svc"]}`, 200, &g)
	if got := e.storedMap(c.ID, "env_enc"); got["A"] != "one" || strings.Join(g.Args, ",") != "svc" {
		t.Fatalf("stored env = %v args=%v", got, g.Args)
	}

	// Headers on an http server.
	var h mcpJSON
	e.json("POST", "/api/mcp", `{"name":"web","mode":"local","transport":"http","url":"https://x.test/mcp",
		"headers":{"Authorization":"Bearer abc","X-Org":"o"}}`, 201, &h)
	if h.Headers["Authorization"] != mask {
		t.Fatalf("headers = %v", h.Headers)
	}
	e.json("PATCH", "/api/mcp/"+h.ID, `{"headers":{"Authorization":"••••"}}`, 200, nil)
	if got := e.storedMap(h.ID, "headers_enc"); len(got) != 1 || got["Authorization"] != "Bearer abc" {
		t.Fatalf("stored headers = %v", got)
	}
	e.json("PATCH", "/api/mcp/"+h.ID, `{"headers":{"Authorization":"Bearer new"}}`, 200, nil)
	if got := e.storedMap(h.ID, "headers_enc"); got["Authorization"] != "Bearer new" {
		t.Fatalf("stored headers = %v", got)
	}
}

func TestMCPValidation(t *testing.T) {
	e := newEnv(t)
	for _, body := range []string{
		`{"name":"aihead","mode":"remote","transport":"stdio","command":"x"}`,
		`{"name":"Bad Name","mode":"remote","transport":"stdio","command":"x"}`,
		`{"name":"a","mode":"remote","transport":"stdio"}`,
		`{"name":"a","mode":"remote","transport":"http","url":"ftp://x"}`,
		`{"name":"a","mode":"remote","transport":"http"}`,
		`{"name":"a","mode":"weird","transport":"stdio","command":"x"}`,
		`{"name":"a","mode":"remote","transport":"sse","url":"http://x"}`,
	} {
		e.json("POST", "/api/mcp", body, 400, nil)
	}
	var c mcpJSON
	e.json("POST", "/api/mcp", `{"name":"a","mode":"local","transport":"stdio","command":"x"}`, 201, &c)
	e.json("POST", "/api/mcp", `{"name":"a","mode":"local","transport":"stdio","command":"x"}`, 409, nil)
	e.json("PATCH", "/api/mcp/"+c.ID, `{"name":"aihead"}`, 400, nil)
	e.json("PATCH", "/api/mcp/"+c.ID, `{"transport":"http"}`, 400, nil) // http needs url
	e.json("PATCH", "/api/mcp/nope", `{"enabled":false}`, 404, nil)
	// local servers are never tested by the hub
	e.json("POST", "/api/mcp/"+c.ID+"/test", ``, 409, nil)
}

func TestTestToolsUsedByAndDelete(t *testing.T) {
	e := newEnv(t)
	var c mcpJSON
	e.json("POST", "/api/mcp", jsonStr(map[string]any{"name": "fake", "mode": "remote", "transport": "stdio",
		"command": stdioFake}), 201, &c)

	var tr struct {
		Tools []struct {
			Name        string `json:"name"`
			Description string `json:"description"`
		} `json:"tools"`
	}
	e.json("POST", "/api/mcp/"+c.ID+"/test", ``, 200, &tr)
	if len(tr.Tools) != 4 || tr.Tools[0].Description == "" {
		t.Fatalf("test = %+v", tr)
	}
	var g mcpJSON
	e.json("GET", "/api/mcp/"+c.ID, "", 200, &g)
	if g.Status != "ok" || len(g.Tools) != 4 {
		t.Fatalf("after test = %+v", g)
	}

	changed := make(chan string, 8)
	e.s.MCP.OnToolsChanged(func(id string) { changed <- id })
	e.json("PUT", "/api/mcp/"+c.ID+"/tools", `{"disabledTools":["add","add","grow"]}`, 200, &g)
	if strings.Join(g.DisabledTools, ",") != "add,grow" {
		t.Fatalf("disabledTools = %v", g.DisabledTools)
	}
	select {
	case id := <-changed:
		if id != c.ID {
			t.Fatalf("changed = %s", id)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("OnToolsChanged not fired by PUT tools")
	}

	// usedBy: one device via assignment, one client.
	e.exec(`INSERT INTO devices(id,name,token_hash,harnesses,created_at) VALUES('d1','laptop','h1','["claude-code"]',1)`)
	e.exec(`INSERT INTO assignments(id,scope_kind,scope_id,harness,item_kind,item_id,effect) VALUES('a1','device','d1','claude-code','mcp',?,'include')`, c.ID)
	e.exec(`INSERT INTO clients(id,name,token_hash,created_at) VALUES('c1','ci','h2',1)`)
	e.exec(`INSERT INTO client_mcp(client_id,mcp_id) VALUES('c1',?)`, c.ID)
	e.json("GET", "/api/mcp/"+c.ID, "", 200, &g)
	if g.UsedBy.Devices != 1 || g.UsedBy.Clients != 1 {
		t.Fatalf("usedBy = %+v", g.UsedBy)
	}

	// Delete notifies the device and removes dependent rows.
	ch, cancel := e.s.Events.Subscribe("d1")
	defer cancel()
	e.json("DELETE", "/api/mcp/"+c.ID, "", 204, nil)
	select {
	case <-ch:
	case <-time.After(2 * time.Second):
		t.Fatal("device not notified on delete")
	}
	var n int
	e.s.DB.SQL.QueryRow(`SELECT (SELECT COUNT(*) FROM assignments WHERE item_id=?)+(SELECT COUNT(*) FROM client_mcp WHERE mcp_id=?)+(SELECT COUNT(*) FROM mcp_servers WHERE id=?)`,
		c.ID, c.ID, c.ID).Scan(&n)
	if n != 0 {
		t.Fatalf("%d rows left", n)
	}
	e.json("GET", "/api/mcp/"+c.ID, "", 404, nil)
	var acts int
	e.s.DB.SQL.QueryRow(`SELECT COUNT(*) FROM activity WHERE kind='mcp'`).Scan(&acts)
	if acts < 3 {
		t.Fatalf("activity entries = %d", acts)
	}
}

func TestPatchDisableNotifiesDevices(t *testing.T) {
	e := newEnv(t)
	var c mcpJSON
	e.json("POST", "/api/mcp", `{"name":"svc","mode":"local","transport":"stdio","command":"x"}`, 201, &c)
	e.exec(`INSERT INTO devices(id,name,token_hash,harnesses,created_at) VALUES('d1','laptop','h1','["claude-code"]',1)`)
	e.exec(`INSERT INTO assignments(id,scope_kind,scope_id,harness,item_kind,item_id,effect) VALUES('a1','device','d1','claude-code','mcp',?,'include')`, c.ID)
	ch, cancel := e.s.Events.Subscribe("d1")
	defer cancel()
	var g mcpJSON
	e.json("PATCH", "/api/mcp/"+c.ID, `{"enabled":false}`, 200, &g)
	if g.Enabled {
		t.Fatal("still enabled")
	}
	select {
	case <-ch:
	case <-time.After(2 * time.Second):
		t.Fatal("device not notified on disable")
	}
}
