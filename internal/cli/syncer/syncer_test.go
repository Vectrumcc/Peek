package syncer

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/johannSo/Peek/internal/cli/config"
	"github.com/johannSo/Peek/internal/cli/harness"
	"github.com/johannSo/Peek/internal/cli/hubclient"
	"github.com/johannSo/Peek/internal/cli/manifest"
	"github.com/johannSo/Peek/internal/protocol"
)

// fakeHub serves the agent API from memory.
type fakeHub struct {
	t   *testing.T
	srv *httptest.Server

	mu        sync.Mutex
	state     protocol.DesiredState
	blobs     map[string][]byte // "<name>/<hash>" → served bytes
	reports   []protocol.SyncReport
	downloads int
}

func newHub(t *testing.T) *fakeHub {
	h := &fakeHub{t: t, blobs: map[string][]byte{}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/agent/state", func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		defer h.mu.Unlock()
		json.NewEncoder(w).Encode(h.state)
	})
	mux.HandleFunc("GET /api/agent/skills/{name}/{file}", func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.downloads++
		b, ok := h.blobs[r.PathValue("name")+"/"+strings.TrimSuffix(r.PathValue("file"), ".tar.gz")]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Write(b)
	})
	mux.HandleFunc("POST /api/agent/report", func(w http.ResponseWriter, r *http.Request) {
		var rep protocol.SyncReport
		if err := json.NewDecoder(r.Body).Decode(&rep); err != nil {
			t.Errorf("bad report: %v", err)
		}
		h.mu.Lock()
		h.reports = append(h.reports, rep)
		h.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	})
	h.srv = httptest.NewServer(mux)
	t.Cleanup(h.srv.Close)
	return h
}

func (h *fakeHub) client() *hubclient.Client {
	return hubclient.New(config.Config{Server: h.srv.URL, Token: "peek_dev_test"})
}

// skill registers a skill archive and returns its ref.
func (h *fakeHub) skill(name string, files map[string]string) protocol.SkillRef {
	b, hash := tarGz(h.t, files)
	h.mu.Lock()
	h.blobs[name+"/"+hash] = b
	h.mu.Unlock()
	return protocol.SkillRef{Name: name, Hash: hash, URL: h.srv.URL + "/api/agent/skills/" + name + "/" + hash + ".tar.gz"}
}

func (h *fakeHub) setState(hs map[protocol.Harness]protocol.HarnessState) {
	b, _ := json.Marshal(hs)
	sum := sha256.Sum256(b)
	h.mu.Lock()
	h.state = protocol.DesiredState{Revision: hex.EncodeToString(sum[:]), Harnesses: hs}
	h.mu.Unlock()
}

func (h *fakeHub) lastReport() protocol.SyncReport {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.reports) == 0 {
		h.t.Fatal("no report sent")
	}
	return h.reports[len(h.reports)-1]
}

func tarGz(t *testing.T, files map[string]string) ([]byte, string) {
	t.Helper()
	names := make([]string, 0, len(files))
	for n := range files {
		names = append(names, n)
	}
	sort.Strings(names)
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, n := range names {
		mode := int64(0o644)
		if strings.HasSuffix(n, ".sh") {
			mode = 0o755
		}
		must(t, tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: n, Mode: mode, Size: int64(len(files[n]))}))
		_, err := tw.Write([]byte(files[n]))
		must(t, err)
	}
	must(t, tw.Close())
	must(t, gz.Close())
	sum := sha256.Sum256(buf.Bytes())
	return buf.Bytes(), hex.EncodeToString(sum[:])
}

// fakeRunner records harness CLI calls and emulates `claude mcp add-json`
// and `claude mcp remove` on <home>/.claude.json like the real CLI.
type fakeRunner struct {
	home    string
	missing bool // behave as if the claude binary were not installed
	mu      sync.Mutex
	calls   []string
}

func (f *fakeRunner) run(_ context.Context, stdin []byte, name string, args ...string) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, name+" "+strings.Join(args, " "))
	if f.missing {
		return nil, &exec.Error{Name: name, Err: exec.ErrNotFound}
	}
	if name != "claude" || len(args) < 5 || args[0] != "mcp" {
		return nil, errors.New("unexpected command")
	}
	path := filepath.Join(f.home, ".claude.json")
	doc := map[string]any{}
	if b, err := os.ReadFile(path); err == nil {
		if err := json.Unmarshal(b, &doc); err != nil {
			return nil, err
		}
	}
	servers, _ := doc["mcpServers"].(map[string]any)
	if servers == nil {
		servers = map[string]any{}
	}
	switch args[1] {
	case "add-json":
		if _, ok := servers[args[4]]; ok {
			return nil, errors.New("exists")
		}
		var v any
		if err := json.Unmarshal(stdin, &v); err != nil {
			return nil, err
		}
		servers[args[4]] = v
	case "remove":
		if _, ok := servers[args[4]]; !ok {
			return nil, errors.New("missing")
		}
		delete(servers, args[4])
	default:
		return nil, errors.New("unexpected subcommand")
	}
	doc["mcpServers"] = servers
	b, err := json.Marshal(doc)
	if err != nil {
		return nil, err
	}
	return nil, os.WriteFile(path, b, 0o600)
}

type testEnv struct {
	home, data string
	runner     *fakeRunner
	adapters   []harness.Adapter
}

// newEnv builds adapters over a temp home with all three harnesses
// detected (by their config dirs) and nothing on PATH.
func newEnv(t *testing.T) *testEnv {
	t.Helper()
	root := t.TempDir()
	te := &testEnv{home: filepath.Join(root, "home"), data: filepath.Join(root, "data")}
	te.runner = &fakeRunner{home: te.home}
	t.Setenv("HOME", te.home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, "cfg"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(root, "xdgdata"))
	for _, d := range []string{".claude", ".codex", ".config/opencode"} {
		must(t, os.MkdirAll(filepath.Join(te.home, d), 0o755))
	}
	env := harness.Env{
		Home:     te.home,
		Getenv:   func(string) string { return "" },
		LookPath: func(string) (string, error) { return "", exec.ErrNotFound },
		Run:      te.runner.run,
	}
	te.adapters = harness.All(env)
	return te
}

func (te *testEnv) opts() Options { return Options{DataDir: te.data, LockTimeout: 5 * time.Second} }

func (te *testEnv) sync(t *testing.T, h *fakeHub) protocol.SyncReport {
	t.Helper()
	rep, err := Run(context.Background(), h.client(), te.adapters, te.opts())
	if err != nil {
		t.Fatal(err)
	}
	return rep
}

