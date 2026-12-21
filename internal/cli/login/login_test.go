package login

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/johannSo/Peek/internal/cli/config"
	"github.com/johannSo/Peek/internal/protocol"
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
		Status: "approved", Token: "peek_dev_x", DeviceID: "d1", DeviceName: "laptop",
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
	if cfg.Token != "peek_dev_x" || cfg.DeviceID != "d1" || cfg.DeviceName != "laptop" || cfg.Server != srv.URL {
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
	if !post.NoDaemon || post.Config.Token != "peek_dev_x" {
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
	if err := config.Save(config.Config{Server: "http://h", Token: "peek_dev_t"}); err != nil {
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

func TestLoginStoresAbsoluteCAPathAndRealHostname(t *testing.T) {
	isolate(t)
	srv, _, codeBody := fakeHub(t, 0, protocol.DeviceTokenResponse{Status: "approved", Token: "t", DeviceID: "d", DeviceName: "n"})
	wd := t.TempDir()
	t.Chdir(wd)
	tlsSrv := httptest.NewTLSServer(http.NotFoundHandler())
	defer tlsSrv.Close()
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: tlsSrv.Certificate().Raw})
	if err := os.WriteFile("ca.pem", pemBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	err := Run(context.Background(), Options{Server: srv.URL, CAFile: "ca.pem", Name: "mybox"}, Deps{
		Out: &out, PollEvery: 5 * time.Millisecond, Hostname: func() (string, error) { return "realhost", nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	cfg, _ := config.Load()
	if !filepath.IsAbs(cfg.CAFile) || filepath.Base(cfg.CAFile) != "ca.pem" {
		t.Fatalf("CAFile = %q", cfg.CAFile)
	}
	if h := codeBody.Load().(map[string]any)["hostname"]; h != "realhost" {
		t.Fatalf("hostname = %v", h)
	}
	if !strings.Contains(out.String(), `Name it "mybox"`) {
		t.Fatalf("out = %s", out.String())
	}
}

func TestLoginToleratesTransientPollErrors(t *testing.T) {
	isolate(t)
	var n atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/device/code", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(protocol.DeviceCodeResponse{DeviceCode: "dc", UserCode: "U", Interval: 1, ExpiresIn: 30})
	})
	mux.HandleFunc("POST /api/device/token", func(w http.ResponseWriter, r *http.Request) {
		if n.Add(1) <= 2 {
			http.Error(w, "boom", 502)
			return
		}
		json.NewEncoder(w).Encode(protocol.DeviceTokenResponse{Status: "approved", Token: "t", DeviceID: "d", DeviceName: "n"})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	if err := Run(context.Background(), Options{Server: srv.URL}, Deps{PollEvery: 5 * time.Millisecond}); err != nil {
		t.Fatal(err)
	}
}

func TestLoginSendsPreviousToken(t *testing.T) {
	isolate(t)
	srv, _, codeBody := fakeHub(t, 0, protocol.DeviceTokenResponse{Status: "approved", Token: "peek_dev_new", DeviceID: "d1", DeviceName: "old-box", Relinked: true})
	run := func(server string) string {
		var out bytes.Buffer
		if err := Run(context.Background(), Options{Server: server}, Deps{Out: &out, PollEvery: 10 * time.Millisecond}); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	// first login: nothing to send
	run(srv.URL)
	if _, ok := codeBody.Load().(map[string]any)["previousToken"]; ok {
		t.Fatalf("first login sent a previous token: %v", codeBody.Load())
	}
	if err := config.Save(config.Config{Server: srv.URL, Token: "peek_dev_old", DeviceID: "d1", DeviceName: "old-box"}); err != nil {
		t.Fatal(err)
	}
	s := run(srv.URL)
	if got := codeBody.Load().(map[string]any)["previousToken"]; got != "peek_dev_old" {
		t.Fatalf("previousToken = %v", got)
	}
	if !strings.Contains(s, `Reconnected as existing device "old-box"`) || strings.Contains(s, "already logged in") {
		t.Fatalf("re-login output:\n%s", s)
	}
	cfg, _ := config.Load()
	if cfg.Token != "peek_dev_new" || cfg.DeviceID != "d1" {
		t.Fatalf("config = %+v", cfg)
	}
}

func TestLoginOtherServerDoesNotSendPreviousToken(t *testing.T) {
	isolate(t)
	srv, _, codeBody := fakeHub(t, 0, protocol.DeviceTokenResponse{Status: "approved", Token: "peek_dev_new", DeviceID: "d9", DeviceName: "n"})
	if err := config.Save(config.Config{Server: "http://other.example:8080", Token: "peek_dev_old", DeviceID: "d1", DeviceName: "old-box"}); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := Run(context.Background(), Options{Server: srv.URL}, Deps{Out: &out, PollEvery: 10 * time.Millisecond}); err != nil {
		t.Fatal(err)
	}
	if _, ok := codeBody.Load().(map[string]any)["previousToken"]; ok {
		t.Fatalf("token sent to a different hub: %v", codeBody.Load())
	}
	if strings.Contains(out.String(), "Reconnected") {
		t.Fatalf("out = %s", out.String())
	}
}

func TestPollRetriesOn429(t *testing.T) {
	isolate(t)
	var n atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/device/code", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(protocol.DeviceCodeResponse{DeviceCode: "dc", UserCode: "U", Interval: 1, ExpiresIn: 30})
	})
	mux.HandleFunc("POST /api/device/token", func(w http.ResponseWriter, r *http.Request) {
		switch n.Add(1) {
		case 1, 2:
			w.WriteHeader(http.StatusTooManyRequests)
			json.NewEncoder(w).Encode(map[string]string{"error": "too many requests"})
		case 3:
			json.NewEncoder(w).Encode(protocol.DeviceTokenResponse{Status: "slow_down"})
		default:
			json.NewEncoder(w).Encode(protocol.DeviceTokenResponse{Status: "approved", Token: "t", DeviceID: "d", DeviceName: "n"})
		}
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	err := Run(context.Background(), Options{Server: srv.URL}, Deps{PollEvery: 2 * time.Millisecond, SlowDownStep: 2 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	if n.Load() != 4 {
		t.Fatalf("polls = %d, want 4", n.Load())
	}
}
