package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/johannSo/ai-head/internal/cli/config"
	"github.com/johannSo/ai-head/internal/cli/login"
	"github.com/johannSo/ai-head/internal/protocol"
)

func isolate(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", dir+"/cfg")
	t.Setenv("XDG_DATA_HOME", dir+"/data")
	t.Setenv("DISPLAY", "")
	t.Setenv("WAYLAND_DISPLAY", "")
}

func hub(t *testing.T) *httptest.Server {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/device/code", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(protocol.DeviceCodeResponse{DeviceCode: "dc", UserCode: "AAAA-BBBB", VerificationURI: "u", VerificationURIComplete: "uc", Interval: 1, ExpiresIn: 30})
	})
	mux.HandleFunc("POST /api/device/token", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(protocol.DeviceTokenResponse{Status: "approved", Token: "t", DeviceID: "d1", DeviceName: "box"})
	})
	s := httptest.NewServer(mux)
	t.Cleanup(s.Close)
	return s
}

func run(t *testing.T, d Deps, args ...string) (string, error) {
	var out bytes.Buffer
	c := NewRoot(d)
	c.SetOut(&out)
	c.SetArgs(args)
	err := c.ExecuteContext(context.Background())
	return out.String(), err
}

func TestLoginFlagAliasStatusLogout(t *testing.T) {
	isolate(t)
	srv := hub(t)
	var post login.PostLoginOptions
	d := Deps{
		Detect:    func() []protocol.Harness { return []protocol.Harness{protocol.ClaudeCode} },
		PostLogin: func(_ context.Context, o login.PostLoginOptions) error { post = o; return nil },
	}
	out, err := run(t, d, "--login", "--server", srv.URL, "--no-daemon")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `"box"`) || !post.NoDaemon {
		t.Fatalf("out=%q post=%+v", out, post)
	}

	out, err = run(t, d, "status")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{srv.URL, "box (d1)", "claude-code", "never"} {
		if !strings.Contains(out, want) {
			t.Errorf("status missing %q:\n%s", want, out)
		}
	}

	var pre bool
	d.PreLogout = func(context.Context, config.Config) error { pre = true; return nil }
	out, err = run(t, d, "logout")
	if err != nil || !pre || !strings.Contains(out, config.Path()) {
		t.Fatalf("out=%q err=%v pre=%v", out, err, pre)
	}
	if _, err := os.Stat(config.Path()); !os.IsNotExist(err) {
		t.Fatal("config should be gone")
	}
}
