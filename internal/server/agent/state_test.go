package agent_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/johannSo/ai-head/internal/protocol"
	"github.com/johannSo/ai-head/internal/server"
	"github.com/johannSo/ai-head/internal/server/crypto"
	"github.com/johannSo/ai-head/internal/server/skills"
	"github.com/johannSo/ai-head/internal/server/store"
	"github.com/johannSo/ai-head/internal/skillpack"
)

type env struct {
	t     *testing.T
	s     *server.Server
	ts    *httptest.Server
	devID string
	tok   string
}

func newEnv(t *testing.T) *env {
	t.Helper()
	s, err := server.New(server.Config{DataDir: t.TempDir(), PublicURL: "http://hub.test",
		DistFS: fstest.MapFS{"index.html": {Data: []byte("spa")}}})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(func() { ts.Close(); s.DB.SQL.Close() })
	e := &env{t: t, s: s, ts: ts, devID: "dev1", tok: "aih_dev_testtoken"}
	e.exec(`INSERT INTO devices(id,name,token_hash,harnesses,created_at) VALUES(?,?,?,?,1)`,
		e.devID, "laptop", crypto.HashToken(e.tok), `["claude-code","codex"]`)
	return e
}

func (e *env) exec(q string, args ...any) {
	e.t.Helper()
	if _, err := e.s.DB.SQL.Exec(q, args...); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) req(method, path string, body []byte) (*http.Response, []byte) {
	e.t.Helper()
	req, _ := http.NewRequest(method, e.ts.URL+path, bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+e.tok)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, b
}

func (e *env) state() protocol.DesiredState {
	e.t.Helper()
	resp, b := e.req("GET", "/api/agent/state", nil)
	if resp.StatusCode != 200 {
		e.t.Fatalf("state = %d %s", resp.StatusCode, b)
	}
	var st protocol.DesiredState
	if err := json.Unmarshal(b, &st); err != nil {
		e.t.Fatal(err)
	}
	return st
}

func (e *env) assignItem(harness, kind, id, pin string) {
	e.exec(`INSERT INTO assignments(id,scope_kind,scope_id,harness,item_kind,item_id,effect,pin_hash) VALUES(?,?,?,?,?,?,?,NULLIF(?,''))`,
		store.NewID(), "device", e.devID, harness, kind, id, "include", pin)
}

func (e *env) addMCP(id, name, mode, transport, command, url string, env, hdr map[string]string) {
	var envEnc, hdrEnc string
	if env != nil {
		envEnc, _ = e.s.Box.SealJSON(env)
	}
	if hdr != nil {
		hdrEnc, _ = e.s.Box.SealJSON(hdr)
	}
	e.exec(`INSERT INTO mcp_servers(id,name,mode,transport,command,args,env_enc,url,headers_enc,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?,1,1)`,
		id, name, mode, transport, command, `["-y","pkg"]`, envEnc, url, hdrEnc)
}

func (e *env) addSkill(name string) *skills.Skill {
	e.t.Helper()
	sk, err := skills.NewService(e.s.Deps).Create(context.Background(),
		skills.CreateParams{Name: name, SourceType: skills.SourceUpload}, skillFiles(name))
	if err != nil {
		e.t.Fatal(err)
	}
	return sk
}

func skillFiles(name string) map[string]skills.File {
	return map[string]skills.File{"SKILL.md": {Data: []byte("---\nname: " + name + "\ndescription: d\n---\nbody\n"), Mode: 0o644}}
}

func TestStateLocalMCPRawEntry(t *testing.T) {
	e := newEnv(t)
	e.addMCP("m1", "fs", "local", "stdio", "npx", "", map[string]string{"TOKEN": "s3cret"}, nil)
	e.addMCP("m2", "docs", "local", "http", "", "https://docs.example/mcp", nil, map[string]string{"X-Key": "k"})
	e.assignItem("claude-code", "mcp", "m1", "")
	e.assignItem("claude-code", "mcp", "m2", "")
	sk := e.addSkill("alpha")
	e.assignItem("claude-code", "skill", sk.ID, "")
	st := e.state()
	cc := st.Harnesses[protocol.ClaudeCode]
	if len(cc.MCP) != 2 || cc.MCP[0].Name != "docs" || cc.MCP[1].Name != "fs" {
		t.Fatalf("mcp = %+v", cc.MCP)
	}
	if cc.MCP[0].Type != "http" || cc.MCP[0].URL != "https://docs.example/mcp" || cc.MCP[0].Headers["X-Key"] != "k" {
		t.Fatalf("http entry = %+v", cc.MCP[0])
	}
	fs := cc.MCP[1]
	if fs.Type != "stdio" || fs.Command != "npx" || len(fs.Args) != 2 || fs.Env["TOKEN"] != "s3cret" {
		t.Fatalf("stdio entry = %+v", fs)
	}
	if len(cc.Skills) != 1 || cc.Skills[0].Name != "alpha" || cc.Skills[0].Hash != sk.CurrentHash ||
		cc.Skills[0].URL != "http://hub.test/api/agent/skills/alpha/"+sk.CurrentHash+".tar.gz" {
		t.Fatalf("skills = %+v", cc.Skills)
	}
	// every detected harness is present, with non-nil empty slices
	_, b := e.req("GET", "/api/agent/state", nil)
	if !strings.Contains(string(b), `"codex":{"skills":[],"mcp":[]}`) {
		t.Fatalf("codex entry: %s", b)
	}
	if _, ok := st.Harnesses[protocol.OpenCode]; ok {
		t.Fatal("undetected harness present")
	}
}

