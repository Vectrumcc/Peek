package harness

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/johannSo/Peek/internal/protocol"
)

var update = flag.Bool("update", false, "rewrite golden files in testdata")

// fakeRunner records every exec call instead of running anything.
type fakeRunner struct {
	calls [][]string
	stdin []string         // stdin of each call, "" if none
	fail  map[string]error // keyed by "<subcommand> <name>", e.g. "add-json peek"
}

func (f *fakeRunner) run(_ context.Context, stdin []byte, name string, args ...string) ([]byte, error) {
	f.calls = append(f.calls, append([]string{name}, args...))
	f.stdin = append(f.stdin, string(stdin))
	if f.fail != nil && len(args) >= 5 {
		if err := f.fail[args[1]+" "+args[4]]; err != nil {
			return []byte("boom"), err
		}
	}
	return nil, nil
}

type testEnv struct {
	Env
	vars   map[string]string
	onPath map[string]bool
	runner *fakeRunner
}

// newTestEnv returns an Env rooted in a fresh temp home with nothing on PATH.
func newTestEnv(t *testing.T) *testEnv {
	t.Helper()
	te := &testEnv{vars: map[string]string{}, onPath: map[string]bool{}, runner: &fakeRunner{}}
	te.Env = Env{
		Home:   t.TempDir(),
		Getenv: func(k string) string { return te.vars[k] },
		LookPath: func(bin string) (string, error) {
			if te.onPath[bin] {
				return "/usr/bin/" + bin, nil
			}
			return "", exec.ErrNotFound
		},
		Run: te.runner.run,
	}
	return te
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// writeFile writes data to path, creating parent dirs.
func writeFile(t *testing.T, path string, data []byte, mode os.FileMode) {
	t.Helper()
	must(t, os.MkdirAll(filepath.Dir(path), 0o755))
	must(t, os.WriteFile(path, data, mode))
}

func fileMode(t *testing.T, path string) os.FileMode {
	t.Helper()
	fi, err := os.Stat(path)
	must(t, err)
	return fi.Mode().Perm()
}

func listMCP(t *testing.T, a Adapter) map[string]protocol.MCPEntry {
	t.Helper()
	m, err := a.ListMCP()
	must(t, err)
	return m
}

func readFile(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func copyFixture(t *testing.T, fixture, dst string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, readFile(t, filepath.Join("testdata", fixture)), 0o644); err != nil {
		t.Fatal(err)
	}
}

// golden compares got with testdata/<name>; -update rewrites the file.
func golden(t *testing.T, name string, got []byte) {
	t.Helper()
	path := filepath.Join("testdata", name)
	if *update {
		if err := os.WriteFile(path, got, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("missing golden %s (run with -update): %v", path, err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("%s mismatch\n--- got ---\n%s\n--- want ---\n%s", name, got, want)
	}
}

func conflictNames(t *testing.T, err error) []string {
	t.Helper()
	var ce *ConflictError
	if !errors.As(err, &ce) {
		t.Fatalf("want *ConflictError, got %v", err)
	}
	return ce.Names
}

func sameStrings(t *testing.T, what string, got, want []string) {
	t.Helper()
	if len(got) == 0 && len(want) == 0 {
		return
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%s = %q, want %q", what, got, want)
	}
}

var (
	gatewayEntry = protocol.MCPEntry{
		Name: "peek", Type: "http", URL: "https://hub.example/mcp",
		Headers: map[string]string{"Authorization": "Bearer peek_mcp_abc"},
	}
	stdioEntry = protocol.MCPEntry{
		Name: "files", Type: "stdio", Command: "npx", Args: []string{"-y", "@mcp/files", "/tmp"},
		Env: map[string]string{"API_TOKEN": "s3cr\"et", "DEBUG": "1"},
	}
	proxyCfg = &protocol.AIProxyConfig{BaseURL: "https://hub.example", APIKey: "peek_key_abc"}
)

func TestAllInProtocolOrder(t *testing.T) {
	te := newTestEnv(t)
	var ids []protocol.Harness
	for _, a := range All(te.Env) {
		ids = append(ids, a.ID())
	}
	if !reflect.DeepEqual(ids, protocol.AllHarnesses) {
		t.Fatalf("All ids = %v, want %v", ids, protocol.AllHarnesses)
	}
}

func TestDetect(t *testing.T) {
	cases := []struct {
		id  protocol.Harness
		bin string
		dir string // relative to home
	}{
		{protocol.ClaudeCode, "claude", ".claude"},
		{protocol.Codex, "codex", ".codex"},
		{protocol.OpenCode, "opencode", ".config/opencode"},
	}
	for i, c := range cases {
		t.Run(string(c.id), func(t *testing.T) {
			te := newTestEnv(t)
			if All(te.Env)[i].Detect() {
				t.Fatal("detected in empty home")
			}
			te.onPath[c.bin] = true
			if !All(te.Env)[i].Detect() {
				t.Fatal("not detected with binary on PATH")
			}
			te.onPath[c.bin] = false
			if err := os.MkdirAll(filepath.Join(te.Home, c.dir), 0o755); err != nil {
				t.Fatal(err)
			}
			if !All(te.Env)[i].Detect() {
				t.Fatal("not detected with config dir")
			}
		})
	}
	t.Run("codex honors CODEX_HOME", func(t *testing.T) {
		te := newTestEnv(t)
		te.vars["CODEX_HOME"] = filepath.Join(te.Home, "elsewhere")
		if NewCodex(te.Env).Detect() {
			t.Fatal("detected before CODEX_HOME exists")
		}
		must(t, os.MkdirAll(te.vars["CODEX_HOME"], 0o755))
		if !NewCodex(te.Env).Detect() {
			t.Fatal("CODEX_HOME dir not detected")
		}
	})
}

func TestSkillsDir(t *testing.T) {
	te := newTestEnv(t)
	h := te.Home
	want := map[protocol.Harness]string{
		protocol.ClaudeCode: filepath.Join(h, ".claude", "skills"),
		protocol.Codex:      filepath.Join(h, ".codex", "skills"),
		protocol.OpenCode:   filepath.Join(h, ".config", "opencode", "skills"),
	}
	for _, a := range All(te.Env) {
		if got := a.SkillsDir(); got != want[a.ID()] {
			t.Errorf("%s SkillsDir = %s, want %s", a.ID(), got, want[a.ID()])
		}
	}
	te.vars["CODEX_HOME"] = "/opt/codex"
	te.vars["CLAUDE_CONFIG_DIR"] = "/opt/claude"
	if got := NewCodex(te.Env).SkillsDir(); got != "/opt/codex/skills" {
		t.Errorf("codex SkillsDir with CODEX_HOME = %s", got)
	}
	if got := NewClaude(te.Env).SkillsDir(); got != want[protocol.ClaudeCode] {
		t.Errorf("claude SkillsDir must ignore CLAUDE_CONFIG_DIR, got %s", got)
	}
}

func TestApplyAddsAndRemovesOwnedOnly(t *testing.T) {
	t.Run("claude-code", testClaudeApplyAddsAndRemovesOwnedOnly)
	t.Run("codex", testCodexApplyAddsAndRemovesOwnedOnly)
	t.Run("opencode", testOpenCodeApplyAddsAndRemovesOwnedOnly)
}

func TestApplyHTTPWithHeader(t *testing.T) {
	t.Run("claude-code", testClaudeApplyHTTPWithHeader)
	t.Run("codex", testCodexApplyHTTPWithHeader)
	t.Run("opencode", testOpenCodeApplyHTTPWithHeader)
}

func TestApplyStdioWithEnv(t *testing.T) {
	t.Run("claude-code", testClaudeApplyStdioWithEnv)
	t.Run("codex", testCodexApplyStdioWithEnv)
	t.Run("opencode", testOpenCodeApplyStdioWithEnv)
}

func TestAIProxySetUnset(t *testing.T) {
	t.Run("claude-code", testClaudeAIProxySetUnset)
	t.Run("codex", testCodexAIProxySetUnset)
	t.Run("opencode", testOpenCodeAIProxySetUnset)
}

// roundTripEntries checks ListMCP returns what ApplyMCP wrote.
func roundTripEntries(t *testing.T, a Adapter, want ...protocol.MCPEntry) {
	t.Helper()
	got, err := a.ListMCP()
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range want {
		g, ok := got[w.Name]
		if !ok {
			t.Errorf("ListMCP missing %s", w.Name)
			continue
		}
		if !sameEntry(g, w) {
			t.Errorf("ListMCP[%s] = %+v, want %+v", w.Name, g, w)
		}
	}
}

func TestWriteFileKeepsModeAndFollowsSymlink(t *testing.T) {
	dir := t.TempDir()
	real := filepath.Join(dir, "real.json")
	must(t, os.WriteFile(real, []byte("{}"), 0o640))
	link := filepath.Join(dir, "link.json")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	if err := writeConfig(link, []byte(`{"a":1}`), 0o600, false); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Lstat(link)
	must(t, err)
	if fi.Mode()&os.ModeSymlink == 0 {
		t.Fatal("symlink was replaced by a regular file")
	}
	if m := fileMode(t, real); m != 0o640 {
		t.Fatalf("mode = %v, want 0640", m)
	}
	if got := string(readFile(t, real)); got != `{"a":1}` {
		t.Fatalf("content = %s", got)
	}
}

func TestDefaultFailsWithoutHome(t *testing.T) {
	t.Setenv("HOME", "")
	if _, err := Default(); err == nil {
		t.Fatal("Default must fail when the home dir is unknown")
	}
}

func TestTruncateKeepsRunes(t *testing.T) {
	s := strings.Repeat("a", 299) + "äöü"
	got := truncate(s, 300)
	if !utf8.ValidString(got) || got != strings.Repeat("a", 299)+"…" {
		t.Fatalf("truncate = %q", got)
	}
	if truncate("short", 300) != "short" {
		t.Fatal("short string changed")
	}
}

func TestConflictErrorMessage(t *testing.T) {
	err := error(&ConflictError{Names: []string{"a", "b"}})
	if !strings.Contains(err.Error(), "a, b") {
		t.Fatal(err)
	}
}

func TestSecretsTightenExistingConfigMode(t *testing.T) {
	te := newTestEnv(t)
	files := map[string]string{
		"claude-code": filepath.Join(te.Home, ".claude", "settings.json"),
		"codex":       filepath.Join(te.Home, ".codex", "config.toml"),
		"opencode":    filepath.Join(te.Home, ".config", "opencode", "opencode.json"),
	}
	reset := func() {
		for id, p := range files {
			content := "{}\n"
			if id == "codex" {
				content = "model = \"x\"\n"
			}
			writeFile(t, p, []byte(content), 0o644)
			must(t, os.Chmod(p, 0o644))
		}
	}
	reset()
	for _, a := range []Adapter{NewClaude(te.Env), NewCodex(te.Env), NewOpenCode(te.Env)} {
		must(t, a.SetAIProxy(proxyCfg))
		if m := fileMode(t, files[string(a.ID())]); m != 0o600 {
			t.Errorf("%s: mode after AI proxy = %v, want 0600", a.ID(), m)
		}
	}

	reset()
	plain := protocol.MCPEntry{Name: "plain", Type: "http", URL: "https://x.example/mcp"}
	secret := protocol.MCPEntry{Name: "sec", Type: "stdio", Command: "srv", Env: map[string]string{"TOKEN": "t"}}
	for _, a := range []Adapter{NewCodex(te.Env), NewOpenCode(te.Env)} {
		p := files[string(a.ID())]
		if _, err := a.ApplyMCP([]protocol.MCPEntry{plain}, nil); err != nil {
			t.Fatal(err)
		}
		if m := fileMode(t, p); m != 0o644 {
			t.Errorf("%s: mode without secrets = %v, want 0644", a.ID(), m)
		}
		if _, err := a.ApplyMCP([]protocol.MCPEntry{plain, secret}, []string{"plain"}); err != nil {
			t.Fatal(err)
		}
		if m := fileMode(t, p); m != 0o600 {
			t.Errorf("%s: mode with MCP env = %v, want 0600", a.ID(), m)
		}
	}
}

// An entry the user already has is taken over only when it is identical and
// uses nothing we would drop on a later rewrite.
func TestAdoptIdenticalEntries(t *testing.T) {
	want := protocol.MCPEntry{Name: "files", Type: "stdio", Command: "npx", Args: []string{"-y", "files"}, Env: map[string]string{"A": "1"}}
	const claudeCfg, codexCfg, openCfg = ".claude.json", ".codex/config.toml", ".config/opencode/opencode.json"
	for _, tc := range []struct {
		name, file, body string
		adopt            bool
	}{
		{"claude", claudeCfg, `{"mcpServers":{"files":{"command":"npx","args":["-y","files"],"env":{"A":"1"}}}}`, true},
		{"claude different", claudeCfg, `{"mcpServers":{"files":{"command":"npx","args":["-y","other"],"env":{"A":"1"}}}}`, false},
		{"claude extra field", claudeCfg, `{"mcpServers":{"files":{"command":"npx","args":["-y","files"],"env":{"A":"1"},"timeout":5}}}`, false},
		{"opencode", openCfg, `{"mcp":{"servers":{"files":{"type":"local","command":["npx","-y","files"],"environment":{"A":"1"},"enabled":true}}}}`, true},
		{"opencode disabled", openCfg, `{"mcp":{"servers":{"files":{"type":"local","command":["npx","-y","files"],"environment":{"A":"1"},"enabled":false}}}}`, false},
		{"codex", codexCfg, "[mcp_servers.files]\ncommand = \"npx\"\nargs = [\n  \"-y\",\n  \"files\",\n]\n[mcp_servers.files.env]\nA = \"1\"\n", true},
		{"codex quoted key", codexCfg, "[mcp_servers.\"files\"]\ncommand = \"npx\"\nargs = [\"-y\", \"files\"]\nenv = { A = \"1\" }\n", true},
		{"codex inline table", codexCfg, "mcp_servers = { files = { command = \"npx\", args = [\"-y\", \"files\"], env = { A = \"1\" } } }\n", false},
		{"codex extra field", codexCfg, "[mcp_servers.files]\ncommand = \"npx\"\nargs = [\"-y\", \"files\"]\nstartup_timeout_sec = 5\nenv = { A = \"1\" }\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			te := newTestEnv(t)
			path := filepath.Join(te.Home, tc.file)
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(tc.body), 0o600); err != nil {
				t.Fatal(err)
			}
			a := map[string]func(Env) Adapter{claudeCfg: NewClaude, codexCfg: NewCodex, openCfg: NewOpenCode}[tc.file](te.Env)
			p, err := a.PlanMCP([]protocol.MCPEntry{want}, nil)
			if err != nil {
				t.Fatal(err)
			}
			if got := len(p.Adopt) == 1; got != tc.adopt || len(p.Upsert) != 0 || (len(p.Conflicts) == 1) == tc.adopt {
				t.Fatalf("plan %+v", p)
			}
			if _, err := a.ApplyMCP([]protocol.MCPEntry{want}, nil); (err == nil) != tc.adopt {
				t.Fatalf("apply: %v", err)
			}
			cur, err := a.ListMCP()
			if err != nil || len(cur) != 1 {
				t.Fatalf("after: %v %v", cur, err)
			}
			if !tc.adopt && string(readFile(t, path)) != tc.body {
				t.Error("conflicting config modified")
			}
			if len(te.runner.calls) != 0 {
				t.Errorf("unexpected exec: %v", te.runner.calls)
			}
		})
	}
}
