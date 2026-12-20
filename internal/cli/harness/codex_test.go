package harness

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pelletier/go-toml/v2"

	"github.com/johannSo/ai-head/internal/protocol"
)

// mustTOML asserts b parses as TOML and returns the document.
func mustTOML(t *testing.T, b []byte) map[string]any {
	t.Helper()
	var m map[string]any
	if err := toml.Unmarshal(b, &m); err != nil {
		t.Fatalf("invalid TOML: %v\n%s", err, b)
	}
	return m
}

func codexSetup(t *testing.T, fixture string) (*testEnv, Adapter, string, []byte) {
	t.Helper()
	te := newTestEnv(t)
	path := filepath.Join(te.Home, ".codex", "config.toml")
	var before []byte
	if fixture != "" {
		copyFixture(t, fixture, path)
		before = readFile(t, path)
	}
	return te, NewCodex(te.Env), path, before
}

func testCodexApplyAddsAndRemovesOwnedOnly(t *testing.T) {
	_, a, path, before := codexSetup(t, "codex/before.toml")

	written, err := a.ApplyMCP([]protocol.MCPEntry{gatewayEntry, stdioEntry}, nil)
	if err != nil {
		t.Fatal(err)
	}
	sameStrings(t, "written", written, []string{"aihead", "files"})
	got := readFile(t, path)
	golden(t, "codex/after_apply.toml", got)
	if !strings.HasPrefix(string(got), string(before)) {
		t.Fatal("user content outside the managed block changed")
	}
	doc := mustTOML(t, got)
	servers := doc["mcp_servers"].(map[string]any)
	if _, ok := servers["foreign"]; !ok {
		t.Fatal("foreign server lost")
	}
	roundTripEntries(t, a, gatewayEntry, stdioEntry)

	// Re-applying the same state is a no-op.
	written, err = a.ApplyMCP([]protocol.MCPEntry{gatewayEntry, stdioEntry}, []string{"aihead", "files"})
	if err != nil || len(written) != 0 {
		t.Fatalf("idempotent apply: written=%v err=%v", written, err)
	}

	// Removing an owned entry keeps the other one.
	if _, err := a.ApplyMCP([]protocol.MCPEntry{gatewayEntry}, []string{"aihead", "files"}); err != nil {
		t.Fatal(err)
	}
	cur := listMCP(t, a)
	if _, ok := cur["files"]; ok {
		t.Fatal("owned entry not removed")
	}
	if _, ok := cur["foreign"]; !ok {
		t.Fatal("foreign entry removed")
	}

	// A foreign name is a conflict and never duplicated.
	foreign := protocol.MCPEntry{Name: "foreign", Type: "http", URL: "https://hub.example/x"}
	_, err = a.ApplyMCP([]protocol.MCPEntry{gatewayEntry, foreign}, []string{"aihead", "foreign"})
	sameStrings(t, "conflicts", conflictNames(t, err), []string{"foreign"})
	mustTOML(t, readFile(t, path))

	// Removing everything we own restores the original bytes.
	if _, err := a.ApplyMCP(nil, []string{"aihead"}); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, path); !bytesEqual(got, before) {
		t.Fatalf("file not restored:\n%s", got)
	}
}

func testCodexApplyHTTPWithHeader(t *testing.T) {
	_, a, path, _ := codexSetup(t, "")
	if _, err := a.ApplyMCP([]protocol.MCPEntry{gatewayEntry}, nil); err != nil {
		t.Fatal(err)
	}
	got := readFile(t, path)
	golden(t, "codex/http.toml", got)
	srv := mustTOML(t, got)["mcp_servers"].(map[string]any)["aihead"].(map[string]any)
	if srv["url"] != gatewayEntry.URL || srv["http_headers"].(map[string]any)["Authorization"] != "Bearer aih_mcp_abc" {
		t.Fatalf("unexpected entry %v", srv)
	}
	if m := fileMode(t, path); m != 0o600 {
		t.Fatalf("new config mode = %v, want 0600", m)
	}
}