func TestStateRemoteMCPsCollapseToGatewayEntry(t *testing.T) {
	e := newEnv(t)
	e.addMCP("m1", "gh", "remote", "http", "", "https://gh/mcp", nil, nil)
	e.addMCP("m2", "jira", "remote", "http", "", "https://jira/mcp", nil, nil)
	e.addMCP("m3", "fs", "local", "stdio", "npx", "", nil, nil)
	for _, id := range []string{"m1", "m2", "m3"} {
		e.assignItem("claude-code", "mcp", id, "")
	}
	e.assignItem("claude-code", "aiproxy", "", "")
	cc := e.state().Harnesses[protocol.ClaudeCode]
	if len(cc.MCP) != 2 || cc.MCP[0].Name != "aihead" || cc.MCP[1].Name != "fs" {
		t.Fatalf("mcp = %+v", cc.MCP)
	}
	g := cc.MCP[0]
	if g.Type != "http" || g.URL != "http://hub.test/mcp" || !strings.HasPrefix(g.Headers["Authorization"], "Bearer aih_mcp_") {
		t.Fatalf("gateway = %+v", g)
	}
	if cc.AIProxy == nil || cc.AIProxy.BaseURL != "http://hub.test" || !strings.HasPrefix(cc.AIProxy.APIKey, "aih_key_") {
		t.Fatalf("aiproxy = %+v", cc.AIProxy)
	}
	// stable across calls
	if again := e.state().Harnesses[protocol.ClaudeCode]; again.MCP[0].Headers["Authorization"] != g.Headers["Authorization"] {
		t.Fatal("token changed")
	}
}

func TestStateRevisionStable(t *testing.T) {
	e := newEnv(t)
	e.addMCP("m1", "fs", "local", "stdio", "npx", "", map[string]string{"A": "1", "B": "2"}, nil)
	e.assignItem("claude-code", "mcp", "m1", "")
	a, b := e.state(), e.state()
	if a.Revision == "" || a.Revision != b.Revision {
		t.Fatalf("revisions %q %q", a.Revision, b.Revision)
	}
	e.addMCP("m2", "other", "local", "stdio", "x", "", nil, nil)
	e.assignItem("codex", "mcp", "m2", "")
	if c := e.state(); c.Revision == a.Revision {
		t.Fatal("revision did not change")
	}
}

func TestSkillDownloadHashMismatch404(t *testing.T) {
	e := newEnv(t)
	sk := e.addSkill("alpha")
	other := e.addSkill("beta")
	e.assignItem("claude-code", "skill", sk.ID, "")
	path := "/api/agent/skills/alpha/" + sk.CurrentHash + ".tar.gz"
	resp, b := e.req("GET", path, nil)
	if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "application/gzip" || len(b) == 0 {
		t.Fatalf("ok download = %d %q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	if resp, _ := e.req("GET", "/api/agent/skills/alpha/deadbeef.tar.gz", nil); resp.StatusCode != 404 {
		t.Fatalf("wrong hash = %d", resp.StatusCode)
	}
	if resp, _ := e.req("GET", "/api/agent/skills/beta/"+other.CurrentHash+".tar.gz", nil); resp.StatusCode != 404 {
		t.Fatalf("unassigned = %d", resp.StatusCode)
	}
	// pinned to an old hash: only the pinned hash is served
	e.exec(`UPDATE assignments SET pin_hash='oldhash'`)
	if resp, _ := e.req("GET", path, nil); resp.StatusCode != 404 {
		t.Fatalf("current while pinned = %d", resp.StatusCode)
	}
}

func readEvent(t *testing.T, br *bufio.Reader) string {
	t.Helper()
	done := make(chan string, 1)
	go func() {
		for {
			line, err := br.ReadString('\n')
			if err != nil {
				done <- "EOF"
				return
			}
			if ev, ok := strings.CutPrefix(line, "event: "); ok {
				done <- strings.TrimSpace(ev)
				return
			}
		}
	}()
	select {
	case ev := <-done:
		return ev
	case <-time.After(3 * time.Second):
		t.Fatal("timeout waiting for event")
		return ""
	}
}

func TestSSEInitialEventAndNotify(t *testing.T) {
	e := newEnv(t)
	req, _ := http.NewRequest("GET", e.ts.URL+"/api/agent/events", nil)
	req.Header.Set("Authorization", "Bearer "+e.tok)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("ct = %q", resp.Header.Get("Content-Type"))
	}
	br := bufio.NewReader(resp.Body)
	if ev := readEvent(t, br); ev != "state-changed" {
		t.Fatalf("first event = %q", ev)
	}
	e.s.Events.Notify(e.devID)
	if ev := readEvent(t, br); ev != "state-changed" {
		t.Fatalf("after notify = %q", ev)
	}
	// revoking the device ends the stream
	e.exec(`DELETE FROM devices WHERE id=?`, e.devID)
	e.s.Events.Notify(e.devID)
	if ev := readEvent(t, br); ev != "EOF" {
		t.Fatalf("after revoke = %q", ev)
	}
}