func (te *testEnv) skillDir(h protocol.Harness, name string) string {
	switch h {
	case protocol.ClaudeCode:
		return filepath.Join(te.home, ".claude", "skills", name)
	case protocol.Codex:
		return filepath.Join(te.home, ".codex", "skills", name)
	}
	return filepath.Join(te.home, ".config", "opencode", "skills", name)
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func readFile(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	must(t, err)
	return string(b)
}

// result finds the result for (harness, kind, name).
func result(t *testing.T, rep protocol.SyncReport, h protocol.Harness, kind, name string) protocol.ItemResult {
	t.Helper()
	for _, r := range rep.Results {
		if r.Harness == h && r.Kind == kind && r.Name == name {
			return r
		}
	}
	t.Fatalf("no result for %s %s %s in %+v", h, kind, name, rep.Results)
	return protocol.ItemResult{}
}

func loadManifest(t *testing.T, te *testEnv) *manifest.Manifest {
	t.Helper()
	m, err := manifest.Load(te.data)
	must(t, err)
	return m
}

var pdfFiles = map[string]string{
	"SKILL.md":       "---\nname: pdf\ndescription: PDFs\n---\n# PDF\n",
	"scripts/run.sh": "#!/bin/sh\necho hi\n",
}

func TestInstallsSkillToAllAssignedHarnesses(t *testing.T) {
	te, h := newEnv(t), newHub(t)
	ref := h.skill("pdf", pdfFiles)
	h.setState(map[protocol.Harness]protocol.HarnessState{
		protocol.ClaudeCode: {Skills: []protocol.SkillRef{ref}},
		protocol.Codex:      {Skills: []protocol.SkillRef{ref}},
		protocol.OpenCode:   {Skills: []protocol.SkillRef{ref}},
	})
	rep := te.sync(t, h)

	for _, hn := range []protocol.Harness{protocol.ClaudeCode, protocol.Codex} {
		if r := result(t, rep, hn, "skill", "pdf"); r.Action != "installed" {
			t.Errorf("%s: %+v", hn, r)
		}
		dir := te.skillDir(hn, "pdf")
		if got := readFile(t, filepath.Join(dir, "SKILL.md")); got != pdfFiles["SKILL.md"] {
			t.Errorf("%s SKILL.md = %q", hn, got)
		}
		st, err := os.Stat(filepath.Join(dir, "scripts", "run.sh"))
		must(t, err)
		if st.Mode().Perm() != 0o755 {
			t.Errorf("%s run.sh mode %v", hn, st.Mode().Perm())
		}
	}
	// OpenCode loads ~/.claude/skills itself, so no second copy.
	if r := result(t, rep, protocol.OpenCode, "skill", "pdf"); r.Action != "unchanged" || r.Message != "provided via ~/.claude/skills" {
		t.Errorf("opencode: %+v", r)
	}
	if exists(te.skillDir(protocol.OpenCode, "pdf")) {
		t.Error("opencode copy must not be installed")
	}
	// No temp dirs left behind.
	ents, _ := os.ReadDir(filepath.Join(te.home, ".claude", "skills"))
	if len(ents) != 1 {
		t.Errorf("claude skills dir: %v", ents)
	}

	m := loadManifest(t, te)
	if m.Skills[protocol.ClaudeCode]["pdf"] != ref.Hash || m.Skills[protocol.Codex]["pdf"] != ref.Hash || len(m.Skills[protocol.OpenCode]) != 0 {
		t.Errorf("manifest skills: %+v", m.Skills)
	}
	if m.Revision != h.state.Revision || m.LastSync == "" {
		t.Errorf("manifest revision/lastSync: %+v", m)
	}
	st, err := os.Stat(manifest.Path(te.data))
	must(t, err)
	if st.Mode().Perm() != 0o600 {
		t.Errorf("manifest mode %v", st.Mode().Perm())
	}

	sent := h.lastReport()
	if !sent.OK || sent.Revision != h.state.Revision || len(sent.Harnesses) != 3 || sent.CLIVersion == "" {
		t.Errorf("report: %+v", sent)
	}
	// The download happened once; the second harness reused the cache.
	if h.downloads != 1 {
		t.Errorf("downloads = %d", h.downloads)
	}
	if !exists(filepath.Join(te.data, "skills", "pdf", ref.Hash, "SKILL.md")) {
		t.Error("cache missing")
	}

	// Without claude-code the OpenCode copy is needed after all.
	h.setState(map[protocol.Harness]protocol.HarnessState{
		protocol.OpenCode: {Skills: []protocol.SkillRef{ref}},
	})
	rep = te.sync(t, h)
	if r := result(t, rep, protocol.OpenCode, "skill", "pdf"); r.Action != "installed" {
		t.Errorf("opencode alone: %+v", r)
	}
	if r := result(t, rep, protocol.ClaudeCode, "skill", "pdf"); r.Action != "removed" {
		t.Errorf("claude unassigned: %+v", r)
	}
	if !exists(filepath.Join(te.skillDir(protocol.OpenCode, "pdf"), "SKILL.md")) || exists(te.skillDir(protocol.ClaudeCode, "pdf")) {
		t.Error("expected opencode copy only")
	}

	// Assigned to claude-code again: the managed OpenCode copy goes away.
	h.setState(map[protocol.Harness]protocol.HarnessState{
		protocol.ClaudeCode: {Skills: []protocol.SkillRef{ref}},
		protocol.OpenCode:   {Skills: []protocol.SkillRef{ref}},
	})
	rep = te.sync(t, h)
	if r := result(t, rep, protocol.OpenCode, "skill", "pdf"); r.Action != "removed" || r.Message != "provided via ~/.claude/skills" {
		t.Errorf("opencode overlap after install: %+v", r)
	}
	if exists(te.skillDir(protocol.OpenCode, "pdf")) {
		t.Error("managed opencode copy should be removed")
	}
}

func TestRemovesUnassignedManagedSkill(t *testing.T) {
	te, h := newEnv(t), newHub(t)
	ref := h.skill("pdf", pdfFiles)
	mine := filepath.Join(te.skillDir(protocol.Codex, "mine"), "SKILL.md")
	must(t, os.MkdirAll(filepath.Dir(mine), 0o755))
	must(t, os.WriteFile(mine, []byte("user skill"), 0o644))

	h.setState(map[protocol.Harness]protocol.HarnessState{protocol.Codex: {Skills: []protocol.SkillRef{ref}}})
	te.sync(t, h)
	if !exists(te.skillDir(protocol.Codex, "pdf")) {
		t.Fatal("not installed")
	}

	h.setState(map[protocol.Harness]protocol.HarnessState{protocol.Codex: {}})
	rep := te.sync(t, h)
	if r := result(t, rep, protocol.Codex, "skill", "pdf"); r.Action != "removed" {
		t.Errorf("%+v", r)
	}
	if exists(te.skillDir(protocol.Codex, "pdf")) {
		t.Error("managed skill still there")
	}
	if readFile(t, mine) != "user skill" {
		t.Error("user skill touched")
	}
	if m := loadManifest(t, te); len(m.Skills) != 0 {
		t.Errorf("manifest: %+v", m.Skills)
	}
	// The unreferenced cache entry is garbage-collected.
	if exists(filepath.Join(te.data, "skills", "pdf")) {
		t.Error("cache not collected")
	}
}

func TestConflictWithUnmanagedSkill(t *testing.T) {
	te, h := newEnv(t), newHub(t)
	ref := h.skill("pdf", pdfFiles)
	user := filepath.Join(te.skillDir(protocol.ClaudeCode, "pdf"), "SKILL.md")
	must(t, os.MkdirAll(filepath.Dir(user), 0o755))
	must(t, os.WriteFile(user, []byte("mine"), 0o644))

	h.setState(map[protocol.Harness]protocol.HarnessState{protocol.ClaudeCode: {Skills: []protocol.SkillRef{ref}}})
	rep := te.sync(t, h)
	r := result(t, rep, protocol.ClaudeCode, "skill", "pdf")
	if r.Action != "conflict" || r.Message != msgConflict {
		t.Errorf("%+v", r)
	}
	if !rep.OK || !h.lastReport().OK {
		t.Error("conflicts must not fail the sync")
	}
	if readFile(t, user) != "mine" {
		t.Error("user skill changed")
	}
	if m := loadManifest(t, te); len(m.Skills) != 0 {
		t.Errorf("conflict recorded as managed: %+v", m.Skills)
	}

	// Unassigning must not delete the user's skill either.
	h.setState(map[protocol.Harness]protocol.HarnessState{protocol.ClaudeCode: {}})
	te.sync(t, h)
	if readFile(t, user) != "mine" {
		t.Error("user skill removed")
	}
}

func TestHashMismatchRejected(t *testing.T) {
	te, h := newEnv(t), newHub(t)
	ref := h.skill("pdf", pdfFiles)
	evil, _ := tarGz(t, map[string]string{"SKILL.md": "tampered"})
	h.blobs["pdf/"+ref.Hash] = evil

	h.setState(map[protocol.Harness]protocol.HarnessState{protocol.ClaudeCode: {Skills: []protocol.SkillRef{ref}}})
	rep := te.sync(t, h)
	r := result(t, rep, protocol.ClaudeCode, "skill", "pdf")
	if r.Action != "error" || !strings.Contains(r.Message, "hash mismatch") {
		t.Errorf("%+v", r)
	}
	if rep.OK || h.lastReport().OK {
		t.Error("report should not be OK")
	}
	if exists(te.skillDir(protocol.ClaudeCode, "pdf")) || exists(filepath.Join(te.data, "skills", "pdf", ref.Hash)) {
		t.Error("tampered skill installed or cached")
	}
	if m := loadManifest(t, te); len(m.Skills) != 0 {
		t.Errorf("manifest: %+v", m.Skills)
	}
}

func TestUnsafeArchiveRejected(t *testing.T) {
	te, h := newEnv(t), newHub(t)
	ref := h.skill("pdf", map[string]string{"SKILL.md": "x", "../escape": "boom"})
	h.setState(map[protocol.Harness]protocol.HarnessState{protocol.ClaudeCode: {Skills: []protocol.SkillRef{ref}}})
	rep := te.sync(t, h)
	if r := result(t, rep, protocol.ClaudeCode, "skill", "pdf"); r.Action != "error" {
		t.Errorf("%+v", r)
	}
	if exists(filepath.Join(te.data, "skills", "escape")) || exists(filepath.Join(te.data, "skills", "pdf", "escape")) ||
		exists(te.skillDir(protocol.ClaudeCode, "pdf")) {
		t.Error("unsafe archive extracted")
	}
}

// snapshot lists every path under root with its content (files) for
// before/after comparison.
func snapshot(t *testing.T, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			out[p] = "dir"
			return nil
		}
		b, err := os.ReadFile(p)
		out[p] = string(b)
		return err
	})
	must(t, err)
	return out
}