func testCodexApplyStdioWithEnv(t *testing.T) {
	te, _, _, _ := codexSetup(t, "")
	te.vars["CODEX_HOME"] = filepath.Join(te.Home, "codex-home")
	a := NewCodex(te.Env)
	if _, err := a.ApplyMCP([]protocol.MCPEntry{stdioEntry}, nil); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(te.vars["CODEX_HOME"], "config.toml")
	sameStrings(t, "ConfigFiles", a.ConfigFiles(), []string{path})
	got := readFile(t, path)
	golden(t, "codex/stdio.toml", got)
	srv := mustTOML(t, got)["mcp_servers"].(map[string]any)["files"].(map[string]any)
	if srv["command"] != "npx" || srv["env"].(map[string]any)["API_TOKEN"] != `s3cr"et` {
		t.Fatalf("unexpected entry %v", srv)
	}
	roundTripEntries(t, a, stdioEntry)
}

func testCodexAIProxySetUnset(t *testing.T) {
	_, a, path, before := codexSetup(t, "codex/before.toml")

	if err := a.SetAIProxy(proxyCfg); err != nil {
		t.Fatal(err)
	}
	got := readFile(t, path)
	golden(t, "codex/after_aiproxy.toml", got)
	doc := mustTOML(t, got)
	if doc["model_provider"] != "aihead" || doc["model"] != "gpt-5.5" {
		t.Fatalf("top-level keys wrong: %v", doc)
	}
	p := doc["model_providers"].(map[string]any)
	ours := p["aihead"].(map[string]any)
	if ours["base_url"] != "https://hub.example/v1" || ours["wire_api"] != "responses" ||
		ours["http_headers"].(map[string]any)["Authorization"] != "Bearer aih_key_abc" {
		t.Fatalf("provider = %v", ours)
	}
	if _, ok := p["other"]; !ok {
		t.Fatal("foreign provider lost")
	}

	// Setting the same proxy again must not write: a read-only dir would
	// make any rewrite fail.
	dir := filepath.Dir(path)
	must(t, os.Chmod(dir, 0o500))
	err := a.SetAIProxy(proxyCfg)
	must(t, os.Chmod(dir, 0o700))
	must(t, err)
	if !bytesEqual(readFile(t, path), got) {
		t.Fatal("second set changed the file")
	}

	// MCP and proxy blocks coexist and are removed independently.
	if _, err := a.ApplyMCP([]protocol.MCPEntry{gatewayEntry}, nil); err != nil {
		t.Fatal(err)
	}
	mustTOML(t, readFile(t, path))
	if err := a.SetAIProxy(nil); err != nil {
		t.Fatal(err)
	}
	if listMCP(t, a)["aihead"].URL != gatewayEntry.URL {
		t.Fatal("unsetting the proxy dropped the MCP entry")
	}
	if _, err := a.ApplyMCP(nil, []string{"aihead"}); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, path); !bytesEqual(got, before) {
		t.Fatalf("file not restored:\n%s", got)
	}

	// A foreign top-level model_provider is a conflict.
	_, a, path, before = codexSetup(t, "codex/foreign_provider.toml")
	sameStrings(t, "conflicts", conflictNames(t, a.SetAIProxy(proxyCfg)), []string{AIProxyItem})
	if err := a.SetAIProxy(nil); err != nil {
		t.Fatal(err)
	}
	if !bytesEqual(readFile(t, path), before) {
		t.Fatal("foreign provider config modified")
	}

	// A foreign [model_providers.aihead] table is a conflict too.
	_, a, path, _ = codexSetup(t, "")
	writeFile(t, path, []byte("[model_providers.aihead]\nname = \"mine\"\n"), 0o600)
	sameStrings(t, "conflicts", conflictNames(t, a.SetAIProxy(proxyCfg)), []string{AIProxyItem})

	// The user adds their own model_provider after ours was set: our blocks
	// are dropped so the file never holds duplicate keys.
	_, a, path, before = codexSetup(t, "codex/before.toml")
	must(t, a.SetAIProxy(proxyCfg))
	user := "model_provider = \"mine\"\n"
	withOurs := string(readFile(t, path))
	end := strings.Index(withOurs, codexEnd+"\n") + len(codexEnd) + 1
	writeFile(t, path, []byte(withOurs[:end]+user+withOurs[end:]), 0o600)
	sameStrings(t, "conflicts", conflictNames(t, a.SetAIProxy(proxyCfg)), []string{AIProxyItem})
	doc = mustTOML(t, readFile(t, path))
	if doc["model_provider"] != "mine" || dig(doc, "model_providers", "aihead") != nil {
		t.Fatalf("our proxy blocks not dropped: %v", doc)
	}
	if got, want := string(readFile(t, path)), user+string(before); got != want {
		t.Fatalf("got\n%s\nwant\n%s", got, want)
	}
}

