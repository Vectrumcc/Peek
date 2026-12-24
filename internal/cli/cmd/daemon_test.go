package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/johannSo/Peek/internal/cli/config"
	"github.com/johannSo/Peek/internal/cli/harness"
	"github.com/johannSo/Peek/internal/cli/hubclient"
	"github.com/johannSo/Peek/internal/cli/selfupdate"
	"github.com/johannSo/Peek/internal/protocol"
	"github.com/johannSo/Peek/internal/version"
)

type fakeDaemon struct {
	log        *[]string
	installErr error
	lingering  bool
}

func (f *fakeDaemon) Install(_ context.Context, bin string) error {
	*f.log = append(*f.log, "install "+bin)
	return f.installErr
}
func (f *fakeDaemon) Uninstall(context.Context) error {
	*f.log = append(*f.log, "uninstall")
	return nil
}
func (f *fakeDaemon) Lingering(context.Context) bool { return f.lingering }
func (f *fakeDaemon) EnableLinger(context.Context) error {
	*f.log = append(*f.log, "linger")
	return nil
}
func (f *fakeDaemon) UnitPath() string { return "/units/peek.service" }

func noExecAdapters(t *testing.T, home string) func() ([]harness.Adapter, error) {
	env := harness.Env{
		Home:     home,
		Getenv:   func(string) string { return "" },
		LookPath: func(string) (string, error) { return "", exec.ErrNotFound },
		Run: func(_ context.Context, _ []byte, name string, args ...string) ([]byte, error) {
			t.Errorf("unexpected exec %s %v", name, args)
			return nil, nil
		},
	}
	return func() ([]harness.Adapter, error) { return harness.All(env), nil }
}