// sameTree fails the test if two snapshots differ in any path or content.
func sameTree(t *testing.T, before, after map[string]string) {
	t.Helper()
	for p, c := range before {
		if got, ok := after[p]; !ok {
			t.Errorf("%s removed", p)
		} else if got != c {
			t.Errorf("%s changed", p)
		}
	}
	for p := range after {
		if _, ok := before[p]; !ok {
			t.Errorf("%s created", p)
		}
	}
}

var (
	gateway = protocol.MCPEntry{Name: "peek", Type: "http", URL: "https://hub.example/mcp",
		Headers: map[string]string{"Authorization": "Bearer peek_mcp_x"}}
	proxy = &protocol.AIProxyConfig{BaseURL: "https://hub.example", APIKey: "peek_key_x"}
)

func TestDryRunWritesNothing(t *testing.T) {
	te, h := newEnv(t), newHub(t)
	ref := h.skill("pdf", pdfFiles)
	codexCfg := filepath.Join(te.home, ".codex", "config.toml")
	must(t, os.WriteFile(codexCfg, []byte("model = \"o3\"\n"), 0o644))
	h.setState(map[protocol.Harness]protocol.HarnessState{
		protocol.ClaudeCode: {Skills: []protocol.SkillRef{ref}, MCP: []protocol.MCPEntry{gateway}, AIProxy: proxy},
		protocol.Codex:      {Skills: []protocol.SkillRef{ref}, MCP: []protocol.MCPEntry{gateway}, AIProxy: proxy},
	})
	before := snapshot(t, te.home)

	o := te.opts()
	o.DryRun = true
	rep, err := Run(context.Background(), h.client(), te.adapters, o)
	must(t, err)

	for _, hn := range []protocol.Harness{protocol.ClaudeCode, protocol.Codex} {
		for _, kn := range [][2]string{{"skill", "pdf"}, {"mcp", "peek"}, {"aiproxy", "aiproxy"}} {
			if r := result(t, rep, hn, kn[0], kn[1]); r.Action != "installed" {
				t.Errorf("%s %s: %+v", hn, kn, r)
			}
		}
	}
	sameTree(t, before, snapshot(t, te.home))
	if exists(te.data) {
		t.Error("data dir written in dry-run")
	}
	if len(h.reports) != 0 || h.downloads != 0 || len(te.runner.calls) != 0 {
		t.Errorf("reports=%d downloads=%d calls=%v", len(h.reports), h.downloads, te.runner.calls)
	}

	// After a real sync, a dry-run reports nothing pending.
	te.sync(t, h)
	rep, err = Run(context.Background(), h.client(), te.adapters, o)
	must(t, err)
	for _, r := range rep.Results {
		if r.Action != "unchanged" {
			t.Errorf("pending after sync: %+v", r)
		}
	}
}

