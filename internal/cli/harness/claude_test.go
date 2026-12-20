package harness

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/johannSo/ai-head/internal/protocol"
)

func callsText(r *fakeRunner) []byte {
	var b strings.Builder
	for i, c := range r.calls {
		b.WriteString(strings.Join(c, " "))
		if r.stdin[i] != "" {
			b.WriteString(" <<< " + r.stdin[i])
		}
		b.WriteString("\n")
	}
	return []byte(b.String())
}

// onlyCall asserts exactly one exec happened and returns its argv and stdin.
func onlyCall(t *testing.T, r *fakeRunner) ([]string, string) {
	t.Helper()
	if len(r.calls) != 1 {
		t.Fatalf("want exactly one exec call, got %q", r.calls)
	}
	return r.calls[0], r.stdin[0]
}

func testClaudeApplyAddsAndRemovesOwnedOnly(t *testing.T) {
	te := newTestEnv(t)
	state := filepath.Join(te.Home, ".claude.json")
	copyFixture(t, "claude-code/claude.json", state)
	before := readFile(t, state)
	a := NewClaude(te.Env)

	written, err := a.ApplyMCP([]protocol.MCPEntry{gatewayEntry, stdioEntry}, []string{"aihead", "stale"})
	if err != nil {
		t.Fatal(err)
	}
	sameStrings(t, "written", written, []string{"aihead", "files"})
	golden(t, "claude-code/after_apply.calls", callsText(te.runner))
	for _, c := range te.runner.calls {
		argv := strings.Join(c, " ")
		if strings.Contains(argv, "foreign") || strings.Contains(argv, "weird") {
			t.Fatalf("foreign entry touched: %v", c)
		}
		if strings.Contains(argv, "aih_mcp_") || strings.Contains(argv, "s3cr") {
			t.Fatalf("secret in argv: %v", c)
		}
	}
	if !bytesEqual(readFile(t, state), before) {
		t.Fatal("~/.claude.json must never be written directly")
	}

	// A desired entry whose name is taken by a foreign entry is a conflict.
	// Entries that do not decode cleanly still count as foreign.
	te.runner.calls, te.runner.stdin = nil, nil
	foreign := protocol.MCPEntry{Name: "foreign", Type: "http", URL: "https://hub.example/x"}
	weird := protocol.MCPEntry{Name: "weird", Type: "http", URL: "https://hub.example/w"}
	written, err = a.ApplyMCP([]protocol.MCPEntry{foreign, weird}, nil)
	sameStrings(t, "conflicts", conflictNames(t, err), []string{"foreign", "weird"})
	sameStrings(t, "written", written, nil)
	if len(te.runner.calls) != 0 {
		t.Fatalf("conflict must not exec: %v", te.runner.calls)
	}

	// Entries already equal to the current state cause no exec calls.
	current := protocol.MCPEntry{Name: "aihead", Type: "http", URL: "https://hub.example/mcp-old",
		Headers: map[string]string{"Authorization": "Bearer aih_mcp_old"}}
	written, err = a.ApplyMCP([]protocol.MCPEntry{current}, []string{"aihead"})
	if err != nil || len(written) != 0 || len(te.runner.calls) != 0 {
		t.Fatalf("idempotent apply: written=%v err=%v calls=%v", written, err, te.runner.calls)
	}

	// An exec failure is reported but does not stop the other items.
	te.runner.fail = map[string]error{"add-json aihead": errors.New("exit 1")}
	written, err = a.ApplyMCP([]protocol.MCPEntry{gatewayEntry, stdioEntry}, []string{"aihead"})
	if err == nil || strings.Contains(err.Error(), "s3cr") {
		t.Fatalf("want error without secrets, got %v", err)
	}
	var ce *ConflictError
	if errors.As(err, &ce) {
		t.Fatalf("exec failure must not be a conflict: %v", err)
	}
	sameStrings(t, "written", written, []string{"files"})

	// Lenient listing keeps entries with odd fields.
	if w := listMCP(t, a)["weird"]; w.Type != "stdio" || w.Command != "weird-bin" || w.Env["PORT"] != "8080" {
		t.Fatalf("weird entry listed as %+v", w)
	}
}

func testClaudeApplyHTTPWithHeader(t *testing.T) {
	te := newTestEnv(t)
	written, err := NewClaude(te.Env).ApplyMCP([]protocol.MCPEntry{gatewayEntry}, nil)
	if err != nil {
		t.Fatal(err)
	}
	sameStrings(t, "written", written, []string{"aihead"})
	argv, stdin := onlyCall(t, te.runner) // an absent entry is not removed first
	sameStrings(t, "argv", argv, []string{"claude", "mcp", "add-json", "--scope", "user", "aihead", "-"})
	if want := `{"type":"http","url":"https://hub.example/mcp","headers":{"Authorization":"Bearer aih_mcp_abc"}}`; stdin != want {
		t.Fatalf("stdin = %s, want %s", stdin, want)
	}
}

