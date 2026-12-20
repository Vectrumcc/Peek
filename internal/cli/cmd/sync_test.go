package cmd

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/johannSo/ai-head/internal/cli/harness"
	"github.com/johannSo/ai-head/internal/protocol"
)

// agentHub serves the device flow plus one skill assigned to Codex.
func agentHub(t *testing.T) (srv *httptest.Server, reports *int) {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	body := "---\nname: pdf\n---\n"
	tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: "SKILL.md", Mode: 0o644, Size: int64(len(body))})
	tw.Write([]byte(body))
	tw.Close()
	gz.Close()
	sum := sha256.Sum256(buf.Bytes())
	hash := hex.EncodeToString(sum[:])

	reports = new(int)
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/device/code", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(protocol.DeviceCodeResponse{DeviceCode: "dc", UserCode: "AAAA-BBBB", Interval: 1, ExpiresIn: 30})
	})
	mux.HandleFunc("POST /api/device/token", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(protocol.DeviceTokenResponse{Status: "approved", Token: "aih_dev_t", DeviceID: "d1", DeviceName: "box"})
	})
	mux.HandleFunc("GET /api/agent/state", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(protocol.DesiredState{Revision: "r1", Harnesses: map[protocol.Harness]protocol.HarnessState{
			protocol.Codex: {Skills: []protocol.SkillRef{{Name: "pdf", Hash: hash, URL: srv.URL + "/api/agent/skills/pdf/" + hash + ".tar.gz"}}},
		}})
	})
	mux.HandleFunc("GET /api/agent/skills/pdf/{file}", func(w http.ResponseWriter, r *http.Request) { w.Write(buf.Bytes()) })
	mux.HandleFunc("POST /api/agent/report", func(w http.ResponseWriter, r *http.Request) {
		*reports++
		w.WriteHeader(http.StatusNoContent)
	})
	srv = httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv, reports
}

// row reports whether out has a table row with these cells, whatever the
// column padding.
func row(out string, cells ...string) bool {
	return regexp.MustCompile(`(?m)^` + strings.Join(cells, `\s+`) + `\s*$`).MatchString(out)
}

func TestSyncCommandFlow(t *testing.T) {
	isolate(t)
	home := os.Getenv("HOME")
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.MkdirAll(filepath.Join(home, ".codex"), 0o755))
	env := harness.Env{
		Home:     home,
		Getenv:   func(string) string { return "" },
		LookPath: func(string) (string, error) { return "", exec.ErrNotFound },
		Run: func(_ context.Context, _ []byte, name string, args ...string) ([]byte, error) {
			t.Errorf("unexpected exec %s %v", name, args)
			return nil, nil
		},
	}
	d := Deps{
		Detect:   func() []protocol.Harness { return []protocol.Harness{protocol.Codex} },
		Adapters: func() ([]harness.Adapter, error) { return harness.All(env), nil },
	}
	srv, reports := agentHub(t)
	skill := filepath.Join(home, ".codex", "skills", "pdf", "SKILL.md")

	// Login runs the first sync by default.
	out, err := run(t, d, "login", "--server", srv.URL, "--no-daemon")
	must(err)
	if !strings.Contains(out, "Synced: 1 installed.") || *reports != 1 {
		t.Fatalf("login out=%q reports=%d", out, *reports)
	}
	if _, err := os.Stat(skill); err != nil {
		t.Fatal("skill not installed by first sync")
	}

	out, err = run(t, d, "sync")
	must(err)
	if !strings.Contains(out, "Everything up to date.") || strings.Contains(out, "HARNESS") {
		t.Errorf("sync out=%q", out)
	}
	out, err = run(t, d, "sync", "-v")
	must(err)
	if !row(out, "codex", "skill", "pdf", "unchanged") {
		t.Errorf("sync -v out=%q", out)
	}

	must(os.RemoveAll(filepath.Dir(skill)))
	out, err = run(t, d, "status")
	must(err)
	if !strings.Contains(out, "Pending:    1 installed") || strings.Contains(out, "Last sync:  never") {
		t.Errorf("status out=%q", out)
	}
	out, err = run(t, d, "sync", "--dry-run")
	must(err)
	if !strings.Contains(out, "Dry run: 1 installed (nothing written).") || !row(out, "codex", "skill", "pdf", "installed") {
		t.Errorf("dry-run out=%q", out)
	}
	if _, err := os.Stat(skill); !os.IsNotExist(err) {
		t.Error("dry-run wrote the skill")
	}
	reportsBefore := *reports
	out, err = run(t, d, "sync")
	must(err)
	if !strings.Contains(out, "Synced: 1 installed.") || *reports != reportsBefore+1 {
		t.Errorf("sync out=%q", out)
	}

	// Logout removes what aihead installed.
	out, err = run(t, d, "logout")
	must(err)
	if !strings.Contains(out, "Removed managed items: 1 removed.") {
		t.Errorf("logout out=%q", out)
	}
	if _, err := os.Stat(filepath.Dir(skill)); !os.IsNotExist(err) {
		t.Error("skill left after logout")
	}
}