func TestLoginInstallsDaemon(t *testing.T) {
	isolate(t)
	home := os.Getenv("HOME")
	srv, _ := agentHub(t)
	var log []string
	d := Deps{
		Detect:   func() []protocol.Harness { return nil },
		Adapters: noExecAdapters(t, home),
		Daemon:   &fakeDaemon{log: &log},
		Exe:      func() (string, error) { return "/opt/peek", nil },
	}
	out, err := run(t, d, "login", "--server", srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(log, ";") != "install /opt/peek" || !strings.Contains(out, "enable-linger") {
		t.Fatalf("log=%v out=%q", log, out)
	}

	log = nil
	if _, err := run(t, d, "login", "--server", srv.URL, "--no-daemon"); err != nil || len(log) != 0 {
		t.Fatalf("--no-daemon: %v %v", err, log)
	}
}

func TestLoginDaemonFailureDoesNotFailLogin(t *testing.T) {
	isolate(t)
	srv, _ := agentHub(t)
	var log []string
	d := Deps{
		Detect:   func() []protocol.Harness { return nil },
		Adapters: noExecAdapters(t, os.Getenv("HOME")),
		Daemon:   &fakeDaemon{log: &log, installErr: errors.New("systemctl not found")},
		Exe:      func() (string, error) { return "/opt/peek", nil },
	}
	out, err := run(t, d, "login", "--server", srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"systemctl not found", "peek daemon", "/units/peek.service", "enable-linger"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if _, err := config.Load(); err != nil {
		t.Fatal("login was undone")
	}
}

func TestLogoutStopsDaemonBeforeUninstall(t *testing.T) {
	isolate(t)
	home := os.Getenv("HOME")
	srv, _ := agentHub(t)
	if err := config.Save(config.Config{Server: srv.URL, Token: "t", DeviceID: "d1", DeviceName: "box"}); err != nil {
		t.Fatal(err)
	}
	var log []string
	base := noExecAdapters(t, home)
	d := Deps{
		Daemon: &fakeDaemon{log: &log},
		Adapters: func() ([]harness.Adapter, error) {
			log = append(log, "adapters") // reached by the syncer uninstall
			return base()
		},
	}
	if _, err := run(t, d, "logout"); err != nil {
		t.Fatal(err)
	}
	if strings.Join(log, ";") != "uninstall;adapters" {
		t.Fatalf("order = %v", log)
	}
}

func TestImportCommand(t *testing.T) {
	isolate(t)
	home := os.Getenv("HOME")
	var got protocol.ImportRequest
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/agent/import", func(w http.ResponseWriter, r *http.Request) {
		json.NewDecoder(r.Body).Decode(&got)
		json.NewEncoder(w).Encode(protocol.ImportResult{SkillsCreated: []string{"mine"}, MCPsCreated: []string{"foo"}})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	if err := config.Save(config.Config{Server: srv.URL, Token: "t"}); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(home+"/.claude/skills/mine", 0o755); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(home+"/.claude/skills/mine/SKILL.md", []byte("x"), 0o644)
	os.WriteFile(home+"/.claude.json", []byte(`{"mcpServers":{"foo":{"type":"stdio","command":"foo"}}}`), 0o600)
	d := Deps{Adapters: noExecAdapters(t, home)}

	out, err := run(t, d, "import", "--dry-run")
	if err != nil || !strings.Contains(out, "Would import 1 skill(s) and 1 MCP server(s)") || got.Skills != nil {
		t.Fatalf("dry-run: %v %q %+v", err, out, got)
	}
	out, err = run(t, d, "import")
	if err != nil || len(got.Skills) != 1 || got.Skills[0].Name != "mine" || len(got.MCPs) != 1 {
		t.Fatalf("import: %v %q %+v", err, out, got)
	}
	if !strings.Contains(out, "Created 1 skill(s) (mine) and 1 MCP server(s) (foo).") {
		t.Fatalf("out = %q", out)
	}
	if _, err := os.Stat(home + "/.claude/skills/mine/SKILL.md"); err != nil {
		t.Fatal("import changed local files")
	}
}

func TestUpdateCommand(t *testing.T) {
	isolate(t)
	exe := filepath.Join(t.TempDir(), "peek")
	os.WriteFile(exe, []byte("\x7fELFold"), 0o755)
	oldExe, oldV := selfupdate.ExePath, version.Version
	selfupdate.ExePath = func() (string, error) { return exe, nil }
	t.Cleanup(func() { selfupdate.ExePath, version.Version = oldExe, oldV })
	version.Version = "v1.0.0"

	latest := "v1.0.0"
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/agent/state", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(protocol.DesiredState{LatestCLIVersion: latest})
	})
	mux.HandleFunc("GET /dl/", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("\x7fELFnew")) })
	srv := httptest.NewServer(mux)
	defer srv.Close()
	config.Save(config.Config{Server: srv.URL, Token: "t"})

	out, err := run(t, Deps{}, "update")
	if err != nil || !strings.Contains(out, "Already up to date (v1.0.0).") {
		t.Fatalf("%v %q", err, out)
	}
	latest = ""
	out, err = run(t, Deps{}, "update")
	if err != nil || !strings.Contains(out, "did not report a CLI version") {
		t.Fatalf("%v %q", err, out)
	}
	version.Version = "dev"
	out, err = run(t, Deps{}, "update")
	if err != nil || !strings.Contains(out, "dev build") {
		t.Fatalf("%v %q", err, out)
	}
	version.Version = "v1.0.0"
	latest = "v1.1.0"
	out, err = run(t, Deps{}, "update")
	if err != nil || !strings.Contains(out, "v1.0.0 -> v1.1.0") {
		t.Fatalf("%v %q", err, out)
	}
	if b, _ := os.ReadFile(exe); string(b) != "\x7fELFnew" {
		t.Fatalf("exe = %q", b)
	}
}

func TestExitCodeRevoked(t *testing.T) {
	var b bytes.Buffer
	err := errors.Join(errors.New("x"), hubclient.ErrUnauthorized)
	if code := exitCode(&b, err); code != 3 || !strings.Contains(b.String(), "device was revoked on the hub; run `peek login` again") {
		t.Fatalf("code=%d out=%q", code, b.String())
	}
	if exitCode(&b, errors.New("boom")) != 1 || exitCode(&b, nil) != 0 {
		t.Fatal("codes")
	}
}