func TestReportStoresAndLogs(t *testing.T) {
	e := newEnv(t)
	rep := protocol.SyncReport{Revision: "r", OK: false, Harnesses: []protocol.Harness{"claude-code", "opencode"}, CLIVersion: "9.9.9",
		Results: []protocol.ItemResult{{Harness: "claude-code", Kind: "skill", Name: "a", Action: "installed"}}}
	b, _ := json.Marshal(rep)
	sub, cancel := e.s.Events.Subscribe(e.devID)
	defer cancel()
	if resp, body := e.req("POST", "/api/agent/report", b); resp.StatusCode != 204 {
		t.Fatalf("report = %d %s", resp.StatusCode, body)
	}
	select {
	case <-sub: // harnesses changed
	case <-time.After(time.Second):
		t.Fatal("no notify on harness change")
	}
	var hs, ver string
	var ok int
	var report string
	e.s.DB.SQL.QueryRow(`SELECT harnesses, cli_version, last_sync_ok, last_report FROM devices WHERE id=?`, e.devID).Scan(&hs, &ver, &ok, &report)
	if hs != `["claude-code","opencode"]` || ver != "9.9.9" || ok != 0 || !strings.Contains(report, `"revision":"r"`) {
		t.Fatalf("stored %s %s %d %s", hs, ver, ok, report)
	}
	count := func() int {
		var n int
		e.s.DB.SQL.QueryRow(`SELECT COUNT(*) FROM activity WHERE kind='sync'`).Scan(&n)
		return n
	}
	if count() != 1 {
		t.Fatalf("activity = %d", count())
	}
	rep.Results[0].Action = "unchanged"
	rep.OK = true
	b, _ = json.Marshal(rep)
	e.req("POST", "/api/agent/report", b)
	if count() != 1 {
		t.Fatal("unchanged report logged")
	}
}

