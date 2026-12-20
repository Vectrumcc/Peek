package install_test

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/johannSo/ai-head/internal/server"
	"github.com/johannSo/ai-head/internal/server/install"
)

func newServer(t *testing.T, binDir string) *httptest.Server {
	return newServerTrusting(t, binDir, nil)
}

func newServerTrusting(t *testing.T, binDir string, trusted []netip.Prefix) *httptest.Server {
	t.Helper()
	s, err := server.New(server.Config{DataDir: t.TempDir(), BinDir: binDir, TrustedProxies: trusted,
		DistFS: fstest.MapFS{"index.html": {Data: []byte("spa")}}})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(func() { ts.Close(); s.DB.SQL.Close() })
	return ts
}

func get(t *testing.T, url string, hdr map[string]string) (*http.Response, string) {
	t.Helper()
	req, _ := http.NewRequest("GET", url, nil)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

func TestInstallScriptHasHubURL(t *testing.T) {
	ts := newServer(t, t.TempDir())
	resp, body := get(t, ts.URL+"/install.sh", nil)
	if resp.StatusCode != 200 || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/x-shellscript") {
		t.Fatalf("status=%d ct=%q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	if !strings.HasPrefix(body, "#!/bin/sh\n") || !strings.Contains(body, "HUB_URL='"+ts.URL+"'") {
		t.Fatalf("script missing hub url:\n%s", body[:200])
	}
	if !strings.Contains(body, "AIHEAD_CA_FILE") || !strings.Contains(body, "--login") {
		t.Fatal("missing flags")
	}
	// X-Forwarded-Proto from an untrusted client is ignored
	_, body = get(t, ts.URL+"/install.sh", map[string]string{"X-Forwarded-Proto": "https"})
	if !strings.Contains(body, "HUB_URL='http://") {
		t.Fatal("untrusted forwarded proto picked https")
	}
	// ... but a trusted proxy's picks https
	trusted := newServerTrusting(t, t.TempDir(), []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")})
	_, body = get(t, trusted.URL+"/install.sh", map[string]string{"X-Forwarded-Proto": "https"})
	if !strings.Contains(body, "HUB_URL='https://") {
		t.Fatal("expected https hub url from a trusted proxy")
	}
}

func TestInstallScriptShellcheckClean(t *testing.T) {
	ts := newServer(t, t.TempDir())
	_, body := get(t, ts.URL+"/install.sh", nil)
	f := filepath.Join(t.TempDir(), "install.sh")
	if err := os.WriteFile(f, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("sh", "-n", f).CombinedOutput(); err != nil {
		t.Fatalf("sh -n: %v\n%s", err, out)
	}
	if sc, err := exec.LookPath("shellcheck"); err == nil {
		if out, err := exec.Command(sc, "-s", "sh", f).CombinedOutput(); err != nil {
			t.Fatalf("shellcheck: %v\n%s", err, out)
		}
	}
}

func TestDownloads(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "aihead-linux-amd64"), []byte("BIN"), 0o755)
	os.WriteFile(filepath.Join(dir, "secret"), []byte("x"), 0o644)
	ts := newServer(t, dir)
	resp, body := get(t, ts.URL+"/dl/aihead-linux-amd64", nil)
	if resp.StatusCode != 200 || body != "BIN" ||
		resp.Header.Get("Content-Type") != "application/octet-stream" ||
		!strings.HasPrefix(resp.Header.Get("Content-Disposition"), "attachment") {
		t.Fatalf("status=%d body=%q hdr=%v", resp.StatusCode, body, resp.Header)
	}
	for _, p := range []string{"/dl/aihead-linux-arm64", "/dl/secret", "/dl/..%2Fsecret"} {
		if r, _ := get(t, ts.URL+p, nil); r.StatusCode != 404 {
			t.Fatalf("%s: %d", p, r.StatusCode)
		}
	}
}

func TestDownloadMissing404(t *testing.T) {
	ts := newServer(t, filepath.Join(t.TempDir(), "nope"))
	if r, _ := get(t, ts.URL+"/dl/aihead-linux-arm64", nil); r.StatusCode != 404 {
		t.Fatalf("got %d", r.StatusCode)
	}
}

// runInstaller renders the script for hub and runs it under sh with stub
// curl and uname first on PATH and a temp HOME, so nothing touches the
// machine. machine is what the stub `uname -m` prints.
func runInstaller(t *testing.T, hub, machine string, home string, args ...string) (out string, curlLog string, err error) {
	t.Helper()
	script, serr := install.Script(hub)
	if serr != nil {
		t.Fatal(serr)
	}
	root := t.TempDir()
	stubs := filepath.Join(root, "stubs")
	if err := os.MkdirAll(stubs, 0o755); err != nil {
		t.Fatal(err)
	}
	curlLogPath := filepath.Join(root, "curl.log")
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(stubs, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write("uname", "#!/bin/sh\ncase \"$1\" in -s) echo Linux ;; -m) echo \"$STUB_MACHINE\" ;; *) echo Linux ;; esac\n")
	// curl: log the arguments, write a fake aihead binary to the -o target.
	write("curl", `#!/bin/sh
echo "$*" >> "$STUB_CURL_LOG"
while [ $# -gt 0 ]; do
  if [ "$1" = "-o" ]; then
    printf '#!/bin/sh\necho "aihead-new $*" > "$HOME/ran"\n' > "$2"
    exit 0
  fi
  shift
done
exit 1
`)
	scriptPath := filepath.Join(root, "install.sh")
	if err := os.WriteFile(scriptPath, script, 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("sh", append([]string{scriptPath}, args...)...)
	cmd.Env = []string{
		"PATH=" + stubs + ":/usr/bin:/bin",
		"HOME=" + home,
		"STUB_MACHINE=" + machine,
		"STUB_CURL_LOG=" + curlLogPath,
	}
	b, runErr := cmd.CombinedOutput()
	log, _ := os.ReadFile(curlLogPath)
	return string(b), string(log), runErr
}

func TestInstallScriptRuns(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
	const hub = "https://hub.example"
	for _, tc := range []struct{ machine, arch string }{
		{"x86_64", "amd64"}, {"amd64", "amd64"}, {"aarch64", "arm64"}, {"arm64", "arm64"},
	} {
		t.Run(tc.machine, func(t *testing.T) {
			home := t.TempDir()
			out, log, err := runInstaller(t, hub, tc.machine, home)
			if err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			if !strings.Contains(log, hub+"/dl/aihead-linux-"+tc.arch) {
				t.Errorf("curl log = %q, want download of %s", log, tc.arch)
			}
			bin := filepath.Join(home, ".local", "bin", "aihead")
			st, err := os.Stat(bin)
			if err != nil || st.Mode().Perm()&0o100 == 0 {
				t.Fatalf("binary missing or not executable: %v", err)
			}
			if !strings.Contains(out, "Installed "+bin) {
				t.Errorf("output = %s", out)
			}
		})
	}
}

func TestInstallScriptUnsupportedArch(t *testing.T) {
	home := t.TempDir()
	out, log, err := runInstaller(t, "https://hub.example", "riscv64", home)
	var ee *exec.ExitError
	if !errors.As(err, &ee) || ee.ExitCode() == 0 {
		t.Fatalf("want non-zero exit, got %v\n%s", err, out)
	}
	if !strings.Contains(out, "unsupported architecture: riscv64") {
		t.Errorf("output = %s", out)
	}
	if log != "" {
		t.Errorf("downloaded despite unsupported arch: %s", log)
	}
	if _, err := os.Stat(filepath.Join(home, ".local")); err == nil {
		t.Error("created the install dir before checking the architecture")
	}
}

func TestInstallScriptLoginPassthrough(t *testing.T) {
	home := t.TempDir()
	out, _, err := runInstaller(t, "https://hub.example", "x86_64", home, "--login", "--name", "my box", "--no-daemon")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	b, rerr := os.ReadFile(filepath.Join(home, "ran"))
	if rerr != nil {
		t.Fatalf("installed binary was not run: %v\n%s", rerr, out)
	}
	if got, want := strings.TrimSpace(string(b)), "aihead-new login --server https://hub.example --name my box --no-daemon"; got != want {
		t.Errorf("login invocation = %q, want %q", got, want)
	}
}

func TestInstallScriptReplacesExistingBinary(t *testing.T) {
	home := t.TempDir()
	bin := filepath.Join(home, ".local", "bin", "aihead")
	if err := os.MkdirAll(filepath.Dir(bin), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bin, []byte("#!/bin/sh\necho old\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if out, _, err := runInstaller(t, "https://hub.example", "aarch64", home); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	b, _ := os.ReadFile(bin)
	if !strings.Contains(string(b), "aihead-new") || strings.Contains(string(b), "old") {
		t.Errorf("binary not replaced:\n%s", b)
	}
	left, _ := filepath.Glob(filepath.Join(filepath.Dir(bin), ".aihead.*"))
	if len(left) != 0 {
		t.Errorf("temp files left behind: %v", left)
	}
}
