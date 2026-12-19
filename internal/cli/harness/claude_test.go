package harness

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/johannSo/ai-head/internal/protocol"
)

func callsText(calls [][]string) []byte {
	var b strings.Builder
	for _, c := range calls {
		b.WriteString(strings.Join(c, " "))
		b.WriteString("\n")
	}
	return []byte(b.String())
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
	golden(t, "claude-code/after_apply.calls", callsText(te.runner.calls))
	for _, c := range te.runner.calls {
		if strings.Contains(strings.Join(c, " "), "foreign") {
			t.Fatalf("foreign entry touched: %v", c)
		}
	}
	if !bytesEqual(readFile(t, state), before) {
		t.Fatal("~/.claude.json must never be written directly")
	}

	// A desired entry whose name is taken by a foreign entry is a conflict.
	te.runner.calls = nil
	foreign := protocol.MCPEntry{Name: "foreign", Type: "http", URL: "https://hub.example/x"}
	written, err = a.ApplyMCP([]protocol.MCPEntry{foreign}, nil)
	sameStrings(t, "conflicts", conflictNames(t, err), []string{"foreign"})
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
}

func testClaudeApplyHTTPWithHeader(t *testing.T) {
	te := newTestEnv(t)
	written, err := NewClaude(te.Env).ApplyMCP([]protocol.MCPEntry{gatewayEntry}, nil)
	if err != nil {
		t.Fatal(err)
	}
	sameStrings(t, "written", written, []string{"aihead"})
	sameStrings(t, "calls", te.runner.calls[0], []string{"claude", "mcp", "add-json", "--scope", "user", "aihead",
		`{"type":"http","url":"https://hub.example/mcp","headers":{"Authorization":"Bearer aih_mcp_abc"}}`})
	if len(te.runner.calls) != 1 {
		t.Fatalf("absent entry must not be removed first: %v", te.runner.calls)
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
	sameStrings(t, "calls", te.runner.calls[0], []string{"claude", "mcp", "add-json", "--scope", "user", "files",
		`{"type":"stdio","command":"npx","args":["-y","@mcp/files","/tmp"],"env":{"API_TOKEN":"s3cr\"et","DEBUG":"1"}}`})

	state := `{"mcpServers":{"files":{"type":"stdio","command":"npx","args":["-y","@mcp/files","/tmp"],"env":{"API_TOKEN":"s3cr\"et","DEBUG":"1"}}}}`
	os.MkdirAll(te.vars["CLAUDE_CONFIG_DIR"], 0o755)
	os.WriteFile(filepath.Join(te.vars["CLAUDE_CONFIG_DIR"], ".claude.json"), []byte(state), 0o600)
	te.runner.calls = nil
	written, err := a.ApplyMCP([]protocol.MCPEntry{stdioEntry}, []string{"files"})
	if err != nil || len(written) != 0 || len(te.runner.calls) != 0 {
		t.Fatalf("want no-op, written=%v err=%v calls=%v", written, err, te.runner.calls)
	}
	roundTripEntries(t, a, stdioEntry)
	if files := a.ConfigFiles(); len(files) != 2 || files[1] != filepath.Join(te.vars["CLAUDE_CONFIG_DIR"], ".claude.json") {
		t.Fatalf("ConfigFiles = %v", files)
	}
}

func testClaudeAIProxySetUnset(t *testing.T) {
	te := newTestEnv(t)
	settings := filepath.Join(te.Home, ".claude", "settings.json")
	copyFixture(t, "claude-code/settings_before.json", settings)
	os.Chmod(settings, 0o600)
	before := readFile(t, settings)
	a := NewClaude(te.Env)

	if err := a.SetAIProxy(proxyCfg); err != nil {
		t.Fatal(err)
	}
	golden(t, "claude-code/settings_after_set.json", readFile(t, settings))
	if fi, _ := os.Stat(settings); fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode changed to %v", fi.Mode().Perm())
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

	// Missing settings.json is created.
	os.Remove(settings)
	if err := a.SetAIProxy(proxyCfg); err != nil {
		t.Fatal(err)
	}
	golden(t, "claude-code/settings_created.json", readFile(t, settings))
	if err := a.SetAIProxy(nil); err != nil {
		t.Fatal(err)
	}
	if got := mustJSONC(t, readFile(t, settings)); len(got) != 0 {
		t.Fatalf("unset of a created file left %v", got)
	}
}

func bytesEqual(a, b []byte) bool { return string(a) == string(b) }