func TestBackupOnce(t *testing.T) {
	te, h := newEnv(t), newHub(t)
	codexCfg := filepath.Join(te.home, ".codex", "config.toml")
	claudeState := filepath.Join(te.home, ".claude.json")
	claudeSettings := filepath.Join(te.home, ".claude", "settings.json")
	must(t, os.WriteFile(codexCfg, []byte("model = \"o3\"\n"), 0o644))
	must(t, os.WriteFile(claudeState, []byte(`{"numStartups": 3}`), 0o600))

	h.setState(map[protocol.Harness]protocol.HarnessState{
		protocol.ClaudeCode: {MCP: []protocol.MCPEntry{gateway}},
		protocol.Codex:      {MCP: []protocol.MCPEntry{gateway}},
	})
	rep := te.sync(t, h)
	if r := result(t, rep, protocol.Codex, "mcp", "peek"); r.Action != "installed" {
		t.Errorf("%+v", r)
	}
	if r := result(t, rep, protocol.ClaudeCode, "mcp", "peek"); r.Action != "installed" {
		t.Errorf("%+v", r)
	}
	if got := readFile(t, codexCfg+".peek.bak"); got != "model = \"o3\"\n" {
		t.Errorf("codex backup = %q", got)
	}
	if got := readFile(t, claudeState+".peek.bak"); got != `{"numStartups": 3}` {
		t.Errorf("claude.json backup = %q", got)
	}
	// Files that did not exist are not backed up.
	if exists(claudeSettings + ".peek.bak") {
		t.Error("backup of missing file")
	}
	if !strings.Contains(readFile(t, codexCfg), "peek managed") {
		t.Error("codex config not written")
	}
	m := loadManifest(t, te)
	if len(m.MCP[protocol.Codex]) != 1 || len(m.MCP[protocol.ClaudeCode]) != 1 {
		t.Errorf("manifest mcp: %+v", m.MCP)
	}

	// A second change keeps the original backup.
	g2 := gateway
	g2.URL = "https://hub2.example/mcp"
	h.setState(map[protocol.Harness]protocol.HarnessState{protocol.Codex: {MCP: []protocol.MCPEntry{g2}}})
	rep = te.sync(t, h)
	if r := result(t, rep, protocol.Codex, "mcp", "peek"); r.Action != "updated" {
		t.Errorf("%+v", r)
	}
	if !strings.Contains(readFile(t, codexCfg), "hub2.example") {
		t.Error("codex not updated")
	}
	if got := readFile(t, codexCfg+".peek.bak"); got != "model = \"o3\"\n" {
		t.Errorf("backup overwritten: %q", got)
	}
}

func TestRevisionUnchangedStillVerifiesFiles(t *testing.T) {
	te, h := newEnv(t), newHub(t)
	ref := h.skill("pdf", pdfFiles)
	h.setState(map[protocol.Harness]protocol.HarnessState{protocol.ClaudeCode: {Skills: []protocol.SkillRef{ref}}})
	te.sync(t, h)

	rep := te.sync(t, h)
	if r := result(t, rep, protocol.ClaudeCode, "skill", "pdf"); r.Action != "unchanged" {
		t.Errorf("second sync: %+v", r)
	}

	must(t, os.RemoveAll(te.skillDir(protocol.ClaudeCode, "pdf")))
	rep = te.sync(t, h)
	if r := result(t, rep, protocol.ClaudeCode, "skill", "pdf"); r.Action != "installed" {
		t.Errorf("restore: %+v", r)
	}
	if readFile(t, filepath.Join(te.skillDir(protocol.ClaudeCode, "pdf"), "SKILL.md")) != pdfFiles["SKILL.md"] {
		t.Error("not restored")
	}
	// Restored from the cache, no second download.
	if h.downloads != 1 {
		t.Errorf("downloads = %d", h.downloads)
	}
}

func TestSkillUpdateReplacesFiles(t *testing.T) {
	te, h := newEnv(t), newHub(t)
	v1 := h.skill("pdf", pdfFiles)
	h.setState(map[protocol.Harness]protocol.HarnessState{protocol.Codex: {Skills: []protocol.SkillRef{v1}}})
	te.sync(t, h)

	v2 := h.skill("pdf", map[string]string{"SKILL.md": "v2"})
	h.setState(map[protocol.Harness]protocol.HarnessState{protocol.Codex: {Skills: []protocol.SkillRef{v2}}})
	rep := te.sync(t, h)
	if r := result(t, rep, protocol.Codex, "skill", "pdf"); r.Action != "updated" {
		t.Errorf("%+v", r)
	}
	dir := te.skillDir(protocol.Codex, "pdf")
	if readFile(t, filepath.Join(dir, "SKILL.md")) != "v2" || exists(filepath.Join(dir, "scripts")) {
		t.Error("old files kept")
	}
	if exists(filepath.Join(te.data, "skills", "pdf", v1.Hash)) || !exists(filepath.Join(te.data, "skills", "pdf", v2.Hash)) {
		t.Error("cache GC kept old hash or lost the new one")
	}
}