func TestCodexListMCPLenient(t *testing.T) {
	_, a, _, _ := codexSetup(t, "codex/before.toml")
	cur := listMCP(t, a)
	if f := cur["foreign"]; f.Command != "foreign-bin" || f.Env["PORT"] != "8080" || f.Env["TOKEN"] != "user-secret" {
		t.Fatalf("foreign = %+v", f)
	}
	if o := cur["odd"]; o.Type != "http" || o.URL != "https://odd.example/mcp" || o.Headers["X-Count"] != "3" {
		t.Fatalf("odd = %+v", o)
	}
}

func TestCodexRejectsBrokenFiles(t *testing.T) {
	_, a, path, _ := codexSetup(t, "")

	// Unterminated managed block: refuse to touch the file.
	broken := "model = \"x\"\n" + codexBegin + "\n[mcp_servers.aihead]\n"
	writeFile(t, path, []byte(broken), 0o600)
	if _, err := a.ApplyMCP([]protocol.MCPEntry{gatewayEntry}, nil); err == nil {
		t.Fatal("want error for unterminated block")
	}
	if string(readFile(t, path)) != broken {
		t.Fatal("broken file modified")
	}

	// An inline mcp_servers table cannot be extended: the result would be
	// invalid TOML, so nothing is written.
	inline := "mcp_servers = { foreign = { command = \"x\" } }\n"
	writeFile(t, path, []byte(inline), 0o600)
	if _, err := a.ApplyMCP([]protocol.MCPEntry{gatewayEntry}, nil); err == nil {
		t.Fatal("want error for unextendable inline table")
	}
	if string(readFile(t, path)) != inline {
		t.Fatal("file modified although the result was invalid")
	}
}

// TestCodexGoldenFullConfig pins the exact TOML written for an HTTP and a
// stdio MCP server plus the model_provider block, the shape verified against
// Codex CLI 0.179.0 (see the comment at the top of codex.go).
func TestCodexGoldenFullConfig(t *testing.T) {
	_, a, path, _ := codexSetup(t, "")
	_, err := a.ApplyMCP([]protocol.MCPEntry{
		{Name: "aihead", Type: "http", URL: "https://hub.example/mcp",
			Headers: map[string]string{"Authorization": "Bearer aih_mcp_abc"}},
		{Name: "files", Type: "stdio", Command: "npx", Args: []string{"-y", "@mcp/files"},
			Env: map[string]string{"TOKEN": "t"}},
	}, nil)
	must(t, err)
	must(t, a.SetAIProxy(&protocol.AIProxyConfig{BaseURL: "https://hub.example", APIKey: "aih_key_abc"}))
	got := readFile(t, path)
	golden(t, "codex/full_0179.toml", got)

	// Invariants Codex needs: model_provider is top-level, before any table.
	doc := mustTOML(t, got)
	if doc["model_provider"] != "aihead" {
		t.Errorf("model_provider = %v, want top-level \"aihead\"", doc["model_provider"])
	}
	if i, j := strings.Index(string(got), "model_provider ="), strings.Index(string(got), "["); i < 0 || j < 0 || i > j {
		t.Errorf("model_provider must precede the first table")
	}
	if fileMode(t, path) != 0o600 {
		t.Errorf("mode = %v", fileMode(t, path))
	}
}