func testClaudeApplyStdioWithEnv(t *testing.T) {
	te := newTestEnv(t)
	// CLAUDE_CONFIG_DIR moves the state file; an equal entry there means no exec.
	te.vars["CLAUDE_CONFIG_DIR"] = filepath.Join(te.Home, "cfg")
	a := NewClaude(te.Env)
	if _, err := a.ApplyMCP([]protocol.MCPEntry{stdioEntry}, nil); err != nil {
		t.Fatal(err)
	}
	argv, stdin := onlyCall(t, te.runner)
	sameStrings(t, "argv", argv, []string{"claude", "mcp", "add-json", "--scope", "user", "files", "-"})
	if want := `{"type":"stdio","command":"npx","args":["-y","@mcp/files","/tmp"],"env":{"API_TOKEN":"s3cr\"et","DEBUG":"1"}}`; stdin != want {
		t.Fatalf("stdin = %s, want %s", stdin, want)
	}

	state := `{"mcpServers":{"files":{"type":"stdio","command":"npx","args":["-y","@mcp/files","/tmp"],"env":{"API_TOKEN":"s3cr\"et","DEBUG":"1"}}}}`
	writeFile(t, filepath.Join(te.vars["CLAUDE_CONFIG_DIR"], ".claude.json"), []byte(state), 0o600)
	te.runner.calls, te.runner.stdin = nil, nil
	written, err := a.ApplyMCP([]protocol.MCPEntry{stdioEntry}, []string{"files"})
	if err != nil || len(written) != 0 || len(te.runner.calls) != 0 {
		t.Fatalf("want no-op, written=%v err=%v calls=%v", written, err, te.runner.calls)
	}
	roundTripEntries(t, a, stdioEntry)
	cfg := te.vars["CLAUDE_CONFIG_DIR"]
	sameStrings(t, "ConfigFiles", a.ConfigFiles(), []string{filepath.Join(cfg, "settings.json"), filepath.Join(cfg, ".claude.json")})

	// The AI proxy follows CLAUDE_CONFIG_DIR too.
	must(t, a.SetAIProxy(proxyCfg))
	if mustJSONC(t, readFile(t, filepath.Join(cfg, "settings.json")))["env"] == nil {
		t.Fatal("proxy not written to $CLAUDE_CONFIG_DIR/settings.json")
	}
	if _, err := os.Stat(filepath.Join(te.Home, ".claude", "settings.json")); !os.IsNotExist(err) {
		t.Fatalf("~/.claude/settings.json written although CLAUDE_CONFIG_DIR is set: %v", err)
	}
}

func testClaudeAIProxySetUnset(t *testing.T) {
	te := newTestEnv(t)
	settings := filepath.Join(te.Home, ".claude", "settings.json")
	copyFixture(t, "claude-code/settings_before.json", settings)
	must(t, os.Chmod(settings, 0o640))
	before := readFile(t, settings)
	a := NewClaude(te.Env)

	if err := a.SetAIProxy(proxyCfg); err != nil {
		t.Fatal(err)
	}
	golden(t, "claude-code/settings_after_set.json", readFile(t, settings))
	if m := fileMode(t, settings); m != 0o600 {
		t.Fatalf("mode = %v, want 0600: the file now holds the key", m)
	}
	if err := a.SetAIProxy(proxyCfg); err != nil {
		t.Fatal(err)
	}
	golden(t, "claude-code/settings_after_set.json", readFile(t, settings))

	if err := a.SetAIProxy(nil); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, settings); !bytesEqual(got, before) {
		t.Fatalf("unset did not restore the file:\n%s", got)
	}

	// Foreign proxy settings are a conflict and survive set and unset.
	copyFixture(t, "claude-code/settings_foreign.json", settings)
	foreign := readFile(t, settings)
	sameStrings(t, "conflicts", conflictNames(t, a.SetAIProxy(proxyCfg)), []string{AIProxyItem})
	if err := a.SetAIProxy(nil); err != nil {
		t.Fatal(err)
	}
	if !bytesEqual(readFile(t, settings), foreign) {
		t.Fatal("foreign proxy settings modified")
	}

	// Missing settings.json is created private: it holds the key.
	must(t, os.Remove(settings))
	if err := a.SetAIProxy(proxyCfg); err != nil {
		t.Fatal(err)
	}
	golden(t, "claude-code/settings_created.json", readFile(t, settings))
	if m := fileMode(t, settings); m != 0o600 {
		t.Fatalf("new settings.json mode = %v, want 0600", m)
	}
	if err := a.SetAIProxy(nil); err != nil {
		t.Fatal(err)
	}
	if got := mustJSONC(t, readFile(t, settings)); len(got) != 0 {
		t.Fatalf("unset of a created file left %v", got)
	}
}

func bytesEqual(a, b []byte) bool { return string(a) == string(b) }
