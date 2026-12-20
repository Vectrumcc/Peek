package harness

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tailscale/hujson"

	"github.com/johannSo/ai-head/internal/protocol"
)

// mustJSONC asserts b parses as JSONC and returns the standardized document.
func mustJSONC(t *testing.T, b []byte) map[string]any {
	t.Helper()
	std, err := hujson.Standardize(append([]byte(nil), b...)) // Standardize works in place
	if err != nil {
		t.Fatalf("invalid JSONC: %v\n%s", err, b)
	}
	var m map[string]any
	if err := json.Unmarshal(std, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func dig(m map[string]any, keys ...string) any {
	var cur any = m
	for _, k := range keys {
		obj, ok := cur.(map[string]any)
		if !ok {
			return nil
		}
		cur = obj[k]
	}
	return cur
}

func openCodeSetup(t *testing.T, fixture, name string) (*testEnv, Adapter, string, []byte) {
	t.Helper()
	te := newTestEnv(t)
	path := filepath.Join(te.Home, ".config", "opencode", name)
	var before []byte
	if fixture != "" {
		copyFixture(t, fixture, path)
		before = readFile(t, path)
	}
	return te, NewOpenCode(te.Env), path, before
}

func testOpenCodeApplyAddsAndRemovesOwnedOnly(t *testing.T) {
	_, a, path, before := openCodeSetup(t, "opencode/before.jsonc", "opencode.jsonc")
	sameStrings(t, "ConfigFiles", a.ConfigFiles(), []string{path})

	written, err := a.ApplyMCP([]protocol.MCPEntry{gatewayEntry, stdioEntry}, nil)
	if err != nil {
		t.Fatal(err)
	}
	sameStrings(t, "written", written, []string{"aihead", "files"})
	got := readFile(t, path)
	golden(t, "opencode/after_apply.jsonc", got)
	doc := mustJSONC(t, got)
	if dig(doc, "mcp", "servers", "foreign", "command") == nil || dig(doc, "mcp", "legacy", "url") == nil {
		t.Fatal("foreign entries lost")
	}
	roundTripEntries(t, a, gatewayEntry, stdioEntry)

	cur := listMCP(t, a)
	if cur["legacy"].URL != "https://legacy.example/mcp" || cur["foreign"].Command != "foreign-bin" {
		t.Fatalf("ListMCP misses foreign/deprecated entries: %+v", cur)
	}

	written, err = a.ApplyMCP([]protocol.MCPEntry{gatewayEntry, stdioEntry}, []string{"aihead", "files"})
	if err != nil || len(written) != 0 {
		t.Fatalf("idempotent apply: written=%v err=%v", written, err)
	}
	if !bytesEqual(readFile(t, path), got) {
		t.Fatal("idempotent apply rewrote the file")
	}

	// Foreign names, including the deprecated mcp.<name> shape, are conflicts.
	legacy := protocol.MCPEntry{Name: "legacy", Type: "http", URL: "https://hub.example/x"}
	foreign := protocol.MCPEntry{Name: "foreign", Type: "http", URL: "https://hub.example/y"}
	_, err = a.ApplyMCP([]protocol.MCPEntry{gatewayEntry, stdioEntry, legacy, foreign}, []string{"aihead", "files"})
	sameStrings(t, "conflicts", conflictNames(t, err), []string{"legacy", "foreign"})

	if _, err := a.ApplyMCP(nil, []string{"aihead", "files"}); err != nil {
		t.Fatal(err)
	}
	if after := readFile(t, path); !bytesEqual(after, before) {
		t.Fatalf("removing our entries did not restore the file byte for byte:\n%s", after)
	}
}

func testOpenCodeApplyHTTPWithHeader(t *testing.T) {
	_, a, _, _ := openCodeSetup(t, "", "")
	if _, err := a.ApplyMCP([]protocol.MCPEntry{gatewayEntry}, nil); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(a.(*openCode).dir(), "opencode.json")
	sameStrings(t, "ConfigFiles", a.ConfigFiles(), []string{path})
	got := readFile(t, path)
	golden(t, "opencode/http_created.json", got)
	if !json.Valid(got) {
		t.Fatal("created opencode.json is not strict JSON")
	}
	doc := mustJSONC(t, got)
	if dig(doc, "$schema") != "https://opencode.ai/config.json" ||
		dig(doc, "mcp", "servers", "aihead", "type") != "remote" ||
		dig(doc, "mcp", "servers", "aihead", "oauth") != false ||
		dig(doc, "mcp", "servers", "aihead", "headers", "Authorization") != "Bearer aih_mcp_abc" {
		t.Fatalf("unexpected doc %v", doc)
	}
	if m := fileMode(t, path); m != 0o600 {
		t.Fatalf("new config mode = %v, want 0600", m)
	}
}

func testOpenCodeApplyStdioWithEnv(t *testing.T) {
	// opencode.json is used when no opencode.jsonc exists.
	_, a, path, _ := openCodeSetup(t, "opencode/foreign_provider.json", "opencode.json")
	if _, err := a.ApplyMCP([]protocol.MCPEntry{stdioEntry}, nil); err != nil {
		t.Fatal(err)
	}
	got := readFile(t, path)
	golden(t, "opencode/stdio.json", got)
	if !json.Valid(got) {
		t.Fatal("opencode.json no longer strict JSON")
	}
	doc := mustJSONC(t, got)
	cmd, _ := dig(doc, "mcp", "servers", "files", "command").([]any)
	if len(cmd) != 4 || cmd[0] != "npx" || dig(doc, "mcp", "servers", "files", "environment", "API_TOKEN") != `s3cr"et` {
		t.Fatalf("unexpected entry %v", dig(doc, "mcp", "servers", "files"))
	}
	roundTripEntries(t, a, stdioEntry)
}

func testOpenCodeAIProxySetUnset(t *testing.T) {
	_, a, path, before := openCodeSetup(t, "opencode/before.jsonc", "opencode.jsonc")
	if err := a.SetAIProxy(proxyCfg); err != nil {
		t.Fatal(err)
	}
	got := readFile(t, path)
	golden(t, "opencode/after_aiproxy.jsonc", got)
	doc := mustJSONC(t, got)
	for _, p := range []string{"anthropic", "openai"} {
		if dig(doc, "providers", p, "settings", "baseURL") != "https://hub.example/v1" ||
			dig(doc, "providers", p, "settings", "apiKey") != "aih_key_abc" {
			t.Fatalf("%s settings = %v", p, dig(doc, "providers", p))
		}
	}
	if dig(doc, "providers", "anthropic", "settings", "timeout") != float64(600000) {
		t.Fatal("foreign provider setting lost")
	}
	if err := a.SetAIProxy(proxyCfg); err != nil {
		t.Fatal(err)
	}
	if !bytesEqual(readFile(t, path), got) {
		t.Fatal("setting the same proxy rewrote the file")
	}

	if err := a.SetAIProxy(nil); err != nil {
		t.Fatal(err)
	}
	if after := readFile(t, path); !bytesEqual(after, before) {
		t.Fatalf("unset did not restore the file byte for byte:\n%s", after)
	}

	// A provider with a foreign apiKey is a conflict and left alone.
	_, a, path, before = openCodeSetup(t, "opencode/foreign_provider.json", "opencode.json")
	sameStrings(t, "conflicts", conflictNames(t, a.SetAIProxy(proxyCfg)), []string{AIProxyItem})
	if err := a.SetAIProxy(nil); err != nil {
		t.Fatal(err)
	}
	if !bytesEqual(readFile(t, path), before) {
		t.Fatal("foreign provider settings modified")
	}
}

// Entries we cannot fully decode (oauth object, string command, unknown
// type) are still foreign: never overwritten, still listed where possible.
func TestOpenCodeUndecodableEntriesAreForeign(t *testing.T) {
	_, a, path, before := openCodeSetup(t, "opencode/oauth.jsonc", "opencode.jsonc")
	odd := protocol.MCPEntry{Name: "odd", Type: "stdio", Command: "x"}
	future := protocol.MCPEntry{Name: "future", Type: "http", URL: "https://hub.example/f"}
	written, err := a.ApplyMCP([]protocol.MCPEntry{gatewayEntry, odd, future}, nil)
	sameStrings(t, "conflicts", conflictNames(t, err), []string{"aihead", "odd", "future"})
	sameStrings(t, "written", written, nil)
	if !bytesEqual(readFile(t, path), before) {
		t.Fatalf("foreign entries modified:\n%s", readFile(t, path))
	}

	cur := listMCP(t, a)
	if e := cur["aihead"]; e.Type != "http" || e.URL != "https://user.example/mcp" {
		t.Fatalf("oauth entry listed as %+v", e)
	}
	if e := cur["odd"]; e.Command != "single-string-command" || len(e.Args) != 0 || e.Env["PORT"] != "8080" {
		t.Fatalf("odd entry listed as %+v", e)
	}
	if _, ok := cur["future"]; ok {
		t.Fatal("unknown type must not be listed for import")
	}
}

func TestOpenCodeHonoursXDGConfigHome(t *testing.T) {
	te := newTestEnv(t)
	xdg := filepath.Join(t.TempDir(), "xdg")
	te.vars["XDG_CONFIG_HOME"] = xdg
	a := NewOpenCode(te.Env)

	if a.Detect() {
		t.Fatal("detected before the XDG dir exists")
	}
	if got, want := a.SkillsDir(), filepath.Join(xdg, "opencode", "skills"); got != want {
		t.Errorf("SkillsDir = %s, want %s", got, want)
	}
	if _, err := a.ApplyMCP([]protocol.MCPEntry{{Name: "files", Type: "stdio", Command: "srv"}}, nil); err != nil {
		t.Fatal(err)
	}
	cfg := filepath.Join(xdg, "opencode", "opencode.json")
	if !strings.Contains(string(readFile(t, cfg)), `"files"`) {
		t.Errorf("entry not written to %s", cfg)
	}
	if _, err := os.Stat(filepath.Join(te.Home, ".config", "opencode")); err == nil {
		t.Error("wrote under ~/.config despite XDG_CONFIG_HOME")
	}
	if !a.Detect() {
		t.Error("not detected after the XDG dir exists")
	}

	// Without XDG_CONFIG_HOME the default applies.
	delete(te.vars, "XDG_CONFIG_HOME")
	if got, want := NewOpenCode(te.Env).SkillsDir(), filepath.Join(te.Home, ".config", "opencode", "skills"); got != want {
		t.Errorf("default SkillsDir = %s, want %s", got, want)
	}
}