func TestGuardedUpdateSkipsRecentAttempt(t *testing.T) {
	dir := t.TempDir()
	now := time.Unix(1_000_000, 0)
	calls := 0
	fail := func() (bool, error) { calls++; return false, errors.New("boom") }

	if _, err := guardedUpdate(dir, now, "v2", fail); err == nil || calls != 1 {
		t.Fatalf("first: %v %d", err, calls)
	}
	if ok, err := guardedUpdate(dir, now.Add(30*time.Minute), "v2", fail); ok || err != nil || calls != 1 {
		t.Fatalf("retried within 1h: %v %v %d", ok, err, calls)
	}
	if _, _ = guardedUpdate(dir, now.Add(30*time.Minute), "v3", fail); calls != 2 {
		t.Fatal("new target must be attempted")
	}
	if _, _ = guardedUpdate(dir, now.Add(2*time.Hour), "v3", fail); calls != 3 {
		t.Fatal("retry after 1h expected")
	}
}

func TestLogoutWithCorruptConfig(t *testing.T) {
	isolate(t)
	home := os.Getenv("HOME")
	if err := os.MkdirAll(config.Dir(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config.Path(), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	var log []string
	var out, errOut bytes.Buffer
	c := NewRoot(Deps{Daemon: &fakeDaemon{log: &log}, Adapters: noExecAdapters(t, home)})
	c.SetOut(&out)
	c.SetErr(&errOut)
	c.SetArgs([]string{"logout"})
	if err := c.ExecuteContext(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(config.Path()); !os.IsNotExist(err) {
		t.Errorf("config not removed: %v", err)
	}
	if strings.Join(log, ";") != "uninstall" {
		t.Errorf("daemon log = %v", log)
	}
	if !strings.Contains(errOut.String(), "Warning") {
		t.Errorf("no warning: %q", errOut.String())
	}
}

func TestLoginOffersLinger(t *testing.T) {
	for _, tc := range []struct {
		name               string
		lingering, yes     bool
		wantLog            string
		wantAsk, wantsHint bool
	}{
		{"accepted", false, true, "install /opt/peek;linger", true, false},
		{"declined", false, false, "install /opt/peek", true, true},
		{"already on", true, true, "install /opt/peek", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isolate(t)
			srv, _ := agentHub(t)
			var log []string
			asked := false
			out, err := run(t, Deps{
				Detect:   func() []protocol.Harness { return nil },
				Adapters: noExecAdapters(t, os.Getenv("HOME")),
				Daemon:   &fakeDaemon{log: &log, lingering: tc.lingering},
				Exe:      func() (string, error) { return "/opt/peek", nil },
				Confirm:  func(context.Context, string) bool { asked = true; return tc.yes },
			}, "login", "--server", srv.URL)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Join(log, ";") != tc.wantLog || asked != tc.wantAsk || strings.Contains(out, "enable-linger") != tc.wantsHint {
				t.Errorf("log=%v asked=%v out=%q", log, asked, out)
			}
		})
	}
}

func TestSyncReportsConflictsAndEmptyDevice(t *testing.T) {
	isolate(t)
	home := os.Getenv("HOME")
	srv, _ := agentHub(t)
	if err := config.Save(config.Config{Server: srv.URL, Token: "t", DeviceID: "d1", DeviceName: "box"}); err != nil {
		t.Fatal(err)
	}
	d := Deps{Adapters: noExecAdapters(t, home)}

	// Codex is not installed here, so nothing applies to this machine.
	out, err := run(t, d, "sync")
	if err != nil || !strings.Contains(out, "Nothing is assigned") || !strings.Contains(out, srv.URL+"/devices/d1") {
		t.Fatalf("%v %q", err, out)
	}

	mine := filepath.Join(home, ".codex", "skills", "pdf", "SKILL.md")
	if err := os.MkdirAll(filepath.Dir(mine), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(mine, []byte("mine"), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err = run(t, d, "sync")
	if err != nil || !strings.Contains(out, "1 conflict.") || !strings.Contains(out, "1 item not applied") {
		t.Errorf("sync: %v %q", err, out)
	}
	out, err = run(t, d, "status")
	if err != nil || !strings.Contains(out, "Pending:    none\nConflicts:  1") {
		t.Errorf("status: %v %q", err, out)
	}
}
