package login

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/johannSo/ai-head/internal/cli/config"
	"github.com/johannSo/ai-head/internal/protocol"
)

func isolate(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", dir+"/cfg")
	t.Setenv("XDG_DATA_HOME", dir+"/data")
}

// fakeHub answers pendingPolls "pending" answers, then final.
func fakeHub(t *testing.T, pendingPolls int32, final protocol.DeviceTokenResponse) (*httptest.Server, *atomic.Int32, *atomic.Value) {
	t.Helper()
	var polls atomic.Int32
	var codeBody atomic.Value
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/device/code", func(w http.ResponseWriter, r *http.Request) {
		var info map[string]any
		_ = json.NewDecoder(r.Body).Decode(&info)
		codeBody.Store(info)
		json.NewEncoder(w).Encode(protocol.DeviceCodeResponse{
			DeviceCode: "dc", UserCode: "ABCD-1234",
			VerificationURI: "http://hub/device", VerificationURIComplete: "http://hub/device?code=ABCD-1234",
			Interval: 1, ExpiresIn: 60,
		})
	})
	mux.HandleFunc("POST /api/device/token", func(w http.ResponseWriter, r *http.Request) {
		var req protocol.DeviceTokenRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		if req.DeviceCode != "dc" {
			http.Error(w, "bad code", 400)
			return
		}
		if polls.Add(1) <= pendingPolls {
			json.NewEncoder(w).Encode(protocol.DeviceTokenResponse{Status: "pending"})
			return
		}
		json.NewEncoder(w).Encode(final)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv, &polls, &codeBody
}

func TestLoginPollsUntilApproved(t *testing.T) {
	isolate(t)
	srv, polls, codeBody := fakeHub(t, 2, protocol.DeviceTokenResponse{
		Status: "approved", Token: "aih_dev_x", DeviceID: "d1", DeviceName: "laptop",
	})
	var out bytes.Buffer
	var opened string
	var post PostLoginOptions
	err := Run(context.Background(), Options{Server: srv.URL + "/", NoDaemon: true}, Deps{
		Out:         &out,
		Detect:      func() []protocol.Harness { return []protocol.Harness{protocol.Codex} },
		OpenBrowser: func(u string) { opened = u },
		PostLogin:   func(_ context.Context, o PostLoginOptions) error { post = o; return nil },
		PollEvery:   10 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	if polls.Load() != 3 {
		t.Fatalf("polls = %d, want 3", polls.Load())
	}
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Token != "aih_dev_x" || cfg.DeviceID != "d1" || cfg.DeviceName != "laptop" || cfg.Server != srv.URL {
		t.Fatalf("config = %+v", cfg)
	}
	s := out.String()
	for _, want := range []string{"Open http://hub/device and confirm code ABCD-1234", `"laptop"`} {
		if !strings.Contains(s, want) {
			t.Errorf("output missing %q:\n%s", want, s)
		}
	}
	if opened != "http://hub/device?code=ABCD-1234" {
		t.Errorf("opened = %q", opened)
	}
	if !post.NoDaemon || post.Config.Token != "aih_dev_x" {
		t.Errorf("post = %+v", post)
	}
	hs, _ := codeBody.Load().(map[string]any)["harnesses"].([]any)
	if len(hs) != 1 || hs[0] != "codex" {
		t.Errorf("code request harnesses = %v", hs)
	}
}

func TestLoginDenied(t *testing.T) {
	isolate(t)
	srv, _, _ := fakeHub(t, 0, protocol.DeviceTokenResponse{Status: "denied"})
	err := Run(context.Background(), Options{Server: srv.URL}, Deps{PollEvery: 5 * time.Millisecond})
	if err == nil || !strings.Contains(err.Error(), "denied") {
		t.Fatalf("err = %v", err)
	}
	if _, err := os.Stat(config.Path()); !os.IsNotExist(err) {
		t.Fatalf("config must not be written on denial: %v", err)
	}
}

func TestConfigSavedWith0600(t *testing.T) {
	isolate(t)
	if err := config.Save(config.Config{Server: "http://h", Token: "aih_dev_t"}); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(config.Path())
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %v", st.Mode().Perm())
	}
	// A login also writes 0600.
	srv, _, _ := fakeHub(t, 0, protocol.DeviceTokenResponse{Status: "approved", Token: "t", DeviceID: "d", DeviceName: "n"})
	if err := Run(context.Background(), Options{Server: srv.URL}, Deps{PollEvery: 5 * time.Millisecond}); err != nil {
		t.Fatal(err)
	}
	st, _ = os.Stat(config.Path())
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("mode after login = %v", st.Mode().Perm())
	}
}

func TestLoginRequiresServer(t *testing.T) {
	isolate(t)
	if err := Run(context.Background(), Options{}, Deps{}); err == nil {
		t.Fatal("expected error")
	}
}