func TestMCPAndAIProxyOwnership(t *testing.T) {
	te, h := newEnv(t), newHub(t)
	ocCfg := filepath.Join(te.home, ".config", "opencode", "opencode.json")
	must(t, os.WriteFile(ocCfg, []byte(`{"mcp":{"servers":{"peek":{"type":"remote","url":"https://mine"}}}}`), 0o644))
	files := protocol.MCPEntry{Name: "files", Type: "stdio", Command: "npx", Args: []string{"files"}}

	h.setState(map[protocol.Harness]protocol.HarnessState{
		protocol.OpenCode: {MCP: []protocol.MCPEntry{gateway, files}, AIProxy: proxy},
	})
	rep := te.sync(t, h)
	if r := result(t, rep, protocol.OpenCode, "mcp", "peek"); r.Action != "conflict" || r.Message != msgConflict {
		t.Errorf("%+v", r)
	}
	if r := result(t, rep, protocol.OpenCode, "mcp", "files"); r.Action != "installed" {
		t.Errorf("%+v", r)
	}
	if r := result(t, rep, protocol.OpenCode, "aiproxy", "aiproxy"); r.Action != "installed" {
		t.Errorf("%+v", r)
	}
	m := loadManifest(t, te)
	if got := m.MCP[protocol.OpenCode]; len(got) != 1 || got[0] != "files" || !m.AIProxy[protocol.OpenCode] {
		t.Errorf("manifest: %+v %+v", m.MCP, m.AIProxy)
	}

	rep = te.sync(t, h)
	if r := result(t, rep, protocol.OpenCode, "aiproxy", "aiproxy"); r.Action != "unchanged" {
		t.Errorf("%+v", r)
	}
	p2 := *proxy
	p2.APIKey = "peek_key_rotated"
	h.setState(map[protocol.Harness]protocol.HarnessState{
		protocol.OpenCode: {MCP: []protocol.MCPEntry{gateway, files}, AIProxy: &p2},
	})
	rep = te.sync(t, h)
	if r := result(t, rep, protocol.OpenCode, "aiproxy", "aiproxy"); r.Action != "updated" {
		t.Errorf("%+v", r)
	}

	// Harness dropped from the state: our items go, the foreign one stays.
	h.setState(map[protocol.Harness]protocol.HarnessState{})
	rep = te.sync(t, h)
	if r := result(t, rep, protocol.OpenCode, "mcp", "files"); r.Action != "removed" {
		t.Errorf("%+v", r)
	}
	if r := result(t, rep, protocol.OpenCode, "aiproxy", "aiproxy"); r.Action != "removed" {
		t.Errorf("%+v", r)
	}
	cfg := readFile(t, ocCfg)
	if !strings.Contains(cfg, "https://mine") || strings.Contains(cfg, "npx") || strings.Contains(cfg, "peek_key_") {
		t.Errorf("opencode config after removal:\n%s", cfg)
	}
	if m := loadManifest(t, te); !m.Empty() {
		t.Errorf("manifest not empty: %+v", m)
	}
}

func TestHubUnreachableWritesNothing(t *testing.T) {
	te, h := newEnv(t), newHub(t)
	h.srv.Close()
	before := snapshot(t, te.home)
	if _, err := Run(context.Background(), h.client(), te.adapters, te.opts()); err == nil {
		t.Fatal("want error")
	}
	sameTree(t, before, snapshot(t, te.home))
	if exists(manifest.Path(te.data)) || exists(filepath.Join(te.data, "skills")) {
		t.Error("manifest or cache written despite unreachable hub")
	}
}

