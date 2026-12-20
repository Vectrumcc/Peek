package importer

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/johannSo/ai-head/internal/cli/harness"
	"github.com/johannSo/ai-head/internal/cli/manifest"
	"github.com/johannSo/ai-head/internal/protocol"
	"github.com/johannSo/ai-head/internal/skillpack"
)

func write(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func adapters(home string) []harness.Adapter {
	return harness.All(harness.Env{
		Home:     home,
		Getenv:   func(string) string { return "" },
		LookPath: func(string) (string, error) { return "", exec.ErrNotFound },
		Run: func(context.Context, []byte, string, ...string) ([]byte, error) {
			return nil, errors.New("must not exec")
		},
	})
}

func TestImportFindsUnmanaged(t *testing.T) {
	home := t.TempDir()
	// Claude Code skills.
	write(t, home+"/.claude/skills/mine/SKILL.md", "---\nname: mine\n---\n")
	write(t, home+"/.claude/skills/mine/scripts/run.sh", "echo")
	_ = os.Chmod(home+"/.claude/skills/mine/scripts/run.sh", 0o755)
	write(t, home+"/.claude/skills/managed/SKILL.md", "x")
	write(t, home+"/.claude/skills/.hidden/SKILL.md", "x")
	write(t, home+"/.claude/skills/nodoc/README.md", "x")
	// Codex skills: a duplicate of "mine" and a new one.
	write(t, home+"/.codex/skills/mine/SKILL.md", "other copy")
	write(t, home+"/.codex/skills/codex-only/SKILL.md", "x")
	// Claude MCP entries.
	write(t, home+"/.claude.json", `{"mcpServers":{
	  "foo":{"type":"stdio","command":"foo","args":["-x"]},
	  "owned":{"type":"stdio","command":"o"},
	  "aihead":{"type":"http","url":"http://h/mcp"},
	  "aihead-extra":{"type":"http","url":"http://h/mcp2"}}}`)
	// Codex MCP entry.
	write(t, home+"/.codex/config.toml", "[mcp_servers.cx]\ncommand = \"cx\"\n")

	m := manifest.New()
	m.Skills[protocol.ClaudeCode] = map[string]string{"managed": "h"}
	m.MCP[protocol.ClaudeCode] = []string{"owned"}

	res, err := Collect(adapters(home), m, "")
	if err != nil {
		t.Fatal(err)
	}
	var skills []string
	for _, s := range res.Request.Skills {
		skills = append(skills, s.Name)
	}
	if strings.Join(skills, ",") != "mine,codex-only" {
		t.Fatalf("skills = %v", skills)
	}
	files, err := skillpack.Unpack(res.Request.Skills[0].TarGz)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 2 || !files["scripts/run.sh"].Executable() || !strings.Contains(string(files["SKILL.md"].Data), "name: mine") {
		t.Fatalf("archive = %v", files)
	}
	var mcps []string
	for _, e := range res.Request.MCPs {
		mcps = append(mcps, string(e.Harness)+"/"+e.Entry.Name)
	}
	if strings.Join(mcps, ",") != "claude-code/foo,codex/cx" {
		t.Fatalf("mcps = %v", mcps)
	}
	if len(res.Notes) != 1 || !strings.Contains(res.Notes[0], `"mine" already taken from claude-code`) {
		t.Fatalf("notes = %v", res.Notes)
	}

	// --harness restricts the scan.
	res, err = Collect(adapters(home), m, protocol.Codex)
	if err != nil || len(res.Request.Skills) != 2 || len(res.Request.MCPs) != 1 {
		t.Fatalf("codex only: %v %+v", err, res.Request)
	}
	if _, err := Collect(adapters(home), m, "bogus"); err == nil {
		t.Fatal("unknown harness accepted")
	}
}

func TestImportSkipsOversizedSkill(t *testing.T) {
	home := t.TempDir()
	write(t, home+"/.claude/skills/big/SKILL.md", "x")
	f, err := os.Create(home + "/.claude/skills/big/blob.bin")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(skillpack.MaxTotalBytes + 1); err != nil { // sparse
		t.Fatal(err)
	}
	f.Close()
	write(t, home+"/.claude/skills/ok/SKILL.md", "x")
	res, err := Collect(adapters(home), manifest.New(), "")
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Request.Skills) != 1 || res.Request.Skills[0].Name != "ok" {
		t.Fatalf("skills = %+v", res.Request.Skills)
	}
	if len(res.Notes) != 1 || !strings.Contains(res.Notes[0], `"big"`) {
		t.Fatalf("notes = %v", res.Notes)
	}
}

func TestImportFollowsSymlinks(t *testing.T) {
	home := t.TempDir()
	// Skill dir symlinked elsewhere (e.g. ~/.agents/skills).
	write(t, home+"/.agents/skills/linked/SKILL.md", "linked body")
	write(t, home+"/.agents/skills/linked/ref.md", "ref")
	if err := os.MkdirAll(home+"/.claude/skills", 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(home+"/.agents/skills/linked", home+"/.claude/skills/linked"); err != nil {
		t.Fatal(err)
	}
	// Real dir with a symlinked SKILL.md, a symlinked subdir loop and a dangling link.
	write(t, home+"/.store/inner.md", "inner body")
	write(t, home+"/.claude/skills/real/other.txt", "o")
	os.Symlink(home+"/.store/inner.md", home+"/.claude/skills/real/SKILL.md")
	os.Symlink(home+"/.claude/skills/real", home+"/.claude/skills/real/loop")
	os.Symlink(home+"/nowhere", home+"/.claude/skills/real/dangling")
	// Dir whose SKILL.md link dangles: not a skill at all.
	write(t, home+"/.claude/skills/broken/x", "x")
	os.Symlink(home+"/nowhere", home+"/.claude/skills/broken/SKILL.md")

	res, err := Collect(adapters(home), manifest.New(), protocol.ClaudeCode)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]map[string]skillpack.File{}
	for _, s := range res.Request.Skills {
		f, err := skillpack.Unpack(s.TarGz)
		if err != nil {
			t.Fatal(err)
		}
		got[s.Name] = f
	}
	if len(got) != 2 {
		t.Fatalf("skills = %v notes=%v", got, res.Notes)
	}
	if string(got["linked"]["SKILL.md"].Data) != "linked body" || string(got["linked"]["ref.md"].Data) != "ref" {
		t.Fatalf("linked = %v", got["linked"])
	}
	if string(got["real"]["SKILL.md"].Data) != "inner body" || len(got["real"]) != 2 {
		t.Fatalf("real = %v", got["real"])
	}
}