func tarGz(t *testing.T, name string) []byte {
	t.Helper()
	b, _, err := skillpack.Pack(skillFiles(name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestImportSkipsExisting(t *testing.T) {
	e := newEnv(t)
	e.addSkill("have")
	e.addMCP("m1", "taken", "local", "stdio", "x", "", nil, nil)
	req := protocol.ImportRequest{
		Skills: []protocol.ImportSkill{{Name: "have", TarGz: tarGz(t, "have")}, {Name: "fresh", TarGz: tarGz(t, "fresh")}},
		MCPs: []protocol.ImportMCP{
			{Harness: "claude-code", Entry: protocol.MCPEntry{Name: "taken", Type: "stdio", Command: "x"}},
			{Harness: "claude-code", Entry: protocol.MCPEntry{Name: "newone", Type: "stdio", Command: "npx", Args: []string{"a"}, Env: map[string]string{"K": "v"}}},
			{Harness: "codex", Entry: protocol.MCPEntry{Name: "web", Type: "http", URL: "https://w/mcp", Headers: map[string]string{"A": "b"},
				Env: map[string]string{"STRAY": "env"}}},
			{Harness: "codex", Entry: protocol.MCPEntry{Name: "Bad Name", Type: "stdio", Command: "x"}},
			{Harness: "codex", Entry: protocol.MCPEntry{Name: "aihead", Type: "http", URL: "https://hub/mcp"}},
		},
	}
	b, _ := json.Marshal(req)
	resp, body := e.req("POST", "/api/agent/import", b)
	if resp.StatusCode != 200 {
		t.Fatalf("import = %d %s", resp.StatusCode, body)
	}
	var res protocol.ImportResult
	json.Unmarshal(body, &res)
	if len(res.SkillsCreated) != 1 || res.SkillsCreated[0] != "fresh" ||
		len(res.MCPsCreated) != 2 || res.MCPsCreated[0] != "newone" || res.MCPsCreated[1] != "web" {
		t.Fatalf("created = %+v", res)
	}
	want := map[string]bool{"skill have: exists": true, "mcp taken: exists": true, "mcp Bad Name: invalid name": true,
		"mcp aihead: reserved name": true}
	if len(res.Skipped) != 4 {
		t.Fatalf("skipped = %v", res.Skipped)
	}
	for _, s := range res.Skipped {
		if !want[s] {
			t.Fatalf("unexpected skip %q", s)
		}
	}
	var mode, srcType string
	e.s.DB.SQL.QueryRow(`SELECT mode FROM mcp_servers WHERE name='newone'`).Scan(&mode)
	e.s.DB.SQL.QueryRow(`SELECT source_type FROM skills WHERE name='fresh'`).Scan(&srcType)
	if mode != "local" || srcType != "upload" {
		t.Fatalf("mode=%s src=%s", mode, srcType)
	}
	// imported MCP round-trips through desired state with decrypted env
	id := ""
	e.s.DB.SQL.QueryRow(`SELECT id FROM mcp_servers WHERE name='newone'`).Scan(&id)
	e.assignItem("claude-code", "mcp", id, "")
	if m := e.state().Harnesses[protocol.ClaudeCode].MCP; len(m) != 1 || m[0].Env["K"] != "v" {
		t.Fatalf("state mcp = %+v", m)
	}
	// env of an http entry is dropped (headers of stdio entries likewise)
	var envEnc string
	e.s.DB.SQL.QueryRow(`SELECT env_enc FROM mcp_servers WHERE name='web'`).Scan(&envEnc)
	if envEnc != "" {
		t.Fatalf("http entry kept env: %q", envEnc)
	}
}

func TestReportRejectsUnknownHarness(t *testing.T) {
	e := newEnv(t)
	for name, rep := range map[string]protocol.SyncReport{
		"harnesses": {Harnesses: []protocol.Harness{"claude-code", "vim"}},
		"results": {Harnesses: []protocol.Harness{"codex"},
			Results: []protocol.ItemResult{{Harness: "emacs", Kind: "skill", Name: "a", Action: "installed"}}},
	} {
		b, _ := json.Marshal(rep)
		if resp, body := e.req("POST", "/api/agent/report", b); resp.StatusCode != 400 || !strings.Contains(string(body), "unknown harness") {
			t.Fatalf("%s: report = %d %s", name, resp.StatusCode, body)
		}
	}
	var report string
	e.s.DB.SQL.QueryRow(`SELECT COALESCE(last_report,'') FROM devices WHERE id=?`, e.devID).Scan(&report)
	var hs string
	e.s.DB.SQL.QueryRow(`SELECT harnesses FROM devices WHERE id=?`, e.devID).Scan(&hs)
	if report != "" || hs != `["claude-code","codex"]` {
		t.Fatalf("rejected report was stored: %q %q", report, hs)
	}
}

func TestImportDropsStdioHeadersAndRemoteEnv(t *testing.T) {
	e := newEnv(t)
	req := protocol.ImportRequest{MCPs: []protocol.ImportMCP{
		{Harness: "claude-code", Entry: protocol.MCPEntry{Name: "local-one", Type: "stdio", Command: "npx", Args: []string{"a"},
			Env: map[string]string{"K": "v"}, Headers: map[string]string{"Authorization": "Bearer stray"}, URL: "https://stray/mcp"}},
		{Harness: "codex", Entry: protocol.MCPEntry{Name: "remote-one", Type: "http", URL: "https://w/mcp",
			Headers: map[string]string{"A": "b"}, Env: map[string]string{"STRAY": "env"}, Command: "stray", Args: []string{"x"}}},
	}}
	b, _ := json.Marshal(req)
	if resp, body := e.req("POST", "/api/agent/import", b); resp.StatusCode != 200 {
		t.Fatalf("import = %d %s", resp.StatusCode, body)
	}
	row := func(name string) (url, command, args, envEnc, hdrEnc string) {
		e.s.DB.SQL.QueryRow(`SELECT COALESCE(url,''), COALESCE(command,''), COALESCE(args,''), COALESCE(env_enc,''), COALESCE(headers_enc,'') FROM mcp_servers WHERE name=?`, name).
			Scan(&url, &command, &args, &envEnc, &hdrEnc)
		return
	}
	if url, cmd, _, env, hdr := row("local-one"); url != "" || cmd != "npx" || env == "" || hdr != "" {
		t.Fatalf("stdio entry: url=%q cmd=%q env=%q hdr=%q", url, cmd, env, hdr)
	}
	if url, cmd, args, env, hdr := row("remote-one"); url == "" || cmd != "" || args != "[]" || env != "" || hdr == "" {
		t.Fatalf("http entry: url=%q cmd=%q args=%q env=%q hdr=%q", url, cmd, args, env, hdr)
	}
}
