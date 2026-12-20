package install_test

import (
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