func TestConcurrentRunsSerialize(t *testing.T) {
	te, h := newEnv(t), newHub(t)
	h.setState(map[protocol.Harness]protocol.HarnessState{})
	unlock, err := lock(context.Background(), te.data, 5*time.Second)
	must(t, err)

	o := te.opts()
	o.LockTimeout = 300 * time.Millisecond
	if _, err := Run(context.Background(), h.client(), te.adapters, o); !errors.Is(err, ErrLocked) {
		t.Fatalf("want ErrLocked, got %v", err)
	}

	waiting := make(chan struct{})
	onLockBusy = func() { close(waiting) }
	t.Cleanup(func() { onLockBusy = nil })
	done := make(chan error, 1)
	go func() {
		_, err := Run(context.Background(), h.client(), te.adapters, te.opts())
		done <- err
	}()
	select {
	case <-waiting:
	case err := <-done:
		t.Fatalf("ran while locked: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("second run never waited for the lock")
	}
	select {
	case err := <-done:
		t.Fatalf("ran while locked: %v", err)
	default:
	}
	unlock()
	select {
	case err := <-done:
		must(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("waiter never ran")
	}
}

func TestUninstallRemovesEverythingManaged(t *testing.T) {
	te, h := newEnv(t), newHub(t)
	ref := h.skill("pdf", pdfFiles)
	h.setState(map[protocol.Harness]protocol.HarnessState{
		protocol.ClaudeCode: {Skills: []protocol.SkillRef{ref}, MCP: []protocol.MCPEntry{gateway}, AIProxy: proxy},
		protocol.Codex:      {Skills: []protocol.SkillRef{ref}, MCP: []protocol.MCPEntry{gateway}, AIProxy: proxy},
	})
	te.sync(t, h)
	te.runner.calls = nil

	res, err := Uninstall(context.Background(), te.adapters, te.opts())
	must(t, err)
	for _, hn := range []protocol.Harness{protocol.ClaudeCode, protocol.Codex} {
		for _, kn := range [][2]string{{"skill", "pdf"}, {"mcp", "peek"}, {"aiproxy", "aiproxy"}} {
			if r := result(t, protocol.SyncReport{Results: res}, hn, kn[0], kn[1]); r.Action != "removed" {
				t.Errorf("%s %s: %+v", hn, kn, r)
			}
		}
		if exists(te.skillDir(hn, "pdf")) {
			t.Errorf("%s skill left", hn)
		}
	}
	if len(te.runner.calls) != 1 || te.runner.calls[0] != "claude mcp remove --scope user peek" {
		t.Errorf("claude calls: %v", te.runner.calls)
	}
	if strings.Contains(readFile(t, filepath.Join(te.home, ".codex", "config.toml")), "peek") {
		t.Error("codex entries left")
	}
	if strings.Contains(readFile(t, filepath.Join(te.home, ".claude", "settings.json")), "peek_key_") {
		t.Error("claude proxy left")
	}
	if exists(manifest.Path(te.data)) || exists(filepath.Join(te.data, "skills")) {
		t.Error("manifest or cache left")
	}
}

func TestOpenCodeKeepsCopyWhenClaudeInstallFails(t *testing.T) {
	te, h := newEnv(t), newHub(t)
	ref := h.skill("pdf", pdfFiles)
	h.setState(map[protocol.Harness]protocol.HarnessState{protocol.OpenCode: {Skills: []protocol.SkillRef{ref}}})
	te.sync(t, h)

	// ~/.claude/skills is a file: the Claude Code install fails.
	claudeSkills := filepath.Join(te.home, ".claude", "skills")
	must(t, os.WriteFile(claudeSkills, []byte("x"), 0o644))
	both := map[protocol.Harness]protocol.HarnessState{
		protocol.ClaudeCode: {Skills: []protocol.SkillRef{ref}},
		protocol.OpenCode:   {Skills: []protocol.SkillRef{ref}},
	}
	h.setState(both)
	rep := te.sync(t, h)
	if r := result(t, rep, protocol.ClaudeCode, "skill", "pdf"); r.Action != "error" {
		t.Errorf("claude: %+v", r)
	}
	if r := result(t, rep, protocol.OpenCode, "skill", "pdf"); r.Action != "unchanged" || r.Message != "" {
		t.Errorf("opencode: %+v", r)
	}
	if !exists(filepath.Join(te.skillDir(protocol.OpenCode, "pdf"), "SKILL.md")) {
		t.Fatal("working opencode copy deleted")
	}

	// Once Claude Code has it, the OpenCode copy goes.
	must(t, os.Remove(claudeSkills))
	rep = te.sync(t, h)
	if r := result(t, rep, protocol.OpenCode, "skill", "pdf"); r.Action != "removed" || r.Message != "provided via ~/.claude/skills" {
		t.Errorf("opencode: %+v", r)
	}
}

func TestBackupRecordsMissingFile(t *testing.T) {
	te, h := newEnv(t), newHub(t)
	ocCfg := filepath.Join(te.home, ".config", "opencode", "opencode.json")
	h.setState(map[protocol.Harness]protocol.HarnessState{protocol.OpenCode: {MCP: []protocol.MCPEntry{gateway}}})
	te.sync(t, h)
	if !exists(ocCfg) || exists(ocCfg+".peek.bak") {
		t.Fatal("config should be created without a backup")
	}
	if m := loadManifest(t, te); !slices.Contains(m.BackedUp, ocCfg) {
		t.Errorf("missing file not recorded: %v", m.BackedUp)
	}
	// The next write must not back up our own content as the original.
	h.setState(map[protocol.Harness]protocol.HarnessState{protocol.OpenCode: {MCP: []protocol.MCPEntry{gateway}, AIProxy: proxy}})
	rep := te.sync(t, h)
	if r := result(t, rep, protocol.OpenCode, "aiproxy", "aiproxy"); r.Action != "installed" {
		t.Errorf("%+v", r)
	}
	if exists(ocCfg + ".peek.bak") {
		t.Error("backed up peek-written content")
	}
}

// busyClaude simulates Claude Code rewriting ~/.claude.json while we set
// the AI proxy.
type busyClaude struct {
	harness.Adapter
	home string
}

func (b busyClaude) SetAIProxy(cfg *protocol.AIProxyConfig) error {
	path := filepath.Join(b.home, ".claude.json")
	old, _ := os.ReadFile(path)
	if err := os.WriteFile(path, append(old, ' '), 0o600); err != nil {
		return err
	}
	return b.Adapter.SetAIProxy(cfg)
}

func TestAIProxyIgnoresClaudeStateChanges(t *testing.T) {
	te, h := newEnv(t), newHub(t)
	te.adapters[0] = busyClaude{Adapter: te.adapters[0], home: te.home}
	h.setState(map[protocol.Harness]protocol.HarnessState{protocol.ClaudeCode: {AIProxy: proxy}})
	te.sync(t, h)
	rep := te.sync(t, h)
	if r := result(t, rep, protocol.ClaudeCode, "aiproxy", "aiproxy"); r.Action != "unchanged" {
		t.Errorf("%+v", r)
	}
}

func TestDamagedCacheRefetched(t *testing.T) {
	te, h := newEnv(t), newHub(t)
	ref := h.skill("pdf", pdfFiles)
	h.setState(map[protocol.Harness]protocol.HarnessState{protocol.Codex: {Skills: []protocol.SkillRef{ref}}})
	te.sync(t, h)

	must(t, os.Remove(filepath.Join(te.data, "skills", "pdf", ref.Hash, "SKILL.md")))
	must(t, os.RemoveAll(te.skillDir(protocol.Codex, "pdf")))
	rep := te.sync(t, h)
	if r := result(t, rep, protocol.Codex, "skill", "pdf"); r.Action != "installed" {
		t.Errorf("%+v", r)
	}
	if readFile(t, filepath.Join(te.skillDir(protocol.Codex, "pdf"), "SKILL.md")) != pdfFiles["SKILL.md"] {
		t.Error("not reinstalled from a fresh download")
	}
	if h.downloads != 2 {
		t.Errorf("downloads = %d", h.downloads)
	}
}

func TestUndetectedHarnessWithoutCLI(t *testing.T) {
	te, h := newEnv(t), newHub(t)
	ref := h.skill("pdf", pdfFiles)
	h.setState(map[protocol.Harness]protocol.HarnessState{
		protocol.ClaudeCode: {Skills: []protocol.SkillRef{ref}, MCP: []protocol.MCPEntry{gateway}},
	})
	te.sync(t, h)

	// Claude Code uninstalled: its dir and binary are gone, ~/.claude.json
	// still lists our entry.
	must(t, os.RemoveAll(filepath.Join(te.home, ".claude")))
	te.runner.missing = true
	o := te.opts()
	o.DryRun = true
	dry, err := Run(context.Background(), h.client(), te.adapters, o)
	must(t, err)
	if r := result(t, dry, protocol.ClaudeCode, "mcp", "peek"); r.Action != "skipped" || r.Message != "harness not installed; entry left in config" {
		t.Errorf("dry-run: %+v", r)
	}
	rep := te.sync(t, h)
	r := result(t, rep, protocol.ClaudeCode, "mcp", "peek")
	if r.Action != "skipped" || r.Message != "harness not installed; entry left in config" {
		t.Errorf("%+v", r)
	}
	if r := result(t, rep, protocol.ClaudeCode, "skill", "pdf"); r.Action != "removed" {
		t.Errorf("%+v", r)
	}
	if !rep.OK {
		t.Error("missing harness CLI must not fail the sync")
	}
	if m := loadManifest(t, te); !m.Empty() {
		t.Errorf("manifest still owns items: %+v", m)
	}
	// Nothing left to retry on the next run.
	te.runner.calls = nil
	rep = te.sync(t, h)
	if len(rep.Results) != 0 || len(te.runner.calls) != 0 {
		t.Errorf("results=%+v calls=%v", rep.Results, te.runner.calls)
	}
}

func TestDryRunReadoptsCodexEntry(t *testing.T) {
	te, h := newEnv(t), newHub(t)
	h.setState(map[protocol.Harness]protocol.HarnessState{protocol.Codex: {MCP: []protocol.MCPEntry{gateway}}})
	te.sync(t, h)
	must(t, manifest.Remove(te.data)) // manifest lost; the marker block still has our entry

	o := te.opts()
	o.DryRun = true
	rep, err := Run(context.Background(), h.client(), te.adapters, o)
	must(t, err)
	if r := result(t, rep, protocol.Codex, "mcp", "peek"); r.Action != "unchanged" {
		t.Errorf("dry-run: %+v", r)
	}
	rep = te.sync(t, h)
	if r := result(t, rep, protocol.Codex, "mcp", "peek"); r.Action != "unchanged" {
		t.Errorf("real run: %+v", r)
	}
	if got := loadManifest(t, te).MCP[protocol.Codex]; !slices.Equal(got, []string{"peek"}) {
		t.Errorf("not re-adopted: %v", got)
	}
}

func TestFailedWriteNeverAdoptsForeignEntry(t *testing.T) {
	te, h := newEnv(t), newHub(t)
	ocDir := filepath.Join(te.home, ".config", "opencode")
	ocCfg := filepath.Join(ocDir, "opencode.json")
	user := `{"mcp":{"servers":{"peek":{"type":"remote","url":"https://mine"}}}}`
	must(t, os.WriteFile(ocCfg, []byte(user), 0o644))
	other := protocol.MCPEntry{Name: "other", Type: "stdio", Command: "npx"}
	h.setState(map[protocol.Harness]protocol.HarnessState{protocol.OpenCode: {MCP: []protocol.MCPEntry{gateway, other}}})

	// The write fails (read-only config dir).
	must(t, os.Chmod(ocDir, 0o555))
	t.Cleanup(func() { os.Chmod(ocDir, 0o755) })
	rep := te.sync(t, h)
	if r := result(t, rep, protocol.OpenCode, "mcp", "peek"); r.Action != "conflict" {
		t.Errorf("run 1 peek: %+v", r)
	}
	if r := result(t, rep, protocol.OpenCode, "mcp", "other"); r.Action != "error" {
		t.Errorf("run 1 other: %+v", r)
	}
	if got := loadManifest(t, te).MCP[protocol.OpenCode]; slices.Contains(got, "peek") {
		t.Fatalf("foreign entry adopted: %v", got)
	}

	must(t, os.Chmod(ocDir, 0o755))
	rep = te.sync(t, h)
	if r := result(t, rep, protocol.OpenCode, "mcp", "peek"); r.Action != "conflict" {
		t.Errorf("run 2 peek: %+v", r)
	}
	if !strings.Contains(readFile(t, ocCfg), "https://mine") {
		t.Error("user's entry overwritten")
	}
}

func TestDryRunReportsRotatedAIProxyKeyAsUpdate(t *testing.T) {
	te, h := newEnv(t), newHub(t)
	all := []protocol.Harness{protocol.ClaudeCode, protocol.Codex, protocol.OpenCode}
	state := func(p *protocol.AIProxyConfig) map[protocol.Harness]protocol.HarnessState {
		m := map[protocol.Harness]protocol.HarnessState{}
		for _, id := range all {
			m[id] = protocol.HarnessState{AIProxy: p}
		}
		return m
	}
	h.setState(state(proxy))
	te.sync(t, h)

	o := te.opts()
	o.DryRun = true
	rep, err := Run(context.Background(), h.client(), te.adapters, o)
	must(t, err)
	for _, id := range all {
		if r := result(t, rep, id, "aiproxy", "aiproxy"); r.Action != "unchanged" {
			t.Errorf("%s before rotation: %+v", id, r)
		}
	}

	rotated := *proxy
	rotated.APIKey = "peek_key_rotated"
	h.setState(state(&rotated))
	before := snapshot(t, te.home)
	rep, err = Run(context.Background(), h.client(), te.adapters, o)
	must(t, err)
	for _, id := range all {
		if r := result(t, rep, id, "aiproxy", "aiproxy"); r.Action != "updated" {
			t.Errorf("%s after rotation: %+v", id, r)
		}
	}
	sameTree(t, before, snapshot(t, te.home))
}

func TestHubUnreachableCreatesNoLock(t *testing.T) {
	te, h := newEnv(t), newHub(t)
	h.srv.Close()
	if _, err := Run(context.Background(), h.client(), te.adapters, te.opts()); err == nil {
		t.Fatal("want error")
	}
	if exists(filepath.Join(te.data, "sync.lock")) || exists(te.data) {
		t.Error("data dir or lock created although the hub was unreachable")
	}
}

func TestSyncTightensSecretConfigModes(t *testing.T) {
	te, h := newEnv(t), newHub(t)
	h.setState(map[protocol.Harness]protocol.HarnessState{
		protocol.ClaudeCode: {MCP: []protocol.MCPEntry{gateway}, AIProxy: proxy},
		protocol.Codex:      {MCP: []protocol.MCPEntry{gateway}, AIProxy: proxy},
		protocol.OpenCode:   {MCP: []protocol.MCPEntry{gateway}, AIProxy: proxy},
	})
	te.sync(t, h)
	files := map[string][]string{
		"claude-code": {filepath.Join(te.home, ".claude", "settings.json"), filepath.Join(te.home, ".claude.json")},
		"codex":       {filepath.Join(te.home, ".codex", "config.toml")},
		"opencode":    {filepath.Join(te.home, ".config", "opencode", "opencode.json")},
	}
	for id, fs := range files {
		for _, f := range fs {
			must(t, os.Chmod(f, 0o644))
			_ = id
		}
	}
	before := snapshot(t, te.home)
	rep := te.sync(t, h) // nothing changed in content
	for _, r := range rep.Results {
		if r.Action != "unchanged" {
			t.Errorf("content changed: %+v", r)
		}
	}
	for id, fs := range files {
		for _, f := range fs {
			if st, err := os.Stat(f); err != nil || st.Mode().Perm() != 0o600 {
				t.Errorf("%s: %s mode = %v (%v), want 0600", id, f, st.Mode().Perm(), err)
			}
		}
	}
	// Only modes changed: contents are as before.
	after := snapshot(t, te.home)
	for p, c := range before {
		if strings.HasSuffix(p, ".json") || strings.HasSuffix(p, ".toml") {
			if after[p] != c {
				t.Errorf("%s content changed", p)
			}
		}
	}
}

// staleProbeClient serves the state from the hub but, right after its first
// State call, lets the hub move on: the interleaving where another run
// applies a newer state between our pre-lock fetch and our lock, without us
// ever having to wait.
type staleProbeClient struct {
	Client
	after func()
	calls int
}

func (c *staleProbeClient) State(ctx context.Context) (protocol.DesiredState, error) {
	st, err := c.Client.State(ctx)
	if c.calls++; c.calls == 1 {
		c.after()
	}
	return st, err
}

func TestAppliesStateFetchedUnderLockNotPreLockProbe(t *testing.T) {
	te, h := newEnv(t), newHub(t)
	h.setState(map[protocol.Harness]protocol.HarnessState{
		protocol.Codex: {MCP: []protocol.MCPEntry{{Name: "old", Type: "http", URL: "https://old.example/mcp"}}},
	})
	c := &staleProbeClient{Client: h.client(), after: func() {
		h.setState(map[protocol.Harness]protocol.HarnessState{
			protocol.Codex: {MCP: []protocol.MCPEntry{{Name: "new", Type: "http", URL: "https://new.example/mcp"}}},
		})
	}}
	rep, err := Run(context.Background(), c, te.adapters, te.opts())
	must(t, err)
	if r := result(t, rep, protocol.Codex, "mcp", "new"); r.Action != "installed" {
		t.Errorf("new: %+v", r)
	}
	cfg := readFile(t, filepath.Join(te.home, ".codex", "config.toml"))
	if !strings.Contains(cfg, "new.example") || strings.Contains(cfg, "old.example") {
		t.Errorf("stale state applied:\n%s", cfg)
	}
}

func TestAdoptsIdenticalUserItems(t *testing.T) {
	te, h := newEnv(t), newHub(t)
	ref := h.skill("pdf", pdfFiles)
	dir := te.skillDir(protocol.Codex, "pdf")
	for name, body := range pdfFiles {
		p := filepath.Join(dir, name)
		must(t, os.MkdirAll(filepath.Dir(p), 0o755))
		mode := os.FileMode(0o644)
		if strings.HasSuffix(name, ".sh") {
			mode = 0o755
		}
		must(t, os.WriteFile(p, []byte(body), mode))
	}
	cfg := filepath.Join(te.home, ".codex", "config.toml")
	user := "model = \"o3\"\n\n[mcp_servers.files]\ncommand = \"npx\"\nargs = [\"-y\", \"files\"]\n\n# my notes\n[tui]\ntheme = \"dark\"\n"
	must(t, os.WriteFile(cfg, []byte(user), 0o644))
	files := protocol.MCPEntry{Name: "files", Type: "stdio", Command: "npx", Args: []string{"-y", "files"}}
	state := func(e protocol.MCPEntry, refs ...protocol.SkillRef) {
		h.setState(map[protocol.Harness]protocol.HarnessState{protocol.Codex: {Skills: refs, MCP: []protocol.MCPEntry{e}}})
	}
	state(files, ref)

	// A dry run announces it and writes nothing.
	before := snapshot(t, te.home)
	o := te.opts()
	o.DryRun = true
	rep, err := Run(context.Background(), h.client(), te.adapters, o)
	must(t, err)
	check := func(rep protocol.SyncReport, action string) {
		t.Helper()
		for _, kn := range [][2]string{{"skill", "pdf"}, {"mcp", "files"}} {
			if r := result(t, rep, protocol.Codex, kn[0], kn[1]); r.Action != action {
				t.Errorf("%v: %+v", kn, r)
			}
		}
	}
	check(rep, "adopted")
	sameTree(t, before, snapshot(t, te.home))

	check(te.sync(t, h), "adopted")
	check(te.sync(t, h), "unchanged")
	got := readFile(t, cfg)
	if strings.Count(got, "[mcp_servers.files]") != 1 || !strings.Contains(got, "# my notes\n[tui]\ntheme = \"dark\"") || !strings.Contains(got, "model = \"o3\"") {
		t.Fatalf("config.toml:\n%s", got)
	}
	if h.downloads != 0 {
		t.Error("downloaded a skill that was already there")
	}

	// Hub changes now reach the machine.
	files.Args = []string{"-y", "files@2"}
	ref2 := h.skill("pdf", map[string]string{"SKILL.md": "v2"})
	state(files, ref2)
	check(te.sync(t, h), "updated")
	if readFile(t, filepath.Join(dir, "SKILL.md")) != "v2" || !strings.Contains(readFile(t, cfg), "files@2") {
		t.Error("update not applied")
	}

	// Logging out leaves what the user had before peek.
	res, err := Uninstall(context.Background(), te.adapters, te.opts())
	must(t, err)
	check(protocol.SyncReport{Results: res}, "skipped")
	if !exists(dir) || !strings.Contains(readFile(t, cfg), "[mcp_servers.files]") {
		t.Error("logout removed the user's items")
	}
}

func TestUnassignRemovesAdoptedItem(t *testing.T) {
	te, h := newEnv(t), newHub(t)
	ref := h.skill("one", map[string]string{"SKILL.md": "x"})
	dir := te.skillDir(protocol.Codex, "one")
	must(t, os.MkdirAll(dir, 0o755))
	must(t, os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("x"), 0o644))
	h.setState(map[protocol.Harness]protocol.HarnessState{protocol.Codex: {Skills: []protocol.SkillRef{ref}}})
	te.sync(t, h)
	h.setState(map[protocol.Harness]protocol.HarnessState{protocol.Codex: {}})
	if r := result(t, te.sync(t, h), protocol.Codex, "skill", "one"); r.Action != "removed" || exists(dir) {
		t.Errorf("%+v", r)
	}
	if m := loadManifest(t, te); len(m.Adopted) != 0 {
		t.Errorf("still marked as adopted: %v", m.Adopted)
	}
}

func TestSymlinkedSkillIsNotAdopted(t *testing.T) {
	te, h := newEnv(t), newHub(t)
	ref := h.skill("one", map[string]string{"SKILL.md": "x"})
	real := filepath.Join(te.home, "dotfiles", "one")
	must(t, os.MkdirAll(real, 0o755))
	must(t, os.WriteFile(filepath.Join(real, "SKILL.md"), []byte("x"), 0o644))
	link := te.skillDir(protocol.Codex, "one")
	must(t, os.MkdirAll(filepath.Dir(link), 0o755))
	must(t, os.Symlink(real, link))
	h.setState(map[protocol.Harness]protocol.HarnessState{protocol.Codex: {Skills: []protocol.SkillRef{ref}}})
	if r := result(t, te.sync(t, h), protocol.Codex, "skill", "one"); r.Action != "conflict" {
		t.Errorf("%+v", r)
	}
}
